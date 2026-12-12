package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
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

type httpRecord struct {
	method, route string
	status        int
}

type recordingObserver struct{ got []httpRecord }

func (r *recordingObserver) ObserveHTTP(method, route string, status int, _ time.Duration) {
	r.got = append(r.got, httpRecord{method, route, status})
}

func TestHTTPObserverGetsRoutePattern(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	obs := &recordingObserver{}
	h := NewHandler(log, Deps{DB: fakeDB{}, HTTP: obs})
	for _, path := range []string{"/v1/version", "/nope/123"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	}
	want := []httpRecord{{"GET", "GET /v1/version", 200}, {"GET", "", 404}}
	if len(obs.got) != 2 || obs.got[0] != want[0] || obs.got[1] != want[1] {
		t.Errorf("observed %+v, want %+v", obs.got, want)
	}
}

func TestRequestSpanIsNamedAfterRoute(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	ctx, span := tp.Tracer("test").Start(t.Context(), "http.request")
	h := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), Deps{DB: fakeDB{}})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/version", nil))
	span.End()
	if ended := rec.Ended(); len(ended) != 1 || ended[0].Name() != "GET /v1/version" {
		t.Errorf("span name %v", ended)
	}
}
