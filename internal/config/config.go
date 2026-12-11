// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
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
	LogLevel             slog.Level
	LogFormat            string // "json" or "text"
	ShutdownTimeout      time.Duration
	// DatabaseMaxConns is the pool size; 0 means worker concurrency + 8.
	DatabaseMaxConns int
	// WorkerID identifies this process in leases and logs (default hostname-pid).
	WorkerID string
	// WorkerConcurrency is the number of node runs a worker executes in parallel.
	WorkerConcurrency int
}

// Load reads the configuration using getenv (usually os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		DatabaseURL:          getenv("COCON_DATABASE_URL"),
		MigrationDatabaseURL: getenv("COCON_MIGRATION_DATABASE_URL"),
		HTTPAddr:             orDefault(getenv("COCON_HTTP_ADDR"), ":8080"),
		LogFormat:            strings.ToLower(orDefault(getenv("COCON_LOG_FORMAT"), "json")),
		ShutdownTimeout:      30 * time.Second,
		WorkerID:             getenv("COCON_WORKER_ID"),
		WorkerConcurrency:    16,
	}
	var errs []error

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
	return cfg, errors.Join(errs...)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
