package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/UemitCebi/cocon/internal/store"
)

func newMigrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Manage the database schema (connects via COCON_MIGRATION_DATABASE_URL)",
	}
	run := func(name string, fn func(cmd *cobra.Command, m *store.Migrator) error) *cobra.Command {
		return &cobra.Command{
			Use:   name,
			Short: name + " migrations",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := loadConfig()
				if err != nil {
					return err
				}
				m, err := store.NewMigrator(cfg.MigrationDatabaseURL)
				if err != nil {
					return err
				}
				defer func() { _ = m.Close() }()
				return fn(cmd, m)
			},
		}
	}
	cmd.AddCommand(
		run("up", func(cmd *cobra.Command, m *store.Migrator) error {
			v, err := m.Up(cmd.Context())
			fmt.Fprintf(cmd.OutOrStdout(), "applied: %v\n", v)
			return err
		}),
		run("down", func(cmd *cobra.Command, m *store.Migrator) error {
			v, err := m.Down(cmd.Context())
			fmt.Fprintf(cmd.OutOrStdout(), "rolled back: %v\n", v)
			return err
		}),
		run("status", func(cmd *cobra.Command, m *store.Migrator) error {
			st, err := m.Status(cmd.Context())
			if err != nil {
				return err
			}
			for _, s := range st {
				fmt.Fprintf(cmd.OutOrStdout(), "%05d  %-8s  %s\n", s.Source.Version, s.State, s.Source.Path)
			}
			return nil
		}),
	)
	return cmd
}
