package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDefinitions(t *testing.T) {
	for _, w := range []workload{{"minimal", 1, false}, {"chain", 10, false}, {"fanout", 8, true}} {
		d := w.definition()
		if len(d.Nodes) != w.nodes+1 || len(d.Connections) != w.nodes || d.Nodes[0].Type != "core.manualTrigger@1" {
			t.Fatal(d)
		}
		for i, c := range d.Connections {
			from := "start"
			if i > 0 && !w.parallel {
				from = fmt.Sprintf("n%d", i)
			}
			if c.From != from || c.To != d.Nodes[i+1].ID || d.Nodes[i+1].Type != "core.noop@1" {
				t.Fatal(c)
			}
		}
	}
}

func TestSummary(t *testing.T) {
	var samples []sample
	for i := 100; i > 0; i-- {
		samples = append(samples, sample{submit: time.Millisecond, complete: time.Duration(i) * time.Millisecond})
	}
	samples = append(samples, sample{err: errors.New("rejected")}, sample{submit: time.Second, err: context.DeadlineExceeded})
	r := summarize(samples, 2, 8)
	if r.Errors != 1 || r.Timeouts != 1 || r.Succeeded != 100 || r.Executions != 50 || r.Nodes != 400 || *r.Complete != (latency{50, 95, 99}) || r.Submit.P99 != 1 {
		t.Fatal(r)
	}
	if percentiles(nil) != nil {
		t.Fatal("empty distribution should be null")
	}
}

func TestExecute(t *testing.T) {
	for _, tc := range []struct {
		status string
		nodes  int
		ok     bool
	}{{"succeeded", 1, true}, {"succeeded", 2, false}, {"failed", 1, false}} {
		polls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /workflows/w/executions":
				fmt.Fprint(w, `{"executionId":"e"}`)
			case "GET /executions/e":
				polls++
				if polls == 1 {
					fmt.Fprint(w, `{"status":"running"}`)
					return
				}
				fmt.Fprintf(w, `{"status":%q,"nodeRuns":[{"nodeId":"start","status":"succeeded"},{"nodeId":"n1","status":"succeeded"}]}`, tc.status)
			default:
				http.NotFound(w, r)
			}
		}))
		s := (api{server.Client(), server.URL, "test"}).execute("w", tc.nodes)
		server.Close()
		if (s.err == nil) != tc.ok || s.submit <= 0 || polls != 2 {
			t.Fatal(s)
		}
	}
}

func TestMedian(t *testing.T) {
	var rs []result
	for _, v := range []float64{8, 2, 5} {
		rs = append(rs, result{Succeeded: fullAttempts, Executions: v, Submit: &latency{1, v, 10}, Complete: &latency{v, 10, 20}})
	}
	if m := median(rs, fullAttempts); m == nil || m.Executions != 5 || m.Submit.P95 != 5 || m.Complete.P50 != 5 {
		t.Fatal(m)
	}
	if median(rs, smokeAttempts) != nil {
		t.Fatal("full and smoke batch sizes cannot be mixed")
	}
	for i := range rs {
		rs[i].Succeeded = smokeAttempts
	}
	if median(rs, smokeAttempts) == nil {
		t.Fatal("missing smoke median")
	}
	rs[2].Errors++
	if median(rs, smokeAttempts) != nil || median(rs[:2], smokeAttempts) != nil {
		t.Fatal("failed or incomplete run has a median")
	}
}
