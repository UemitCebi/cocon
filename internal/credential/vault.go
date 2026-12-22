// Package credential stores and resolves encrypted credentials (SPEC §11,
// ADR 0018). Secrets are sealed per credential, bound to tenant, credential
// ID and type, and only ever decrypted for a node run of the same project.
package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/pkg/sdk"
)

var (
	// ErrNoMasterKey: the installation has no COCON_MASTER_KEY configured.
	ErrNoMasterKey = errors.New("credential: no master key configured (COCON_MASTER_KEY)")
	// ErrNotFound: no such credential in the tenant, or not in the workflow's project.
	ErrNotFound = errors.New("credential: not found")
	// ErrNameTaken: a credential with this name already exists in the project.
	ErrNameTaken = errors.New("credential: name already used in this project")
	// ErrUnknownType: the credential type is not installed.
	ErrUnknownType = errors.New("credential: unknown type")
	// ErrInvalidData: the data does not match the credential type's fields.
	ErrInvalidData = errors.New("credential: invalid data")
	// ErrWrongMasterKey: a tenant key is wrapped by a master key that is not
	// configured (neither COCON_MASTER_KEY nor COCON_MASTER_KEY_PREVIOUS).
	ErrWrongMasterKey = errors.New("credential: wrong master key")
)

// TypeResolver looks up credential types (implemented by the registry).
type TypeResolver interface {
	CredentialType(name string) (sdk.CredentialType, bool)
}

// Meta is a credential without its secrets.
type Meta struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Name      string
	Type      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Vault encrypts, stores and decrypts credentials.
type Vault struct {
	oauth  *http.Client
	st     *store.Store
	master *crypto.MasterKey // nil: credentials unavailable
	// previous is the master key being rotated away from (ADR 0048): tenant
	// keys it wraps stay readable until RotateMasterKey re-wraps them.
	previous *crypto.MasterKey
	types    TypeResolver
}

// NewVault creates a vault. master may be nil; every operation then fails
// with ErrNoMasterKey.
func NewVault(st *store.Store, master *crypto.MasterKey, types TypeResolver) *Vault {
	return (&Vault{st: st, master: master, types: types}).WithOAuthPolicy(netguard.Policy{})
}

// WithPreviousMasterKey lets the vault read tenant keys still wrapped by the
// master key being rotated away from. New tenant keys always use the current
// one. prev may be nil.
func (v *Vault) WithPreviousMasterKey(prev *crypto.MasterKey) *Vault {
	v.previous = prev
	return v
}

// Create validates and stores a new credential.
func (v *Vault) Create(ctx context.Context, tenantID, projectID uuid.UUID, name, typ string, data map[string]any) (Meta, error) {
	if err := v.validate(typ, data); err != nil {
		return Meta{}, err
	}
	id := uuid.Must(uuid.NewV7())
	var m Meta
	err := v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		key, keyID, err := v.tenantKey(ctx, q, tenantID)
		if err != nil {
			return err
		}
		sealed, err := seal(key, tenantID, id, typ, data)
		if err != nil {
			return err
		}
		row, err := q.InsertCredential(ctx, sqlcgen.InsertCredentialParams{
			ID: id, TenantID: tenantID, ProjectID: projectID, Name: name, Type: typ,
			TenantKeyID: keyID, Ciphertext: sealed.Ciphertext, WrappedKey: sealed.WrappedKey,
		})
		if err != nil {
			return mapErr(err)
		}
		m = Meta{ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Type: row.Type, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
		return nil
	})
	return m, err
}

// Update replaces a credential's data (all fields; the API merges unchanged
// secret fields before calling this).
func (v *Vault) Update(ctx context.Context, tenantID, id uuid.UUID, data map[string]any) error {
	if v.master == nil {
		return ErrNoMasterKey
	}
	return v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		cur, err := q.GetCredentialSealed(ctx, id)
		if err != nil {
			return mapErr(err)
		}
		if err := v.validate(cur.Type, data); err != nil {
			return err
		}
		key, keyID, err := v.tenantKey(ctx, q, tenantID)
		if err != nil {
			return err
		}
		sealed, err := seal(key, tenantID, id, cur.Type, data)
		if err != nil {
			return err
		}
		_, err = q.UpdateCredentialData(ctx, sqlcgen.UpdateCredentialDataParams{ID: id, Ciphertext: sealed.Ciphertext, WrappedKey: sealed.WrappedKey, TenantKeyID: keyID})
		return err
	})
}

