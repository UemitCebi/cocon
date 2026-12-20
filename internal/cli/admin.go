package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
)

func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "admin", Short: "Installation administration"}
	cmd.AddCommand(newBootstrapCmd())
	return cmd
}

func newBootstrapCmd() *cobra.Command {
	var tenant, name, email, project string
	var passwordStdin, noPassword bool
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Create a tenant with its owner and a first project",
		Long: `Bootstrap creates a tenant, its owner and a first project (the owner is its
admin), and prints the URLs of the review UI and the MCP endpoint and a
personal API token (shown once).

The owner's password is asked for on a terminal, read from standard input
with --password-stdin, or left unset with --no-password (then set it with
the printed token: PUT /v1/me/password).

  docker compose run --rm cocon admin bootstrap --tenant acme --email you@example.com
  echo "$PASSWORD" | cocon admin bootstrap --tenant acme --email you@example.com --password-stdin

The command fails if the tenant already exists.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" {
				name = tenant
			}
			password, err := bootstrapPassword(cmd, passwordStdin, noPassword)
			if err != nil {
				return err
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			st, err := store.Open(cmd.Context(), cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.CheckSchema(cmd.Context()); err != nil {
				return err
			}
			r, err := auth.NewService(st).BootstrapWith(cmd.Context(), auth.BootstrapInput{
				Slug: tenant, Name: name, Email: email, Password: password, Project: project, TokenTTL: ttl})
			if err != nil {
				return err
			}
			printBootstrap(cmd.OutOrStdout(), cfg.PublicURL, tenant, email, project, password != "", ttl, r)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&tenant, "tenant", "", "tenant slug (lowercase letters, digits, hyphens)")
	f.StringVar(&name, "name", "", "tenant display name (default: the slug)")
	f.StringVar(&email, "email", "", "owner email")
	f.StringVar(&project, "project", "default", `name of the first project ("" for none)`)
	f.BoolVar(&passwordStdin, "password-stdin", false, "read the owner's password from standard input")
	f.BoolVar(&noPassword, "no-password", false, "leave the owner without a password")
	f.DurationVar(&ttl, "ttl", 24*time.Hour, "lifetime of the printed token")
	_ = cmd.MarkFlagRequired("tenant")
	_ = cmd.MarkFlagRequired("email")
	cmd.MarkFlagsMutuallyExclusive("password-stdin", "no-password")
	return cmd
}

// bootstrapPassword returns the owner's password: from standard input with
// --password-stdin, asked twice on a terminal, or empty with --no-password.
func bootstrapPassword(cmd *cobra.Command, fromStdin, none bool) (string, error) {
	switch {
	case none:
		return "", nil
	case fromStdin:
		line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read password: %w", err)
		}
		pw := strings.TrimRight(line, "\r\n")
		if pw == "" {
			return "", errors.New("no password on standard input")
		}
		return pw, nil
	}
	fd := int(os.Stdin.Fd()) //nolint:gosec // file descriptors fit in int
	if !term.IsTerminal(fd) {
		return "", errors.New("no terminal to ask for the owner's password: use --password-stdin or --no-password")
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(cmd.ErrOrStderr(), prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(cmd.ErrOrStderr())
		return string(b), err
	}
	pw, err := ask("Owner password: ")
	if err != nil {
		return "", err
	}
	if err := auth.ValidatePassword(pw); err != nil {
		return "", err
	}
	again, err := ask("Repeat password: ")
	if err != nil {
		return "", err
	}
	if again != pw {
		return "", errors.New("passwords do not match")
	}
	return pw, nil
}

func printBootstrap(w io.Writer, publicURL, tenant, email, project string, hasPassword bool, ttl time.Duration, r auth.BootstrapResult) {
	base := strings.TrimRight(publicURL, "/")
	fmt.Fprintf(w, "Tenant   %s (%s)\n", tenant, r.TenantID)
	fmt.Fprintf(w, "Owner    %s (%s)\n", email, r.UserID)
	if r.ProjectID != uuid.Nil {
		fmt.Fprintf(w, "Project  %s (%s)\n", strings.TrimSpace(project), r.ProjectID)
	}
	fmt.Fprintln(w)
	if hasPassword {
		fmt.Fprintf(w, "UI       %s/ui/   (log in with tenant %q, your email and password)\n", base, tenant)
	} else {
		fmt.Fprintf(w, "UI       %s/ui/   (set a password first: PUT %s/v1/me/password with the token below)\n", base, base)
	}
	fmt.Fprintf(w, "MCP      %s/mcp   (agents connect with an agent token)\n", base)
	fmt.Fprintf(w, "\nAPI token (shown once, valid %s):\n%s\n", ttl, r.Token)
	if r.ProjectID != uuid.Nil {
		fmt.Fprintf(w, `
Give a coding agent access to the project (docs/guides/agents-mcp.md):
  curl -X POST %s/v1/projects/%s/agent-tokens \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"name": "my agent", "capabilities": ["author"]}'
`, base, r.ProjectID)
	}
}
