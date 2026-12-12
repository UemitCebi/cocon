package metrics_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/metrics"
	"cocon.xebi.io/internal/store"
)

var _ runner.Observer = (*metrics.Metrics)(nil)

type fakeQueue struct {
	calls int
	stats []store.QueueStat
	err   error
}

func (f *fakeQueue) QueueStats(context.Context) ([]store.QueueStat, error) {
	f.calls++
	return f.stats, f.err
}

func scrape(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status %d", rec.Code)
	}
	return rec.Body.String()
}

func TestObserverMetrics(t *testing.T) {
	m := metrics.New(nil, 0, nil)
	m.Claimed(3, 2*time.Millisecond, nil)
	m.Claimed(0, time.Millisecond, errors.New("db down"))
	m.NodeRun("core.set@1", runner.OutcomeSucceeded, 10*time.Millisecond)
	m.NodeRun("core.set@1", runner.OutcomeFailed, time.Millisecond)
	m.LeaseExpired("interrupted")
	m.ObserveHTTP("GET", "GET /v1/workflows/{id}", 200, time.Millisecond)
	m.ObserveHTTP("BREW", "", 404, time.Millisecond)

	body := scrape(t, m)
	for _, want := range []string{
		"cocon_claimed_node_runs_total 3",
		"cocon_claim_errors_total 1",
		"cocon_claim_duration_seconds_count 2",
		`cocon_node_run_duration_seconds_count{node_type="core.set@1",outcome="succeeded"} 1`,
		`cocon_node_run_duration_seconds_count{node_type="core.set@1",outcome="failed"} 1`,
		`cocon_lease_expiries_total{status="interrupted"} 1`,
		`cocon_http_request_duration_seconds_count{code="200",method="GET",route="/v1/workflows/{id}"} 1`,
		`cocon_http_request_duration_seconds_count{code="404",method="other",route="unmatched"} 1`,
		"cocon_build_info{",
		"go_goroutines",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "cocon_queue_") {
		t.Error("queue metrics without a queue source")
	}
}

func TestQueueCollector(t *testing.T) {
	tenant := uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	q := &fakeQueue{stats: []store.QueueStat{{TenantID: tenant, Ready: 4, Delayed: 1, Running: 2, OldestReadySeconds: 1.5}}}
	m := metrics.New(q, time.Hour, nil)

	body := scrape(t, m)
	for _, want := range []string{
		`cocon_queue_node_runs{state="ready",tenant_id="` + tenant.String() + `"} 4`,
		`cocon_queue_node_runs{state="delayed",tenant_id="` + tenant.String() + `"} 1`,
		`cocon_queue_node_runs{state="running",tenant_id="` + tenant.String() + `"} 2`,
		`cocon_queue_oldest_ready_age_seconds{tenant_id="` + tenant.String() + `"} 1.5`,
		"cocon_queue_stats_up 1",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	scrape(t, m)
	if q.calls != 1 {
		t.Errorf("queue queried %d times, want 1 (cached)", q.calls)
	}

	failing := metrics.New(&fakeQueue{err: errors.New("down")}, time.Hour, nil)
	if n, err := testutil.GatherAndCount(failing.Registry(), "cocon_queue_node_runs"); err != nil || n != 0 {
		t.Errorf("queue series on error: %d, %v", n, err)
	}
	if !strings.Contains(scrape(t, failing), "cocon_queue_stats_up 0") {
		t.Error("cocon_queue_stats_up must be 0 after an error")
	}
}
