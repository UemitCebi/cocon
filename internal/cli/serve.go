package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/UemitCebi/cocon/internal/api"
	"github.com/UemitCebi/cocon/internal/config"
	"github.com/UemitCebi/cocon/internal/store"
	"github.com/UemitCebi/cocon/internal/version"
)

var roles = []string{"api", "worker", "scheduler", "all"}

func newServeCmd() *cobra.Command {
	var role string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run cocon server processes (api, worker, scheduler or all)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !slices.Contains(roles, role) {
				return fmt.Errorf("invalid --role %q (want one of %v)", role, roles)
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			return serve(cmd.Context(), cfg, role)
		},
	}
	cmd.Flags().StringVar(&role, "role", "all", "process role: api | worker | scheduler | all")
	return cmd
}

func serve(ctx context.Context, cfg config.Config, role string) error {
	log := newLogger(cfg)
	log.Info("starting cocon", "version", version.Version, "role", role)

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	g, ctx := errgroup.WithContext(ctx)
	if role == "api" || role == "all" {
		g.Go(func() error { return runHTTP(ctx, cfg, log, st) })
	}
	if role == "worker" || role == "all" {
		g.Go(func() error { return idle(ctx, log, "worker") })
	}
	if role == "scheduler" || role == "all" {
		g.Go(func() error { return idle(ctx, log, "scheduler") })
	}
	err = g.Wait()
	log.Info("cocon stopped")
	return err
}

func runHTTP(ctx context.Context, cfg config.Config, log *slog.Logger, st *store.Store) error {
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.NewHandler(log, st),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// idle is a placeholder for roles implemented in slice 1 (engine workers, sweeper).
func idle(ctx context.Context, log *slog.Logger, role string) error {
	log.Info("role has no work yet (slice 0 skeleton)", "role", role)
	<-ctx.Done()
	return nil
}
