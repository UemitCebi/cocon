package credential_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
)

func masterKey(t *testing.T, b byte) *crypto.MasterKey {
	t.Helper()
	m, err := crypto.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func workflow(t *testing.T, st *store.Store, tenant, project uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if err := st.CreateWorkflow(context.Background(), tenant, project, id, "wf-"+id.String()[:8]); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestVault(t *testing.T) {
	ctx := context.Background()
	st := storetest.Setup(t)
	reg := registry.New().RegisterCredentialTypes(httpnode.CredentialTypes()...)
	v := credential.NewVault(st, masterKey(t, 1), reg)

	tenantA := storetest.Tenant(t, st, "vault-a")
	tenantB := storetest.Tenant(t, st, "vault-b")
	projA := storetest.Project(t, st, tenantA, "p1")
	projA2 := storetest.Project(t, st, tenantA, "p2")
	projB := storetest.Project(t, st, tenantB, "p1")
	wfA := workflow(t, st, tenantA, projA)
	wfA2 := workflow(t, st, tenantA, projA2)
	wfB := workflow(t, st, tenantB, projB)

	meta, err := v.Create(ctx, tenantA, projA, "crm token", "httpBearer", map[string]any{"token": "s3cr3t-token"})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("resolve for a workflow of the same project", func(t *testing.T) {
		res, err := v.ForWorkflow(ctx, tenantA, wfA, meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		if res.Credential.Type != "httpBearer" || res.Credential.String("token") != "s3cr3t-token" {
			t.Fatalf("got %v", res.Credential)
		}
		if len(res.Secrets) != 1 || res.Secrets[0] != "s3cr3t-token" {
			t.Errorf("secrets %v", res.Secrets)
		}
	})

	t.Run("no plaintext in the database", func(t *testing.T) {
		err := st.InTenant(ctx, tenantA, func(q *sqlcgen.Queries) error {
			c, err := q.GetCredentialSealed(ctx, meta.ID)
			if bytes.Contains(c.Ciphertext, []byte("s3cr3t")) || bytes.Contains(c.WrappedKey, []byte("s3cr3t")) {
				t.Error("secret stored in plaintext")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("other project and other tenant see nothing", func(t *testing.T) {
		if _, err := v.ForWorkflow(ctx, tenantA, wfA2, meta.ID); !errors.Is(err, credential.ErrNotFound) {
			t.Errorf("other project: %v", err)
		}
		if _, err := v.ForWorkflow(ctx, tenantB, wfB, meta.ID); !errors.Is(err, credential.ErrNotFound) {
			t.Errorf("other tenant: %v", err)
		}
		if list, err := v.List(ctx, tenantB, projA); err != nil || len(list) != 0 {
			t.Errorf("tenant B lists tenant A's project: %v %v", list, err)
		}
	})

	t.Run("wrong master key cannot decrypt", func(t *testing.T) {
		other := credential.NewVault(st, masterKey(t, 2), reg)
		if _, err := other.ForWorkflow(ctx, tenantA, wfA, meta.ID); err == nil {
			t.Fatal("decrypted with another master key")
		}
		none := credential.NewVault(st, nil, reg)
		if _, err := none.ForWorkflow(ctx, tenantA, wfA, meta.ID); !errors.Is(err, credential.ErrNoMasterKey) {
			t.Errorf("no master key: %v", err)
		}
	})

	t.Run("validation", func(t *testing.T) {
		if _, err := v.Create(ctx, tenantA, projA, "x", "httpBearer", map[string]any{}); err == nil {
			t.Error("missing token accepted")
		}
		if _, err := v.Create(ctx, tenantA, projA, "x", "nope", map[string]any{}); !errors.Is(err, credential.ErrUnknownType) {
			t.Errorf("unknown type: %v", err)
		}
		if _, err := v.Create(ctx, tenantA, projA, "crm token", "httpBearer", map[string]any{"token": "y"}); !errors.Is(err, credential.ErrNameTaken) {
			t.Errorf("duplicate name: %v", err)
		}
	})

	t.Run("update, rename, list, delete", func(t *testing.T) {
		if err := v.Update(ctx, tenantA, meta.ID, map[string]any{"token": "new-token"}); err != nil {
			t.Fatal(err)
		}
		res, _ := v.ForWorkflow(ctx, tenantA, wfA, meta.ID)
		if res.Credential.String("token") != "new-token" {
			t.Errorf("update not applied")
		}
		if err := v.Rename(ctx, tenantA, meta.ID, "crm"); err != nil {
			t.Fatal(err)
		}
		list, err := v.List(ctx, tenantA, projA)
		if err != nil || len(list) != 1 || list[0].Name != "crm" {
			t.Fatalf("list %v %v", list, err)
		}
		if err := v.Delete(ctx, tenantB, meta.ID); !errors.Is(err, credential.ErrNotFound) {
			t.Errorf("tenant B deleted it: %v", err)
		}
		if err := v.Delete(ctx, tenantA, meta.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := v.ForWorkflow(ctx, tenantA, wfA, meta.ID); !errors.Is(err, credential.ErrNotFound) {
			t.Errorf("after delete: %v", err)
		}
	})

	t.Run("concurrent first use creates one tenant key", func(t *testing.T) {
		tenantC := storetest.Tenant(t, st, "vault-c")
		projC := storetest.Project(t, st, tenantC, "p")
		wfC := workflow(t, st, tenantC, projC)
		var wg sync.WaitGroup
		ids := make([]uuid.UUID, 8)
		errs := make([]error, 8)
		for i := range ids {
			wg.Go(func() {
				m, err := v.Create(ctx, tenantC, projC, "c"+string(rune('a'+i)), "httpBasic", map[string]any{"user": "u", "password": "p"})
				ids[i], errs[i] = m.ID, err
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
			if _, err := v.ForWorkflow(ctx, tenantC, wfC, ids[i]); err != nil {
				t.Errorf("resolve %d: %v", i, err)
			}
		}
	})
}

func TestRotateMasterKey(t *testing.T) {
	ctx := context.Background()
	st := storetest.Setup(t)
	reg := registry.New().RegisterCredentialTypes(httpnode.CredentialTypes()...)
	oldKey, newKey := masterKey(t, 1), masterKey(t, 2)
	before := credential.NewVault(st, oldKey, reg)

	type cred struct{ tenant, wf, id uuid.UUID }
	create := func(v *credential.Vault, slug string) cred {
		t.Helper()
		tenant := storetest.Tenant(t, st, slug)
		proj := storetest.Project(t, st, tenant, "p")
		m, err := v.Create(ctx, tenant, proj, "token", "httpBearer", map[string]any{"token": "secret-" + slug})
		if err != nil {
			t.Fatal(err)
		}
		return cred{tenant, workflow(t, st, tenant, proj), m.ID}
	}
	readable := func(v *credential.Vault, c cred) error {
		_, err := v.ForWorkflow(ctx, c.tenant, c.wf, c.id)
		return err
	}
	a, b := create(before, "rot-a"), create(before, "rot-b")
	storetest.Tenant(t, st, "rot-empty") // no credentials, so no tenant key

	if err := readable(credential.NewVault(st, newKey, reg), a); !errors.Is(err, credential.ErrWrongMasterKey) {
		t.Fatalf("new key alone before rotation: %v", err)
	}

	// During the switch: the new key is current, the old one previous.
	during := credential.NewVault(st, newKey, reg).WithPreviousMasterKey(oldKey)
	for _, c := range []cred{a, b} {
		if err := readable(during, c); err != nil {
			t.Fatalf("during the switch: %v", err)
		}
	}
	c := create(during, "rot-c") // a new tenant key gets the new master key

	res, err := during.RotateMasterKey(ctx)
	if err != nil || res != (credential.RotationResult{Rewrapped: 2, Current: 1, Tenants: 4}) {
		t.Fatalf("rotate: %+v %v", res, err)
	}
	res, err = during.RotateMasterKey(ctx)
	if err != nil || res != (credential.RotationResult{Rewrapped: 0, Current: 3, Tenants: 4}) {
		t.Fatalf("second rotate is a no-op: %+v %v", res, err)
	}

	after := credential.NewVault(st, newKey, reg)
	for _, x := range []cred{a, b, c} {
		res, err := after.ForWorkflow(ctx, x.tenant, x.wf, x.id)
		if err != nil || !strings.HasPrefix(res.Credential.String("token"), "secret-rot-") {
			t.Fatalf("after rotation: %v %v", res.Credential, err)
		}
		if err := readable(before, x); !errors.Is(err, credential.ErrWrongMasterKey) {
			t.Errorf("old key still opens a rotated tenant key: %v", err)
		}
	}

	t.Run("a key wrapped by an unknown master key is reported, the rest rotated", func(t *testing.T) {
		stranger := create(credential.NewVault(st, masterKey(t, 3), reg), "rot-stranger")
		next := credential.NewVault(st, masterKey(t, 4), reg).WithPreviousMasterKey(newKey)
		res, err := next.RotateMasterKey(ctx)
		if !errors.Is(err, credential.ErrWrongMasterKey) || !strings.Contains(err.Error(), stranger.tenant.String()) {
			t.Fatalf("error %v", err)
		}
		if res.Rewrapped != 3 {
			t.Errorf("rewrapped %d, want 3", res.Rewrapped)
		}
	})

	t.Run("no master key", func(t *testing.T) {
		if _, err := credential.NewVault(st, nil, reg).RotateMasterKey(ctx); !errors.Is(err, credential.ErrNoMasterKey) {
			t.Errorf("got %v", err)
		}
	})
}
