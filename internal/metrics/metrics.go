// Package metrics exposes Prometheus metrics for workers, the sweeper, the
// queue and the HTTP API (ENGINE.md §10, ADR 0020).
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/version"
)

// QueueSource returns the queue per tenant (implemented by store.Store).
type QueueSource interface {
	QueueStats(ctx context.Context) ([]store.QueueStat, error)
}

// Metrics owns a registry with all cocon metrics. It implements
// runner.Observer and the API's HTTP observer.
type Metrics struct {
	reg          *prometheus.Registry
	claimSeconds prometheus.Histogram
	claimedRuns  prometheus.Counter
	claimErrors  prometheus.Counter
	nodeSeconds  *prometheus.HistogramVec
	leaseExpired *prometheus.CounterVec
	httpSeconds  *prometheus.HistogramVec
}

// New creates the metrics. With a non-nil queue the queue gauges are
// collected at scrape time (cached for cacheFor; default 5s).
func New(queue QueueSource, cacheFor time.Duration, log *slog.Logger) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		claimSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "cocon_claim_duration_seconds", Help: "Duration of claim calls by workers.",
			Buckets: prometheus.ExponentialBuckets(0.0005, 2, 14),
		}),
		claimedRuns: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "cocon_claimed_node_runs_total", Help: "Node runs claimed by workers.",
		}),
		claimErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "cocon_claim_errors_total", Help: "Claim calls that failed.",
		}),
		nodeSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "cocon_node_run_duration_seconds", Help: "Time spent in node code per attempt, by node type and outcome.",
			Buckets: prometheus.ExponentialBuckets(0.001, 4, 10),
		}, []string{"node_type", "outcome"}),
		leaseExpired: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "cocon_lease_expiries_total", Help: "Node runs recovered by the sweeper after their lease expired, by new status.",
		}, []string{"status"}),
		httpSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "cocon_http_request_duration_seconds", Help: "HTTP API requests by method, route pattern and status code.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route", "code"}),
	}
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "cocon_build_info", Help: "Version and commit of the running binary.",
	}, []string{"version", "commit"})
	build.WithLabelValues(version.Version, version.Commit).Set(1)
	m.reg.MustRegister(m.claimSeconds, m.claimedRuns, m.claimErrors, m.nodeSeconds, m.leaseExpired, m.httpSeconds, build,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if queue != nil {
		if cacheFor <= 0 {
			cacheFor = 5 * time.Second
		}
		m.reg.MustRegister(&queueCollector{src: queue, cacheFor: cacheFor, log: log})
	}
	return m
}

// Registry returns the registry (for tests and additional collectors).
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Claimed implements runner.Observer.
func (m *Metrics) Claimed(n int, d time.Duration, err error) {
	m.claimSeconds.Observe(d.Seconds())
	m.claimedRuns.Add(float64(n))
	if err != nil {
		m.claimErrors.Inc()
	}
}

// NodeRun implements runner.Observer.
func (m *Metrics) NodeRun(nodeType, outcome string, d time.Duration) {
	m.nodeSeconds.WithLabelValues(nodeType, outcome).Observe(d.Seconds())
}

// LeaseExpired implements runner.Observer.
func (m *Metrics) LeaseExpired(status string) { m.leaseExpired.WithLabelValues(status).Inc() }

// ObserveHTTP records an API request. route is the matched ServeMux pattern
// (with or without method); unmatched requests are recorded as "unmatched"
// so arbitrary paths cannot create label values.
func (m *Metrics) ObserveHTTP(method, route string, status int, d time.Duration) {
	if _, path, ok := strings.Cut(route, " "); ok {
		route = path
	}
	if route == "" {
		route = "unmatched"
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
	default:
		method = "other"
	}
	m.httpSeconds.WithLabelValues(method, route, strconv.Itoa(status)).Observe(d.Seconds())
}

// Handler serves the metrics in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg})
}

// Serve serves GET /metrics on addr until ctx ends, and GET /healthz (200
// while the process runs), a cheap liveness probe for worker and scheduler
// processes, which have no API listener.
func (m *Metrics) Serve(ctx context.Context, addr string, log *slog.Logger) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Info("metrics server listening", "addr", addr)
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
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// queueCollector reads queue_stats() at scrape time, at most once per cacheFor.
type queueCollector struct {
	src      QueueSource
	cacheFor time.Duration
	log      *slog.Logger

	mu      sync.Mutex
	at      time.Time
	stats   []store.QueueStat
	lastErr error
}

var (
	queueRunsDesc = prometheus.NewDesc("cocon_queue_node_runs",
		"Node runs in the queue per tenant: ready (due), delayed (retry backoff) and running.", []string{"tenant_id", "state"}, nil)
	queueAgeDesc = prometheus.NewDesc("cocon_queue_oldest_ready_age_seconds",
		"Age of the oldest due node run per tenant (0 when none is waiting).", []string{"tenant_id"}, nil)
	queueUpDesc = prometheus.NewDesc("cocon_queue_stats_up",
		"1 if the last queue statistics query succeeded.", nil, nil)
)

func (c *queueCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- queueRunsDesc
	ch <- queueAgeDesc
	ch <- queueUpDesc
}

func (c *queueCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	if time.Since(c.at) >= c.cacheFor {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		stats, err := c.src.QueueStats(ctx)
		cancel()
		c.at, c.lastErr = time.Now(), err
		if err != nil {
			if c.log != nil {
				c.log.Warn("queue statistics failed", "err", err)
			}
		} else {
			c.stats = stats
		}
	}
	stats, up := c.stats, 1.0
	if c.lastErr != nil {
		stats, up = nil, 0
	}
	c.mu.Unlock()

	ch <- prometheus.MustNewConstMetric(queueUpDesc, prometheus.GaugeValue, up)
	for _, s := range stats {
		t := s.TenantID.String()
		ch <- prometheus.MustNewConstMetric(queueRunsDesc, prometheus.GaugeValue, float64(s.Ready), t, "ready")
		ch <- prometheus.MustNewConstMetric(queueRunsDesc, prometheus.GaugeValue, float64(s.Delayed), t, "delayed")
		ch <- prometheus.MustNewConstMetric(queueRunsDesc, prometheus.GaugeValue, float64(s.Running), t, "running")
		ch <- prometheus.MustNewConstMetric(queueAgeDesc, prometheus.GaugeValue, s.OldestReadySeconds, t)
	}
}
