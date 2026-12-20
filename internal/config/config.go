// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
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
	// MasterKeyPrevious (optional) is the master key being rotated away from:
	// tenant keys still wrapped by it stay readable until
	// `cocon admin rotate-master-key` has re-wrapped them (ADR 0048).
	MasterKeyPrevious string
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
	// PublicURL is the externally reachable base URL of the API, used in
	// webhook and resume URLs (default http://localhost:8080).
	PublicURL string
	// WebhookMaxBody is the largest accepted webhook request body in bytes.
	WebhookMaxBody int64
	// WebhookRateLimit is the default rate limit per webhook (requests per
	// minute, per API process).
	WebhookRateLimit int
	// WebhookResponseTimeout bounds how long a webhook request waits for the
	// workflow's answer before it gets 202 with the execution id.
	WebhookResponseTimeout time.Duration
	// BlobDir is where binary data is stored (ADR 0024); empty disables
	// binary data. Workers and API processes must share it.
	BlobDir string
	// BlobMaxSize is the largest blob in bytes.
	BlobMaxSize int64
	// OffloadThreshold: node outputs larger than this many bytes are stored
	// in the blob store instead of the database (0: never; needs a blob store).
	OffloadThreshold int
	// BlobS3 stores binary data in an S3 bucket instead of BlobDir (ADR
	// 0038); Bucket empty: not used.
	BlobS3 BlobS3
}

