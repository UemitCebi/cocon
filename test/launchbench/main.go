// Command launchbench drives a disposable Compose stack over its public API.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"cocon.xebi.io/internal/workflow"
)

const (
	clients       = 32
	fullAttempts  = 300
	smokeAttempts = 8
	warmup        = 32
	rounds        = 3
	poll          = 10 * time.Millisecond
	timeout       = 30 * time.Second
)

type workload struct {
	name     string
	nodes    int
	parallel bool
}

func (w workload) definition() workflow.Definition {
	d := workflow.Definition{SchemaVersion: 2, Name: w.name,
		Nodes: []workflow.Node{{ID: "start", Name: "start", Type: "core.manualTrigger@1"}}}
	from := "start"
	for i := 1; i <= w.nodes; i++ {
		id := fmt.Sprintf("n%d", i)
		d.Nodes = append(d.Nodes, workflow.Node{ID: id, Name: id, Type: "core.noop@1"})
		d.Connections = append(d.Connections, workflow.Connection{From: from, FromPort: "main", To: id, ToPort: "main"})
		if !w.parallel {
			from = id
		}
	}
	return d
}

var errNotFound = errors.New("not found")

type api struct {
	client      *http.Client
	base, token string
}

func (a api) request(ctx context.Context, path string, body any, out any) error {
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPost
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type sample struct {
	submit, complete time.Duration
	err              error
}

func (a api) execute(id string, nodes int) sample {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var started struct{ ExecutionID string }
	start := time.Now()
	err := a.request(ctx, "/workflows/"+id+"/executions", map[string]any{"input": []map[string]int{{"n": 1}}}, &started)
	if err != nil {
		return sample{err: err}
	}
	if started.ExecutionID == "" {
		return sample{err: errors.New("missing execution ID")}
	}
	s := sample{submit: time.Since(start)}
	for {
		var ex struct {
			Status   string
			NodeRuns []struct{ NodeID, Status string }
		}
		s.err = a.request(ctx, "/executions/"+started.ExecutionID, nil, &ex)
		if s.err != nil {
			return s
		}
		if ex.Status == "running" {
			time.Sleep(poll)
			continue
		}
		if ex.Status != "succeeded" {
			s.err = fmt.Errorf("execution status %q", ex.Status)
			return s
		}
		// The manual trigger supplies input without consuming a worker slot.
		done := map[string]bool{}
		for _, r := range ex.NodeRuns {
			if r.NodeID != "start" && r.Status == "succeeded" {
				done[r.NodeID] = true
			}
		}
		if len(done) != nodes {
			s.err = fmt.Errorf("expected %d successful nodes, got %d", nodes, len(done))
			return s
		}
		s.complete = time.Since(start)
		return s
	}
}

type latency struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

func percentiles(values []time.Duration) *latency {
	if len(values) == 0 {
		return nil
	}
	slices.Sort(values)
	ms := func(p int) float64 { return float64(values[(p*len(values)-1)/100]) / float64(time.Millisecond) }
	return &latency{ms(50), ms(95), ms(99)}
}

type result struct {
	Seconds    float64  `json:"seconds"`
	Succeeded  int      `json:"succeeded"`
	Errors     int      `json:"errors"`
	Timeouts   int      `json:"timeouts"`
	Executions float64  `json:"executions_per_second"`
	Nodes      float64  `json:"node_runs_per_second"`
	Submit     *latency `json:"submission_ms"`
	Complete   *latency `json:"completion_ms"`
}

func summarize(samples []sample, seconds float64, nodes int) result {
	r := result{Seconds: seconds}
	var submit, complete []time.Duration
	for _, s := range samples {
		if s.submit > 0 {
			submit = append(submit, s.submit)
		}
		switch {
		case errors.Is(s.err, context.DeadlineExceeded):
			r.Timeouts++
		case s.err != nil:
			r.Errors++
		default:
			complete = append(complete, s.complete)
		}
	}
	r.Succeeded = len(complete)
	r.Executions = float64(r.Succeeded) / seconds
	r.Nodes = r.Executions * float64(nodes)
	r.Submit, r.Complete = percentiles(submit), percentiles(complete)
	return r
}

func (a api) run(id string, nodes, count int) result {
	samples := make([]sample, count)
	jobs := make(chan int, count)
	for i := range samples {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	start := time.Now()
	for range clients {
		wg.Go(func() {
			for i := range jobs {
				samples[i] = a.execute(id, nodes)
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	for _, s := range samples {
		if s.err != nil {
			log.Printf("first error: %v", s.err)
			break
		}
	}
	return summarize(samples, elapsed.Seconds(), nodes)
}

func (a api) publish(project string, d workflow.Definition) (string, error) {
	var created struct{ ID string }
	ctx := context.Background()
	if err := a.request(ctx, "/projects/"+project+"/workflows", map[string]any{"definition": d}, &created); err != nil {
		return "", err
	}
	return created.ID, a.request(ctx, "/workflows/"+created.ID+"/publish", struct{}{}, &struct{}{})
}

func main() {
	ca, err := os.ReadFile(os.Getenv("BENCH_CA"))
	if err != nil {
		log.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		log.Fatal("invalid CA")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: clients}
	a := api{&http.Client{Transport: tr, Timeout: timeout}, "https://localhost:" + os.Getenv("BENCH_PORT") + "/v1", os.Getenv("BENCH_TOKEN")}
	enc := json.NewEncoder(os.Stdout)
	suite := "launch"
	if len(os.Args) == 2 {
		suite = os.Args[1]
	}
	// Keep three rounds even for smoke to test the release signal between pairs.
	attempts := fullAttempts
	switch suite {
	case "launch":
		a.throughput(enc, attempts)
		return
	case "smoke":
		attempts = smokeAttempts
		a.throughput(enc, attempts)
	case "resilience":
	default:
		log.Fatalf("unknown benchmark suite %q", suite)
	}
	if err := a.resilience(enc, attempts); err != nil {
		log.Fatal(err)
	}
}

func (a api) throughput(enc *json.Encoder, attempts int) {
	for _, w := range []workload{{"minimal", 1, false}, {"chain", 10, false}, {"fanout", 8, true}} {
		id, err := a.publish(os.Getenv("BENCH_PROJECT"), w.definition())
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: warming up", w.name)
		run := a.run(id, w.nodes, warmup)
		var measured []result
		if run.Succeeded == warmup {
			for i := range rounds {
				r := a.run(id, w.nodes, attempts)
				log.Printf("%s round %d: %.1f executions/s, %d errors, %d timeouts", w.name, i+1, r.Executions, r.Errors, r.Timeouts)
				measured = append(measured, r)
				if r.Succeeded != attempts {
					break
				}
			}
		}
		summary := median(measured, attempts)
		if err := enc.Encode(map[string]any{
			"workload": w.name, "nodes": w.nodes, "clients": clients,
			"poll_ms": poll.Milliseconds(), "timeout_ms": timeout.Milliseconds(),
			"attempts": attempts, "warmup": run, "rounds": measured, "median": summary,
		}); err != nil {
			log.Fatal(err)
		}
		if summary == nil {
			os.Exit(1)
		}
	}
}

// Median of each reported metric across the three complete rounds.
func median(rs []result, attempts int) *result {
	if len(rs) != rounds {
		return nil
	}
	for _, r := range rs {
		if r.Errors+r.Timeouts != 0 || r.Succeeded != attempts {
			return nil
		}
	}
	mid := func(a, b, c float64) float64 {
		return max(min(a, b), min(max(a, b), c))
	}
	lat := func(a, b, c *latency) *latency {
		return &latency{mid(a.P50, b.P50, c.P50), mid(a.P95, b.P95, c.P95), mid(a.P99, b.P99, c.P99)}
	}
	a, b, c := rs[0], rs[1], rs[2]
	return &result{Seconds: mid(a.Seconds, b.Seconds, c.Seconds), Succeeded: attempts,
		Executions: mid(a.Executions, b.Executions, c.Executions), Nodes: mid(a.Nodes, b.Nodes, c.Nodes),
		Submit: lat(a.Submit, b.Submit, c.Submit), Complete: lat(a.Complete, b.Complete, c.Complete)}
}
