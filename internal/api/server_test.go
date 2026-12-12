package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func TestEndpoints(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tests := []struct {
		name, path string
		db         fakeDB
		want       int
	}{
		{"healthz", "/healthz", fakeDB{}, http.StatusOK},
		{"readyz ok", "/readyz", fakeDB{}, http.StatusOK},
		{"readyz db down", "/readyz", fakeDB{err: errors.New("down")}, http.StatusServiceUnavailable},
		{"version", "/v1/version", fakeDB{}, http.StatusOK},
		{"unknown", "/nope", fakeDB{}, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewHandler(log, Deps{DB: tt.db}).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.path, nil))
			if rec.Code != tt.want {
				t.Errorf("GET %s = %d, want %d", tt.path, rec.Code, tt.want)
			}
		})
	}
}
