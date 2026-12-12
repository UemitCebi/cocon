package runner

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"cocon.xebi.io/internal/store"
)

// tracer uses the global provider (no-op unless tracing.Setup installed one).
var tracer = otel.Tracer("cocon.xebi.io/internal/engine/runner")

// Span attributes (ADR 0020). IDs only: never item data or parameters.
var (
	attrTenantID    = attribute.Key("cocon.tenant.id")
	attrWorkflowID  = attribute.Key("cocon.workflow.id")
	attrVersionID   = attribute.Key("cocon.version.id")
	attrExecutionID = attribute.Key("cocon.execution.id")
	attrMode        = attribute.Key("cocon.execution.mode")
	attrRetryOf     = attribute.Key("cocon.execution.retry_of")
	attrNodeID      = attribute.Key("cocon.node.id")
	attrNodeType    = attribute.Key("cocon.node.type")
	attrNodeRunID   = attribute.Key("cocon.node_run.id")
	attrScope       = attribute.Key("cocon.node_run.scope")
	attrAttempt     = attribute.Key("cocon.node_run.attempt")
	attrOutcome     = attribute.Key("cocon.node_run.outcome")
	attrItemsIn     = attribute.Key("cocon.items.in")
	attrItemsOut    = attribute.Key("cocon.items.out")
)

// startExecutionSpan starts the span that creates an execution. Its context
// is stored as the execution's traceparent and parents all node spans.
func startExecutionSpan(ctx context.Context, tenantID, workflowID, executionID uuid.UUID, versionID, mode string) (context.Context, trace.Span) {
	return tracer.Start(ctx, "execution.start", trace.WithAttributes(
		attrTenantID.String(tenantID.String()), attrWorkflowID.String(workflowID.String()),
		attrExecutionID.String(executionID.String()), attrVersionID.String(versionID), attrMode.String(mode)))
}

func endSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// endNodeSpan records the attempt's outcome and measurements on its span.
// Failed attempts (including retried ones and the engine's own errors) get
// the error status; their error text stays in the node run, not the span.
func endNodeSpan(span trace.Span, st *runStats, err error) {
	outcome := st.outcome
	switch {
	case errors.Is(err, store.ErrLeaseLost):
		outcome = OutcomeLeaseLost
	case err != nil:
		outcome = OutcomeError
	}
	span.SetName("node " + st.nodeType) // low-cardinality name; the node ID is an attribute
	span.SetAttributes(attrNodeType.String(st.nodeType), attrOutcome.String(outcome))
	if st.metrics != nil {
		span.SetAttributes(attrItemsIn.Int(st.metrics.ItemsIn), attrItemsOut.Int(st.metrics.ItemsOut))
	}
	switch outcome {
	case OutcomeSucceeded, OutcomeCancelled:
	default:
		span.SetStatus(codes.Error, outcome)
	}
	span.End()
}
