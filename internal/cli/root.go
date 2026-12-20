// Package cli defines the cocon command-line interface.
package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/logging"
	"cocon.xebi.io/internal/version"
)

// NewRootCmd builds the command tree.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "cocon",
		Short:         "cocon workflow automation engine",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newServeCmd(), newMigrateCmd(), newRunCmd(), newAdminCmd(), newHealthcheckCmd(),
		newLoginCmd(), newLogoutCmd(), newInitCmd(), newAgentTokenCmd(),
		newValidateCmd(), newPlanCmd(), newDeployCmd(), newPullCmd(), newTestCmd(), &cobra.Command{
			Use:   "version",
			Short: "Print version information",
			Run: func(cmd *cobra.Command, _ []string) {
				fmt.Fprintf(cmd.OutOrStdout(), "cocon %s (%s)\n", version.Version, version.Commit)
			},
		})
	return root
}

func loadConfig() (config.Config, error) {
	return config.Load(os.Getenv)
}

func newLogger(cfg config.Config) *slog.Logger {
	return logging.New(os.Stderr, cfg.LogFormat, cfg.LogLevel)
}
