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
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/store"
)

func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "admin", Short: "Installation administration"}
	cmd.AddCommand(newBootstrapCmd(), newRotateMasterKeyCmd())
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
		proj := strings.TrimSpace(project)
		if strings.ContainsAny(proj, " \t'\"") {
			proj = fmt.Sprintf("%q", proj)
		}
		fmt.Fprintf(w, `
From your machine (docs/guides/install-cli.md, docs/guides/agents-mcp.md):
  cocon login %s
  cocon init my-automations --project %s
  cocon agent-token create --project %s --capability author   # prints MCP configs for coding agents
`, base, proj, proj)
	}
}

func newRotateMasterKeyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rotate-master-key",
		Short: "Re-wrap every tenant key with a new credential master key",
		Long: `Rotate-master-key re-wraps every tenant key wrapped by the previous master
key (COCON_MASTER_KEY_PREVIOUS) with the current one (COCON_MASTER_KEY).
Credentials themselves are not re-encrypted. Run it with the same
configuration as the servers, after all of them have been restarted with
both keys; they keep decrypting credentials during and after the run
(ADR 0048, docs/guides/deployment.md "Rotating the master key"):

  1. Generate a new key; make it COCON_MASTER_KEY and the old one
     COCON_MASTER_KEY_PREVIOUS. Restart every cocon process.
  2. cocon admin rotate-master-key
  3. Remove COCON_MASTER_KEY_PREVIOUS and restart again.

The command is idempotent: keys already wrapped by the current master key
are skipped, so an interrupted run can be started again. It fails if a
tenant key is wrapped by neither key.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			current, previous := masterKeys(cfg)
			if current == nil {
				return errors.New("COCON_MASTER_KEY (the new master key) is not set")
			}
			st, err := store.Open(cmd.Context(), cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.CheckSchema(cmd.Context()); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if previous == nil {
				fmt.Fprintf(w, "COCON_MASTER_KEY_PREVIOUS is not set: only checking that every tenant key is wrapped by %s.\n", current.ID())
			}
			res, err := credential.NewVault(st, current, nil).WithPreviousMasterKey(previous).RotateMasterKey(cmd.Context())
			fmt.Fprintf(w, "Tenants  %d\nRe-wrapped from %s  %d\nAlready on %s  %d\n",
				res.Tenants, previousID(previous), res.Rewrapped, current.ID(), res.Current)
			if err != nil {
				return fmt.Errorf("some tenant keys were not rotated (nothing was lost; fix the configuration and run again):\n%w", err)
			}
			if previous != nil {
				fmt.Fprintln(w, "\nDone. Remove COCON_MASTER_KEY_PREVIOUS, restart every cocon process, and keep the old key as long as you keep backups taken before this run.")
			}
			return nil
		},
	}
}

func previousID(k *crypto.MasterKey) string {
	if k == nil {
		return "previous key"
	}
	return k.ID()
}