// BlobS3 addresses the bucket that holds binary data.
type BlobS3 struct {
	Bucket          string
	Prefix          string // key prefix, e.g. "cocon/"
	Endpoint        string // S3-compatible service; empty: AWS
	Region          string // default us-east-1
	AccessKeyID     string
	SecretAccessKey string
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
		MasterKeyPrevious:    getenv("COCON_MASTER_KEY_PREVIOUS"),
		HTTPAllowedCIDRs:     getenv("COCON_HTTP_ALLOWED_CIDRS"),
		WorkerConcurrency:    16,
		WorkerLease:          30 * time.Second,
		SweepInterval:        10 * time.Second,
		PublicURL:            strings.TrimRight(orDefault(getenv("COCON_PUBLIC_URL"), "http://localhost:8080"), "/"),
		WebhookMaxBody:       1 << 20,
		WebhookRateLimit:     600,

		WebhookResponseTimeout: 30 * time.Second,
		BlobDir:                getenv("COCON_BLOB_DIR"),
		BlobMaxSize:            256 << 20,
		OffloadThreshold:       1 << 20,
		BlobS3: BlobS3{
			Bucket:          getenv("COCON_BLOB_S3_BUCKET"),
			Prefix:          getenv("COCON_BLOB_S3_PREFIX"),
			Endpoint:        getenv("COCON_BLOB_S3_ENDPOINT"),
			Region:          getenv("COCON_BLOB_S3_REGION"),
			AccessKeyID:     getenv("COCON_BLOB_S3_ACCESS_KEY_ID"),
			SecretAccessKey: getenv("COCON_BLOB_S3_SECRET_ACCESS_KEY"),
		},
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
	if path := getenv("COCON_MASTER_KEY_PREVIOUS_FILE"); path != "" {
		switch b, err := readFile(path); {
		case cfg.MasterKeyPrevious != "":
			errs = append(errs, errors.New("set either COCON_MASTER_KEY_PREVIOUS or COCON_MASTER_KEY_PREVIOUS_FILE, not both"))
		case err != nil:
			errs = append(errs, fmt.Errorf("COCON_MASTER_KEY_PREVIOUS_FILE: %w", err))
		default:
			// An empty file means "no rotation in progress" (the Compose
			// bundle always mounts one).
			cfg.MasterKeyPrevious = strings.TrimSpace(string(b))
		}
	}
	var current, previous *crypto.MasterKey
	if cfg.MasterKey != "" {
		var err error
		if current, err = crypto.ParseMasterKey(cfg.MasterKey); err != nil {
			errs = append(errs, fmt.Errorf("COCON_MASTER_KEY: %w", err))
		}
	}
	if cfg.MasterKeyPrevious != "" {
		var err error
		switch previous, err = crypto.ParseMasterKey(cfg.MasterKeyPrevious); {
		case err != nil:
			errs = append(errs, fmt.Errorf("COCON_MASTER_KEY_PREVIOUS: %w", err))
		case cfg.MasterKey == "":
			errs = append(errs, errors.New("COCON_MASTER_KEY_PREVIOUS needs COCON_MASTER_KEY (the new key)"))
		case current != nil && current.ID() == previous.ID():
			errs = append(errs, errors.New("COCON_MASTER_KEY_PREVIOUS is the same key as COCON_MASTER_KEY"))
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
	if u, err := url.Parse(cfg.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("COCON_PUBLIC_URL: must be an http(s) URL, got %q", cfg.PublicURL))
	}
	if v := getenv("COCON_WEBHOOK_MAX_BODY"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1024 || n > 256<<20 {
			errs = append(errs, fmt.Errorf("COCON_WEBHOOK_MAX_BODY: must be a byte count between 1024 and %d, got %q", 256<<20, v))
		} else {
			cfg.WebhookMaxBody = n
		}
	}
	if path := getenv("COCON_BLOB_S3_SECRET_ACCESS_KEY_FILE"); path != "" {
		switch b, err := readFile(path); {
		case cfg.BlobS3.SecretAccessKey != "":
			errs = append(errs, errors.New("set either COCON_BLOB_S3_SECRET_ACCESS_KEY or COCON_BLOB_S3_SECRET_ACCESS_KEY_FILE, not both"))
		case err != nil:
			errs = append(errs, fmt.Errorf("COCON_BLOB_S3_SECRET_ACCESS_KEY_FILE: %w", err))
		default:
			cfg.BlobS3.SecretAccessKey = strings.TrimSpace(string(b))
		}
	}
	if cfg.BlobS3.Bucket != "" {
		if cfg.BlobDir != "" {
			errs = append(errs, errors.New("set either COCON_BLOB_DIR or COCON_BLOB_S3_BUCKET, not both"))
		}
		if cfg.BlobS3.AccessKeyID == "" || cfg.BlobS3.SecretAccessKey == "" {
			errs = append(errs, errors.New("COCON_BLOB_S3_BUCKET needs COCON_BLOB_S3_ACCESS_KEY_ID and COCON_BLOB_S3_SECRET_ACCESS_KEY"))
		}
		if e := cfg.BlobS3.Endpoint; e != "" {
			if u, err := url.Parse(e); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("COCON_BLOB_S3_ENDPOINT: must be an http(s) URL, got %q", e))
			}
		}
	}
	if v := getenv("COCON_BLOB_MAX_SIZE"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1024 || n > 16<<30 {
			errs = append(errs, fmt.Errorf("COCON_BLOB_MAX_SIZE: must be a byte count between 1024 and %d, got %q", int64(16<<30), v))
		} else {
			cfg.BlobMaxSize = n
		}
	}
	if v := getenv("COCON_OFFLOAD_THRESHOLD"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || (n != 0 && (n < 1024 || n > 16<<20)) {
			errs = append(errs, fmt.Errorf("COCON_OFFLOAD_THRESHOLD: must be 0 or a byte count between 1024 and %d, got %q", 16<<20, v))
		} else {
			cfg.OffloadThreshold = n
		}
	}
	if v := getenv("COCON_WEBHOOK_RATE_LIMIT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1_000_000 {
			errs = append(errs, fmt.Errorf("COCON_WEBHOOK_RATE_LIMIT: must be requests per minute between 1 and 1000000, got %q", v))
		} else {
			cfg.WebhookRateLimit = n
		}
	}
	for _, d := range []struct {
		name string
		dst  *time.Duration
		min  time.Duration
	}{{"COCON_WORKER_LEASE", &cfg.WorkerLease, 300 * time.Millisecond}, {"COCON_SWEEP_INTERVAL", &cfg.SweepInterval, 100 * time.Millisecond},
		{"COCON_WEBHOOK_RESPONSE_TIMEOUT", &cfg.WebhookResponseTimeout, 100 * time.Millisecond}} {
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