// Rename changes a credential's name.
func (v *Vault) Rename(ctx context.Context, tenantID, id uuid.UUID, name string) error {
	return v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		n, err := q.RenameCredential(ctx, sqlcgen.RenameCredentialParams{ID: id, Name: name})
		if err != nil {
			return mapErr(err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Delete removes a credential. Workflows that reference it fail at run time.
func (v *Vault) Delete(ctx context.Context, tenantID, id uuid.UUID) error {
	return v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		n, err := q.DeleteCredential(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Get returns a credential's metadata (no secrets).
func (v *Vault) Get(ctx context.Context, tenantID, id uuid.UUID) (Meta, error) {
	var m Meta
	err := v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		r, err := q.GetCredentialMeta(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		m = Meta{ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Type: r.Type, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
		return nil
	})
	return m, err
}

// List returns the credentials of a project without secrets.
func (v *Vault) List(ctx context.Context, tenantID, projectID uuid.UUID) ([]Meta, error) {
	var out []Meta
	err := v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		rows, err := q.ListCredentials(ctx, projectID)
		for _, r := range rows {
			out = append(out, Meta{ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Type: r.Type, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
		}
		return err
	})
	return out, err
}

// Resolved is a decrypted credential plus the values to redact.
type Resolved struct {
	Credential sdk.Credential
	Secrets    []string
}

// ForWorkflow decrypts a credential for a run of workflowID. Credentials of
// other projects are reported as ErrNotFound.
func (v *Vault) ForWorkflow(ctx context.Context, tenantID, workflowID, id uuid.UUID) (Resolved, error) {
	if v.master == nil {
		return Resolved{}, ErrNoMasterKey
	}
	var res Resolved
	var delegated bool
	err := v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		c, err := q.GetCredentialForWorkflow(ctx, sqlcgen.GetCredentialForWorkflowParams{ID: id, ID_2: workflowID})
		if err != nil {
			return mapErr(err)
		}
		if c.Type == OAuthCode {
			delegated = true
			return nil
		}
		key, err := v.openTenantKey(ctx, q, tenantID, c.TenantKeyID)
		if err != nil {
			return err
		}
		pt, err := crypto.OpenData(key, crypto.Sealed{Ciphertext: c.Ciphertext, WrappedKey: c.WrappedKey}, aad(tenantID, id, c.Type))
		if err != nil {
			return fmt.Errorf("credential %s: %w", id, err)
		}
		var data map[string]any
		if err := sdk.DecodeJSON(pt, &data); err != nil {
			return fmt.Errorf("credential %s: %w", id, err)
		}
		res.Credential = sdk.NewCredential(id.String(), c.Type, data)
		if t, ok := v.types.CredentialType(c.Type); ok {
			res.Secrets = t.SecretValues(data)
		}
		return nil
	})
	if err == nil && delegated {
		return v.resolveCode(ctx, tenantID, id)
	}
	return res, err
}

func (v *Vault) validate(typ string, data map[string]any) error {
	if v.master == nil {
		return ErrNoMasterKey
	}
	t, ok := v.types.CredentialType(typ)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownType, typ)
	}
	if err := t.Validate(data); err != nil {
		return fmt.Errorf("%w for %s: %w", ErrInvalidData, typ, err)
	}
	if typ == OAuthCode {
		return validateCode(data)
	}
	return nil
}

// tenantKey returns the tenant's key, creating it on first use.
func (v *Vault) tenantKey(ctx context.Context, q *sqlcgen.Queries, tenantID uuid.UUID) ([]byte, uuid.UUID, error) {
	tk, err := q.GetTenantKey(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		key := crypto.NewKey()
		wrapped, werr := v.master.WrapTenantKey(key, tenantID.String())
		if werr != nil {
			return nil, uuid.Nil, werr
		}
		id := uuid.Must(uuid.NewV7())
		tk, err = q.InsertTenantKey(ctx, sqlcgen.InsertTenantKeyParams{ID: id, TenantID: tenantID, WrappedKey: wrapped, MasterKeyID: v.master.ID()})
		if err == nil {
			return key, id, nil
		}
		if errors.Is(err, pgx.ErrNoRows) { // a concurrent transaction created it first
			tk, err = q.GetTenantKey(ctx, tenantID)
		}
	}
	if err != nil {
		return nil, uuid.Nil, err
	}
	key, err := v.unwrap(tk, tenantID)
	return key, tk.ID, err
}

func (v *Vault) openTenantKey(ctx context.Context, q *sqlcgen.Queries, tenantID, keyID uuid.UUID) ([]byte, error) {
	tk, err := q.GetTenantKey(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("credential: tenant key: %w", err)
	}
	if tk.ID != keyID {
		return nil, errors.New("credential: sealed with a tenant key that no longer exists")
	}
	return v.unwrap(tk, tenantID)
}

func (v *Vault) unwrap(tk sqlcgen.TenantKey, tenantID uuid.UUID) ([]byte, error) {
	switch {
	case tk.MasterKeyID == v.master.ID():
		return v.master.UnwrapTenantKey(tk.WrappedKey, tenantID.String())
	case v.previous != nil && tk.MasterKeyID == v.previous.ID():
		return v.previous.UnwrapTenantKey(tk.WrappedKey, tenantID.String())
	}
	return nil, fmt.Errorf("%w: tenant key is wrapped by master key %s, configured is %s%s", ErrWrongMasterKey, tk.MasterKeyID, v.master.ID(), v.previousNote())
}

func (v *Vault) previousNote() string {
	if v.previous == nil {
		return ""
	}
	return " (previous " + v.previous.ID() + ")"
}

// RotationResult counts the tenant keys RotateMasterKey looked at.
type RotationResult struct {
	Rewrapped int // re-wrapped from the previous to the current master key
	Current   int // already wrapped by the current master key
	Tenants   int // tenants looked at (tenants without credentials have no key)
}

// RotateMasterKey re-wraps every tenant key that the previous master key
// wraps with the current one (ADR 0048). Tenant keys and credentials are
// not re-encrypted. Each tenant is its own transaction, and keys already on
// the current master key are skipped, so an interrupted run can simply be
// started again. A tenant key wrapped by neither key is an error (reported
// after all other tenants are done): rotating again would lose it.
func (v *Vault) RotateMasterKey(ctx context.Context) (RotationResult, error) {
	var res RotationResult
	if v.master == nil {
		return res, ErrNoMasterKey
	}
	var tenants []uuid.UUID
	if err := v.st.Admin(ctx, func(q *sqlcgen.Queries) error {
		var err error
		tenants, err = q.ListTenantIDs(ctx)
		return err
	}); err != nil {
		return res, err
	}
	var errs []error
	for _, tenantID := range tenants {
		res.Tenants++
		err := v.st.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
			tk, err := q.GetTenantKeyForUpdate(ctx, tenantID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if tk.MasterKeyID == v.master.ID() {
				res.Current++
				return nil
			}
			key, err := v.unwrap(tk, tenantID) // previous key, or ErrWrongMasterKey
			if err != nil {
				return err
			}
			wrapped, err := v.master.WrapTenantKey(key, tenantID.String())
			if err != nil {
				return err
			}
			if _, err := q.RewrapTenantKey(ctx, sqlcgen.RewrapTenantKeyParams{ID: tk.ID, WrappedKey: wrapped, MasterKeyID: v.master.ID()}); err != nil {
				return err
			}
			res.Rewrapped++
			return nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return res, err
			}
			errs = append(errs, fmt.Errorf("tenant %s: %w", tenantID, err))
		}
	}
	return res, errors.Join(errs...)
}

func seal(key []byte, tenantID, id uuid.UUID, typ string, data map[string]any) (crypto.Sealed, error) {
	pt, err := json.Marshal(data)
	if err != nil {
		return crypto.Sealed{}, err
	}
	return crypto.SealData(key, pt, aad(tenantID, id, typ))
}

// aad binds a ciphertext to tenant, credential and type.
func aad(tenantID, id uuid.UUID, typ string) []byte {
	return []byte("credential:" + tenantID.String() + "/" + id.String() + "/" + typ)
}

func mapErr(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return ErrNameTaken
	case errors.As(err, &pgErr) && pgErr.Code == "23503":
		return fmt.Errorf("credential: project not found: %w", err)
	}
	return err
}
