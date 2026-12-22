package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRecoveryContract(t *testing.T) {
	checkpoint := nodeRun{NodeID: "n1", Status: "succeeded", FinishedAt: "before"}
	wait := nodeRun{NodeID: "n2", Status: "succeeded", Attempt: 1, CrashRecoveries: 1}
	end := nodeRun{NodeID: "n3", Status: "succeeded"}
	post := wait
	post.Status = "interrupted"
	replayed := checkpoint
	replayed.FinishedAt = "after"
	missing := wait
	missing.CrashRecoveries = 0
	for _, tc := range []struct {
		name     string
		post, ok bool
		status   string
		runs     []nodeRun
	}{
		{"resume", false, true, "succeeded", []nodeRun{checkpoint, wait, end}},
		{"interrupt", true, true, "failed", []nodeRun{checkpoint, post}},
		{"replay", false, false, "succeeded", []nodeRun{replayed, wait, end}},
		{"no takeover", false, false, "succeeded", []nodeRun{checkpoint, missing, end}},
		{"missing successor", false, false, "succeeded", []nodeRun{checkpoint, wait}},
		{"unsafe continuation", true, false, "failed", []nodeRun{checkpoint, post, end}},
		{"automatic POST retry", true, false, "succeeded", []nodeRun{checkpoint, wait, end}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyRecovery(checkpoint, execution{tc.status, tc.runs}, tc.post); (err == nil) != tc.ok {
				t.Fatalf("expected ok=%v, got %v", tc.ok, err)
			}
		})
	}
}

func TestTenantProbe(t *testing.T) {
	for _, tc := range []struct {
		foreign int
		marker  string
		ok      bool
	}{
		{404, "own", true}, {200, "own", false}, {500, "own", false}, {404, "other", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer other" {
				w.WriteHeader(tc.foreign)
				fmt.Fprint(w, "{}")
				return
			}
			switch r.URL.Path {
			case "/workflows/w/executions":
				fmt.Fprint(w, `{"executionId":"e"}`)
			case "/executions/e":
				fmt.Fprint(w, `{"status":"succeeded"}`)
			case "/executions/e/node-runs/n1":
				fmt.Fprintf(w, `{"outputs":{"main":[{"marker":%q}]}}`, tc.marker)
			default:
				http.NotFound(w, r)
			}
		}))
		a := api{srv.Client(), srv.URL, "own"}
		b := api{srv.Client(), srv.URL, "other"}
		err := a.probe(t.Context(), b, "w", "own")
		srv.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
