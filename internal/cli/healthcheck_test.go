package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	run := func(url string) error {
		cmd := NewRootCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"healthcheck", url})
		return cmd.ExecuteContext(context.Background())
	}
	if err := run(srv.URL + "/ok"); err != nil {
		t.Errorf("2xx: %v", err)
	}
	if err := run(srv.URL + "/down"); err == nil {
		t.Error("503 must fail")
	}
	if err := run("http://127.0.0.1:1/nothing"); err == nil {
		t.Error("connection refused must fail")
	}
}
