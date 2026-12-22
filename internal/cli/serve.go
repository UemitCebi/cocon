package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/sync/errgroup"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/metrics"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/declarative"
	"cocon.xebi.io/internal/nodes/drivenode"
	"cocon.xebi.io/internal/nodes/email"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/imapnode"
	"cocon.xebi.io/internal/nodes/llm"
	"cocon.xebi.io/internal/nodes/pgnode"
	"cocon.xebi.io/internal/nodes/s3node"
	"cocon.xebi.io/internal/nodes/sftpnode"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/nodes/webhook"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/tracing"
	"cocon.xebi.io/internal/version"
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
	shutdownTracing, err := tracing.Setup(ctx, role)
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(sctx); err != nil {
			log.Warn("flushing traces failed", "err", err)
		}
	}()
	if tracing.Enabled(os.Getenv) {
		log.Info("tracing enabled (OTLP)")
	}

	// Each worker slot uses at most one connection at a time; the extra
	// connections serve claims, the sweeper and the API.
	maxConns := cfg.DatabaseMaxConns
	if maxConns == 0 {
		maxConns = cfg.WorkerConcurrency + 8
	}
	st, err := store.Open(ctx, cfg.DatabaseURL, store.WithMaxConns(int32(maxConns))) //nolint:gosec // bounded by config validation
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.CheckSchema(ctx); err != nil {
		return err
	}
	warnings, err := st.CheckRoles(ctx)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	if err := setupBlobs(ctx, cfg, st, log); err != nil {
		return err
	}

	engine, reg, vault := newEngine(cfg, st, log)
	engine.SetPublicURL(cfg.PublicURL)
	m := metrics.New(st, 0, log)
	engine.SetObserver(m)
	events := store.NewExecutionEvents(st)
	apiDeps := api.Deps{DB: st, Auth: auth.NewService(st), Store: st, Engine: engine, Vault: vault, Registry: reg, HTTP: m, Events: events,
		Webhooks: api.WebhookConfig{PublicURL: cfg.PublicURL, MaxBody: cfg.WebhookMaxBody, RateLimit: cfg.WebhookRateLimit, ResponseTimeout: cfg.WebhookResponseTimeout}}

	g, ctx := errgroup.WithContext(ctx)
	if cfg.MetricsAddr != "" {
		g.Go(func() error { return m.Serve(ctx, cfg.MetricsAddr, log) })
	}
	if role == "api" || role == "all" {
		g.Go(func() error {
			events.Run(ctx, func(err error) { log.Warn("listening for execution events failed, retrying", "err", err) })
			return nil
		})
		g.Go(func() error { return runHTTP(ctx, cfg, log, apiDeps) })
	}
	if role == "worker" || role == "all" {
		g.Go(func() error {
			w := runner.NewWorker(engine, runner.WorkerConfig{ID: workerID(cfg), Concurrency: cfg.WorkerConcurrency, Lease: cfg.WorkerLease}, log)
			log.Info("worker started", "id", workerID(cfg), "concurrency", cfg.WorkerConcurrency)
			return w.Run(ctx)
		})
	}
	if role == "scheduler" || role == "all" {
		// The scheduler role runs the crash sweeper, schedule triggers and housekeeping.
		g.Go(func() error { return runner.NewSweeper(engine, cfg.SweepInterval, log).Run(ctx) })
		g.Go(func() error { return runner.NewScheduler(engine, time.Second, log).Run(ctx) })
		g.Go(func() error { return purgeDeliveries(ctx, st, log) })
		g.Go(func() error { return retention(ctx, st, log) })
	}
	err = g.Wait()
	log.Info("cocon stopped")
	return err
}

