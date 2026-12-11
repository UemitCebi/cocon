// Package cli defines the cocon command-line interface.
package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/UemitCebi/cocon/internal/config"
	"github.com/UemitCebi/cocon/internal/logging"
	"github.com/UemitCebi/cocon/internal/version"
)

// NewRootCmd builds the command tree.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "cocon",
		Short:         "cocon workflow automation engine",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newServeCmd(), newMigrateCmd(), &cobra.Command{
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
