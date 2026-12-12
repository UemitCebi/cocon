package credential_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/UemitCebi/cocon/internal/credential"
	"github.com/UemitCebi/cocon/internal/crypto"
	"github.com/UemitCebi/cocon/internal/engine/registry"
	"github.com/UemitCebi/cocon/internal/nodes/httpnode"
	"github.com/UemitCebi/cocon/internal/store"
	"github.com/UemitCebi/cocon/internal/store/sqlcgen"
	"github.com/UemitCebi/cocon/internal/store/storetest"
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
