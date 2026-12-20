package config

import (
	"log/slog"
	"os"
	"path/filepath"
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
	if cfg.HTTPAddr != ":8080" || cfg.MetricsAddr != "127.0.0.1:9464" || cfg.LogFormat != "json" || cfg.LogLevel != slog.LevelInfo || cfg.ShutdownTimeout != 30*time.Second || cfg.WorkerConcurrency != 16 ||
		cfg.WorkerLease != 30*time.Second || cfg.SweepInterval != 10*time.Second {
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
		"COCON_MASTER_KEY":         "short",
		"COCON_HTTP_ALLOWED_CIDRS": "10.0.0.0/99",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"COCON_DATABASE_URL", "COCON_LOG_LEVEL", "COCON_LOG_FORMAT", "COCON_SHUTDOWN_TIMEOUT", "COCON_WORKER_CONCURRENCY", "COCON_DATABASE_MAX_CONNS", "COCON_MASTER_KEY", "COCON_HTTP_ALLOWED_CIDRS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestMasterKeyFile(t *testing.T) {
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	path := t.TempDir() + "/key"
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "x", "COCON_MASTER_KEY_FILE": path}))
	if err != nil || cfg.MasterKey != key {
		t.Fatalf("got %q %v", cfg.MasterKey, err)
	}
	if _, err := Load(env(map[string]string{"COCON_DATABASE_URL": "x", "COCON_MASTER_KEY_FILE": path, "COCON_MASTER_KEY": key})); err == nil {
		t.Fatal("both accepted")
	}
}

func TestMasterKeyPrevious(t *testing.T) {
	keyA := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	keyB := "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA="
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir + "/" + name
	}
	empty, prev := write("empty", "\n"), write("prev", keyA+"\n")

	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "x", "COCON_MASTER_KEY": keyB, "COCON_MASTER_KEY_PREVIOUS_FILE": prev}))
	if err != nil || cfg.MasterKeyPrevious != keyA {
		t.Fatalf("file: got %q %v", cfg.MasterKeyPrevious, err)
	}
	cfg, err = Load(env(map[string]string{"COCON_DATABASE_URL": "x", "COCON_MASTER_KEY": keyB, "COCON_MASTER_KEY_PREVIOUS_FILE": empty}))
	if err != nil || cfg.MasterKeyPrevious != "" {
		t.Fatalf("empty file means none: got %q %v", cfg.MasterKeyPrevious, err)
	}
	for name, vars := range map[string]map[string]string{
		"without current": {"COCON_MASTER_KEY_PREVIOUS": keyA},
		"same as current": {"COCON_MASTER_KEY": keyA, "COCON_MASTER_KEY_PREVIOUS": keyA},
		"invalid":         {"COCON_MASTER_KEY": keyB, "COCON_MASTER_KEY_PREVIOUS": "short"},
		"both forms":      {"COCON_MASTER_KEY": keyB, "COCON_MASTER_KEY_PREVIOUS": keyA, "COCON_MASTER_KEY_PREVIOUS_FILE": prev},
	} {
		vars["COCON_DATABASE_URL"] = "x"
		if _, err := Load(env(vars)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMetricsAddrOff(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_METRICS_ADDR": "off"}))
	if err != nil || cfg.MetricsAddr != "" {
		t.Fatalf("MetricsAddr %q, err %v", cfg.MetricsAddr, err)
	}
}

func TestLeaseAndSweepInterval(t *testing.T) {
	base := map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_WORKER_LEASE": "2s", "COCON_SWEEP_INTERVAL": "500ms"}
	cfg, err := Load(env(base))
	if err != nil || cfg.WorkerLease != 2*time.Second || cfg.SweepInterval != 500*time.Millisecond {
		t.Fatalf("%+v %v", cfg, err)
	}
	base["COCON_WORKER_LEASE"] = "10ms"
	if _, err := Load(env(base)); err == nil {
		t.Error("lease below the minimum must be rejected")
	}
}

func TestWebhookSettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon"}))
	if err != nil || cfg.PublicURL != "http://localhost:8080" || cfg.WebhookMaxBody != 1<<20 || cfg.WebhookRateLimit != 600 || cfg.WebhookResponseTimeout != 30*time.Second {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	cfg, err = Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_PUBLIC_URL": "https://flows.example.com/",
		"COCON_WEBHOOK_MAX_BODY": "4096", "COCON_WEBHOOK_RATE_LIMIT": "5", "COCON_WEBHOOK_RESPONSE_TIMEOUT": "2s"}))
	if err != nil || cfg.PublicURL != "https://flows.example.com" || cfg.WebhookMaxBody != 4096 || cfg.WebhookRateLimit != 5 || cfg.WebhookResponseTimeout != 2*time.Second {
		t.Fatalf("set: %+v %v", cfg, err)
	}
	_, err = Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_PUBLIC_URL": "flows.example.com",
		"COCON_WEBHOOK_MAX_BODY": "10", "COCON_WEBHOOK_RATE_LIMIT": "0", "COCON_WEBHOOK_RESPONSE_TIMEOUT": "1ms"}))
	for _, want := range []string{"COCON_PUBLIC_URL", "COCON_WEBHOOK_MAX_BODY", "COCON_WEBHOOK_RATE_LIMIT", "COCON_WEBHOOK_RESPONSE_TIMEOUT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
}

func TestBlobS3Settings(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(keyFile, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_BLOB_S3_BUCKET": "files",
		"COCON_BLOB_S3_PREFIX": "cocon/", "COCON_BLOB_S3_ENDPOINT": "https://s3.example.com", "COCON_BLOB_S3_REGION": "eu-central-1",
		"COCON_BLOB_S3_ACCESS_KEY_ID": "AKID", "COCON_BLOB_S3_SECRET_ACCESS_KEY_FILE": keyFile}))
	want := BlobS3{Bucket: "files", Prefix: "cocon/", Endpoint: "https://s3.example.com", Region: "eu-central-1", AccessKeyID: "AKID", SecretAccessKey: "s3cret"}
	if err != nil || cfg.BlobS3 != want {
		t.Fatalf("set: %+v %v", cfg.BlobS3, err)
	}
	_, err = Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_BLOB_DIR": "/data", "COCON_BLOB_S3_BUCKET": "files",
		"COCON_BLOB_S3_ENDPOINT": "ftp://x"}))
	for _, want := range []string{"COCON_BLOB_DIR or COCON_BLOB_S3_BUCKET", "COCON_BLOB_S3_ACCESS_KEY_ID", "COCON_BLOB_S3_ENDPOINT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
}

func TestBlobSettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon"}))
	if err != nil || cfg.BlobDir != "" || cfg.BlobMaxSize != 256<<20 || cfg.OffloadThreshold != 1<<20 {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	cfg, err = Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_BLOB_DIR": "/data/blobs",
		"COCON_BLOB_MAX_SIZE": "2048", "COCON_OFFLOAD_THRESHOLD": "0"}))
	if err != nil || cfg.BlobDir != "/data/blobs" || cfg.BlobMaxSize != 2048 || cfg.OffloadThreshold != 0 {
		t.Fatalf("set: %+v %v", cfg, err)
	}
	_, err = Load(env(map[string]string{"COCON_DATABASE_URL": "postgres://app@db/cocon", "COCON_BLOB_MAX_SIZE": "1", "COCON_OFFLOAD_THRESHOLD": "10"}))
	for _, want := range []string{"COCON_BLOB_MAX_SIZE", "COCON_OFFLOAD_THRESHOLD"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
}
