package cli

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store/storetest"
)

func TestBootstrapCommand(t *testing.T) {
	st, appURL := storetest.SetupURL(t)
	t.Setenv("COCON_DATABASE_URL", appURL)
	t.Setenv("COCON_PUBLIC_URL", "https://cocon.example.com/")

	run := func(stdin string, args ...string) (string, error) {
		cmd := NewRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetIn(strings.NewReader(stdin))
		cmd.SetArgs(append([]string{"admin", "bootstrap"}, args...))
		err := cmd.ExecuteContext(context.Background())
		return out.String(), err
	}

	out, err := run("owner-password-1\n", "--tenant", "acme", "--email", "owner@acme.example", "--project", "Platform", "--password-stdin")
	if err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, out)
	}
	for _, want := range []string{
		"Project  Platform (",
		`UI       https://cocon.example.com/ui/   (log in with tenant "acme"`,
		"MCP      https://cocon.example.com/mcp",
		"cocon login https://cocon.example.com",
		"cocon agent-token create --project Platform --capability author",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`(?m)^cct_\S+$`).MatchString(out) {
		t.Errorf("no token line:\n%s", out)
	}
	if _, _, err := auth.NewService(st).Login(context.Background(), "acme", "owner@acme.example", "owner-password-1"); err != nil {
		t.Errorf("login with the password from stdin: %v", err)
	}

	// Without a terminal and without a flag it refuses instead of creating an
	// owner nobody can log in as.
	if out, err := run("", "--tenant", "beta", "--email", "o@beta.example"); err == nil || !strings.Contains(err.Error(), "--password-stdin") {
		t.Errorf("bootstrap without terminal = %v\n%s", err, out)
	}
	// --no-password and no project: the old behaviour.
	out, err = run("", "--tenant", "beta", "--email", "o@beta.example", "--no-password", "--project", "")
	if err != nil || strings.Contains(out, "Project ") || !strings.Contains(out, "set a password first") {
		t.Errorf("bootstrap --no-password: %v\n%s", err, out)
	}
	// A weak password is rejected before anything is created.
	if _, err := run("short\n", "--tenant", "gamma", "--email", "o@gamma.example", "--password-stdin"); err == nil {
		t.Error("weak password accepted")
	}
	if _, err := run("long-enough-pw-1\n", "--tenant", "gamma", "--email", "o@gamma.example", "--password-stdin"); err != nil {
		t.Errorf("bootstrap after a rejected weak password: %v", err)
	}
}

func TestRotateMasterKeyCommand(t *testing.T) {
	ctx := context.Background()
	st, appURL := storetest.SetupURL(t)
	t.Setenv("COCON_DATABASE_URL", appURL)
	oldKey, newKey := strings.Repeat("A", 43)+"=", strings.Repeat("B", 42)+"A="
	old, _ := crypto.ParseMasterKey(oldKey)
	reg := registry.New().RegisterCredentialTypes(httpnode.CredentialTypes()...)
	tenant := storetest.Tenant(t, st, "rot")
	if _, err := credential.NewVault(st, old, reg).Create(ctx, tenant, storetest.Project(t, st, tenant, "p"), "t", "httpBearer", map[string]any{"token": "x"}); err != nil {
		t.Fatal(err)
	}
	run := func() (string, error) {
		cmd := NewRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"admin", "rotate-master-key"})
		err := cmd.ExecuteContext(ctx)
		return out.String(), err
	}

	// New key only: the check fails and names the way out.
	t.Setenv("COCON_MASTER_KEY", newKey)
	if out, err := run(); err == nil || !strings.Contains(out, "only checking") || !strings.Contains(err.Error(), "run again") {
		t.Fatalf("without previous: %v\n%s", err, out)
	}
	t.Setenv("COCON_MASTER_KEY_PREVIOUS", oldKey)
	out, err := run()
	if err != nil || !strings.Contains(out, "Re-wrapped from "+old.ID()+"  1") || !strings.Contains(out, "Remove COCON_MASTER_KEY_PREVIOUS") {
		t.Fatalf("rotate: %v\n%s", err, out)
	}
	t.Setenv("COCON_MASTER_KEY_PREVIOUS", "")
	if out, err := run(); err != nil || !strings.Contains(out, "  1\n") {
		t.Fatalf("check after rotation: %v\n%s", err, out)
	}
}
