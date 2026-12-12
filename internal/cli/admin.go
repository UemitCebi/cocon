package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
)

func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "admin", Short: "Installation administration"}
	cmd.AddCommand(newBootstrapCmd())
	return cmd
}

func newBootstrapCmd() *cobra.Command {
	var tenant, name, email string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Create a tenant with its owner and print a one-time API token",
		Long: `Bootstrap creates a tenant and its owner (without a password) and prints a
personal API token once. Use it to set the owner's password:

  curl -X PUT -H "Authorization: Bearer $TOKEN" -d '{"newPassword":"…"}' \
    http://localhost:8080/v1/me/password

The command fails if the tenant already exists.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" {
				name = tenant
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
			tenantID, userID, secret, err := auth.NewService(st).Bootstrap(cmd.Context(), tenant, name, email, ttl)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "tenant %s (%s), owner %s (%s)\n", tenant, tenantID, email, userID)
			fmt.Fprintf(out, "API token (shown once, valid %s):\n%s\n", ttl, secret)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&tenant, "tenant", "", "tenant slug (lowercase letters, digits, hyphens)")
	f.StringVar(&name, "name", "", "tenant display name (default: the slug)")
	f.StringVar(&email, "email", "", "owner email")
	f.DurationVar(&ttl, "ttl", 24*time.Hour, "lifetime of the printed token")
	_ = cmd.MarkFlagRequired("tenant")
	_ = cmd.MarkFlagRequired("email")
	return cmd
}