func runHTTP(ctx context.Context, cfg config.Config, log *slog.Logger, deps api.Deps) error {
	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		// otelhttp starts a server span per request (continuing an incoming
		// traceparent); the access log renames it to the route pattern.
		Handler:           otelhttp.NewHandler(api.NewHandler(log, deps), "http.request"),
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

// newRegistry returns the registry with every built-in node and credential type.
func newRegistry(cfg config.Config) *registry.Registry {
	allowed, _ := netguard.ParseCIDRs(cfg.HTTPAllowedCIDRs) // validated by config.Load
	policy := netguard.Policy{Allowed: allowed}
	declNodes, declCreds := declarative.Builtin(netguard.NewClient(policy, netguard.Options{}))
	return registry.New().
		Register(core.All()...).
		Register(httpnode.New(netguard.NewClient(policy, netguard.Options{})), pgnode.New(policy), codenode.New()).
		Register(llm.New(netguard.NewClient(policy, netguard.Options{})), email.New(policy, email.Options{})).
		Register(drivenode.New(netguard.NewClient(policy, netguard.Options{}))).
		Register(s3node.New(netguard.NewClient(policy, netguard.Options{})), sftpnode.New(policy), imapnode.New(policy, imapnode.Options{})).
		Register(webhook.Trigger{}, webhook.Respond{}).
		Register(util.All()...).
		Register(declNodes...).
		Register(testrun.Pinned{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...).
		RegisterCredentialTypes(util.CredentialTypes()...).
		RegisterCredentialTypes(declCreds...).
		RegisterCredentialTypes(webhook.CredentialTypes()...).
		RegisterCredentialTypes(pgnode.CredentialType()).
		RegisterCredentialTypes(llm.CredentialType()).
		RegisterCredentialTypes(email.CredentialType()).
		RegisterCredentialTypes(s3node.CredentialType()).
		RegisterCredentialTypes(sftpnode.CredentialType()).
		RegisterCredentialTypes(imapnode.CredentialType())
}

// newEngine wires the engine with the registry and the credential vault.
func newEngine(cfg config.Config, st *store.Store, log *slog.Logger) (*runner.Engine, *registry.Registry, *credential.Vault) {
	reg := newRegistry(cfg)
	master, previous := masterKeys(cfg)
	if master == nil {
		log.Warn("COCON_MASTER_KEY is not set: nodes cannot use credentials")
	}
	if previous != nil {
		log.Info("master key rotation in progress: tenant keys wrapped by the previous key stay readable until `cocon admin rotate-master-key` has run", "current", master.ID(), "previous", previous.ID())
	}
	allowed, _ := netguard.ParseCIDRs(cfg.HTTPAllowedCIDRs)
	vault := credential.NewVault(st, master, reg).WithPreviousMasterKey(previous).WithOAuthPolicy(netguard.Policy{Allowed: allowed})
	return runner.New(st, reg, vault), reg, vault
}

// masterKeys parses the configured master keys (validated by config.Load);
// either may be nil.
func masterKeys(cfg config.Config) (current, previous *crypto.MasterKey) {
	if cfg.MasterKey != "" {
		current, _ = crypto.ParseMasterKey(cfg.MasterKey)
	}
	if cfg.MasterKeyPrevious != "" {
		previous, _ = crypto.ParseMasterKey(cfg.MasterKeyPrevious)
	}
	return current, previous
}

// workerID returns the configured worker ID or hostname-pid, so leases and logs
// name the process that holds a node run.
func workerID(cfg config.Config) string {
	if cfg.WorkerID != "" {
		return cfg.WorkerID
	}
	host, err := os.Hostname()
	if err != nil {
		host = "cocon"
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}

// setupBlobs enables binary data when COCON_BLOB_DIR or
// COCON_BLOB_S3_BUCKET is set (ADR 0038). The S3 bucket is checked at
// startup; its traffic is the server's own, not tenant traffic, so it
// does not go through the network guard.
func setupBlobs(ctx context.Context, cfg config.Config, st *store.Store, log *slog.Logger) error {
	var backend blob.Backend
	switch {
	case cfg.BlobS3.Bucket != "":
		b, err := newS3Blobs(ctx, cfg)
		if err != nil {
			return err
		}
		backend = b
	case cfg.BlobDir != "":
		fs, err := blob.NewFS(cfg.BlobDir, cfg.BlobMaxSize)
		if err != nil {
			return err
		}
		backend = fs
	default:
		log.Warn("neither COCON_BLOB_DIR nor COCON_BLOB_S3_BUCKET is set: binary data (files) is disabled")
		return nil
	}
	st.SetBlobs(backend)
	st.SetOffloadThreshold(cfg.OffloadThreshold)
	return nil
}

func newS3Blobs(ctx context.Context, cfg config.Config) (*blob.S3, error) {
	c := cfg.BlobS3
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = time.Minute
	client, err := s3.New(s3.Config{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, Region: c.Region, Endpoint: c.Endpoint},
		&http.Client{Transport: tr})
	if err != nil {
		return nil, fmt.Errorf("blob store: %w", err)
	}
	b, err := blob.NewS3(client, c.Bucket, c.Prefix, "", cfg.BlobMaxSize)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return b, b.Check(ctx)
}

// retention applies saveData and the tenants' retention policies hourly
// (ADR 0024), in batches so that no transaction grows large.
func retention(ctx context.Context, st *store.Store, log *slog.Logger) error {
	const batch, maxBatches = 500, 200
	run := func(name string, step func() (int, error)) {
		total := 0
		for range maxBatches {
			n, err := step()
			total += n
			if err != nil {
				if ctx.Err() == nil {
					log.Error("retention failed", "job", name, "err", err)
				}
				break
			}
			if n < batch {
				break
			}
		}
		if total > 0 {
			log.Info("retention", "job", name, "count", total)
		}
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		run("prune_data", func() (int, error) { return st.PruneData(ctx, store.PruneGrace, batch) })
		run("delete_executions", func() (int, error) { return st.DeleteExpired(ctx, batch) })
		run("collect_blobs", func() (int, error) { return st.CollectBlobs(ctx, store.BlobGrace, batch) })
		run("prune_audit", func() (int, error) { return st.PruneAudit(ctx, batch) })
		run("prune_approvals", func() (int, error) { return st.PruneApprovals(ctx, batch) })
		run("prune_seen_keys", func() (int, error) { return st.PruneSeenKeys(ctx, batch) })
		run("abandon_traces", func() (int, error) { return st.AbandonTraces(ctx, batch) })
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// purgeDeliveries deletes webhook deduplication keys older than 24 h, hourly.
func purgeDeliveries(ctx context.Context, st *store.Store, log *slog.Logger) error {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := st.PurgeDeliveries(ctx, 24*time.Hour); err != nil && ctx.Err() == nil {
			log.Error("purging webhook deliveries failed", "err", err)
		} else if n > 0 {
			log.Info("purged webhook deliveries", "count", n)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
