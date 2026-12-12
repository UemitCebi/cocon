package tracing_test

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"cocon.xebi.io/internal/tracing"
)

func TestTraceparentRoundTrip(t *testing.T) {
	if got := tracing.Traceparent(context.Background()); got != "" {
		t.Errorf("no span: %q", got)
	}
	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("test").Start(context.Background(), "root")
	defer span.End()
	tp1 := tracing.Traceparent(ctx)
	if len(tp1) != 55 || tp1[:3] != "00-" {
		t.Fatalf("traceparent %q", tp1)
	}
	back := trace.SpanContextFromContext(tracing.WithTraceparent(context.Background(), tp1))
	if !back.IsRemote() || back.TraceID() != span.SpanContext().TraceID() || back.SpanID() != span.SpanContext().SpanID() {
		t.Errorf("extracted %+v", back)
	}
	if sc := trace.SpanContextFromContext(tracing.WithTraceparent(context.Background(), "garbage")); sc.IsValid() {
		t.Error("garbage must not yield a span context")
	}
}

func TestEnabled(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tt := range []struct {
		env  map[string]string
		want bool
	}{
		{nil, false},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}, true},
		{map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://collector:4318/v1/traces"}, true},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318", "OTEL_SDK_DISABLED": "true"}, false},
	} {
		if got := tracing.Enabled(env(tt.env)); got != tt.want {
			t.Errorf("Enabled(%v) = %v", tt.env, got)
		}
	}
}
