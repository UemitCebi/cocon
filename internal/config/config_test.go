package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon"}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MigrationDatabaseURL != cfg.DatabaseURL {
		t.Errorf("migration URL should default to database URL, got %q", cfg.MigrationDatabaseURL)
	}
	if cfg.HTTPAddr != ":8080" || cfg.LogFormat != "json" || cfg.LogLevel != slog.LevelInfo || cfg.ShutdownTimeout != 30*time.Second || cfg.WorkerConcurrency != 16 {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	_, err := Load(env(map[string]string{
		"COCON_LOG_LEVEL":          "loud",
		"COCON_LOG_FORMAT":         "xml",
		"COCON_SHUTDOWN_TIMEOUT":   "soon",
		"COCON_WORKER_CONCURRENCY": "0",
		"COCON_DATABASE_MAX_CONNS": "x",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"COCON_DATABASE_URL", "COCON_LOG_LEVEL", "COCON_LOG_FORMAT", "COCON_SHUTDOWN_TIMEOUT", "COCON_WORKER_CONCURRENCY", "COCON_DATABASE_MAX_CONNS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}
