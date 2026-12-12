// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/netguard"
)

// Config is the complete runtime configuration of a cocon process.
type Config struct {
	// DatabaseURL is used by the running application. It must connect as a role
	// that is subject to row-level security (not a superuser, no BYPASSRLS).
	DatabaseURL string
	// MigrationDatabaseURL is used by `cocon migrate` and must connect as the
	// schema owner. Defaults to DatabaseURL.
	MigrationDatabaseURL string
	HTTPAddr             string
	// MetricsAddr serves GET /metrics (Prometheus); empty disables it
	// (COCON_METRICS_ADDR=off).
	MetricsAddr     string
	LogLevel        slog.Level
	LogFormat       string // "json" or "text"
	ShutdownTimeout time.Duration
	// DatabaseMaxConns is the pool size; 0 means worker concurrency + 8.
	DatabaseMaxConns int
	// MasterKey (base64, 32 bytes) wraps the tenant keys that encrypt
	// credentials. Empty: credentials cannot be used.
	MasterKey string
	// HTTPAllowedCIDRs are destinations nodes may reach although they are
	// internal ranges (comma-separated CIDRs or IPs).
	HTTPAllowedCIDRs string
	// WorkerID identifies this process in leases and logs (default hostname-pid).
	WorkerID string
	// WorkerConcurrency is the number of node runs a worker executes in parallel.
	WorkerConcurrency int
	// WorkerLease is how long a claimed run stays leased without a heartbeat;
	// a crashed worker's runs are recovered after it (heartbeats every lease/3).
	WorkerLease time.Duration
	// SweepInterval is how often the scheduler role looks for expired leases.
	SweepInterval time.Duration
}

// Load reads the configuration using getenv (usually os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		DatabaseURL:          getenv("COCON_DATABASE_URL"),
		MigrationDatabaseURL: getenv("COCON_MIGRATION_DATABASE_URL"),
		HTTPAddr:             orDefault(getenv("COCON_HTTP_ADDR"), ":8080"),
		MetricsAddr:          orDefault(getenv("COCON_METRICS_ADDR"), "127.0.0.1:9464"),
		LogFormat:            strings.ToLower(orDefault(getenv("COCON_LOG_FORMAT"), "json")),
		ShutdownTimeout:      30 * time.Second,
		WorkerID:             getenv("COCON_WORKER_ID"),
		MasterKey:            getenv("COCON_MASTER_KEY"),
		HTTPAllowedCIDRs:     getenv("COCON_HTTP_ALLOWED_CIDRS"),
		WorkerConcurrency:    16,
		WorkerLease:          30 * time.Second,
		SweepInterval:        10 * time.Second,
	}
	var errs []error

	if strings.EqualFold(cfg.MetricsAddr, "off") {
		cfg.MetricsAddr = ""
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("COCON_DATABASE_URL is required"))
	}
	if cfg.MigrationDatabaseURL == "" {
		cfg.MigrationDatabaseURL = cfg.DatabaseURL
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(orDefault(getenv("COCON_LOG_LEVEL"), "info"))); err != nil {
		errs = append(errs, fmt.Errorf("COCON_LOG_LEVEL: %w", err))
	}
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("COCON_LOG_FORMAT: must be json or text, got %q", cfg.LogFormat))
	}
	if v := getenv("COCON_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("COCON_SHUTDOWN_TIMEOUT: invalid duration %q", v))
		} else {
			cfg.ShutdownTimeout = d
		}
	}
	if path := getenv("COCON_MASTER_KEY_FILE"); path != "" {
		switch b, err := readFile(path); {
		case cfg.MasterKey != "":
			errs = append(errs, errors.New("set either COCON_MASTER_KEY or COCON_MASTER_KEY_FILE, not both"))
		case err != nil:
			errs = append(errs, fmt.Errorf("COCON_MASTER_KEY_FILE: %w", err))
		default:
			cfg.MasterKey = strings.TrimSpace(string(b))
		}
	}
	if cfg.MasterKey != "" {
		if _, err := crypto.ParseMasterKey(cfg.MasterKey); err != nil {
			errs = append(errs, fmt.Errorf("COCON_MASTER_KEY: %w", err))
		}
	}
	if _, err := netguard.ParseCIDRs(cfg.HTTPAllowedCIDRs); err != nil {
		errs = append(errs, fmt.Errorf("COCON_HTTP_ALLOWED_CIDRS: %w", err))
	}
	if v := getenv("COCON_DATABASE_MAX_CONNS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 2 || n > 10000 {
			errs = append(errs, fmt.Errorf("COCON_DATABASE_MAX_CONNS: must be an integer between 2 and 10000, got %q", v))
		} else {
			cfg.DatabaseMaxConns = n
		}
	}
	if v := getenv("COCON_WORKER_CONCURRENCY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1024 {
			errs = append(errs, fmt.Errorf("COCON_WORKER_CONCURRENCY: must be an integer between 1 and 1024, got %q", v))
		} else {
			cfg.WorkerConcurrency = n
		}
	}
	for _, d := range []struct {
		name string
		dst  *time.Duration
		min  time.Duration
	}{{"COCON_WORKER_LEASE", &cfg.WorkerLease, 300 * time.Millisecond}, {"COCON_SWEEP_INTERVAL", &cfg.SweepInterval, 100 * time.Millisecond}} {
		v := getenv(d.name)
		if v == "" {
			continue
		}
		if p, err := time.ParseDuration(v); err != nil || p < d.min || p > time.Hour {
			errs = append(errs, fmt.Errorf("%s: must be a duration between %s and 1h, got %q", d.name, d.min, v))
		} else {
			*d.dst = p
		}
	}
	return cfg, errors.Join(errs...)
}

// readFile is a variable so tests can stub it.
var readFile = os.ReadFile

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
