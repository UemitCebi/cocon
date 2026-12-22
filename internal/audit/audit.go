// Package audit holds the audit event types and the request context that
// connects their parts (ADR 0030): the API records requests, auth sets the
// project once it is authorized, and the MCP server groups the API calls of
// a tool call under one event.
package audit

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// Ways an action reached cocon.
const (
	ViaAPI = "api"
	ViaMCP = "mcp"
	// ViaApproval marks the replay of an approved agent request (ADR 0031).
	ViaApproval = "approval"
	// ViaEngine marks events cocon records on its own, without a request
	// (ActionRegressed). They have no user and no token.
	ViaEngine = "engine"
)

// TokenKindSystem is the token kind of ViaEngine events.
const TokenKindSystem = "system"

// ActionRegressed is the event of a workflow being flagged as regressed
// (ADR 0045 step 4).
const ActionRegressed = "workflow.regressed"

// Begin is an audit event as it is written before the action runs.
type Begin struct {
	ID           uuid.UUID
	ParentID     *uuid.UUID
	TenantID     uuid.UUID
	UserID       uuid.UUID
	TokenID      uuid.UUID
	TokenKind    string
	Capabilities []string
	ProjectID    *uuid.UUID
	Via          string
	// Action is the route pattern ("POST /v1/projects/{id}/deploy") or the
	// MCP tool ("mcp run_jobs_a").
	Action  string
	Targets map[string]string
}

// End is the outcome of an event.
type End struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	ProjectID *uuid.UUID
	Targets   map[string]string
	// BodySHA256 and BodyBytes identify the request content without
	// storing it.
	BodySHA256 []byte
	BodyBytes  int64
	Status     int
	ErrorCode  string
	Error      string
}

// Recorder stores events; Begin must succeed before the action runs.
type Recorder interface {
	BeginEvent(ctx context.Context, b Begin) error
	EndEvent(ctx context.Context, e End) error
}

// Event is the event of the running request, shared through the context.
type Event struct {
	ID uuid.UUID

	mu      sync.Mutex
	project *uuid.UUID
}

// Project returns the project set by SetProject, if any.
func (e *Event) Project() *uuid.UUID {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.project
}

type eventKey struct{}

type parentKey struct{}

type coveredKey struct{}

// WithEvent attaches the running request's event.
func WithEvent(ctx context.Context, e *Event) context.Context {
	return context.WithValue(ctx, eventKey{}, e)
}

// SetProject records the project an authorization resolved for the running
// request's event; the first project wins.
func SetProject(ctx context.Context, id uuid.UUID) {
	e, _ := ctx.Value(eventKey{}).(*Event)
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.project == nil {
		e.project = &id
	}
}

type parent struct {
	id  uuid.UUID
	via string
}

// WithParent marks API calls made on behalf of an MCP tool call; their
// reads are covered by the tool call's event.
func WithParent(ctx context.Context, id uuid.UUID) context.Context {
	return WithParentVia(ctx, id, ViaMCP)
}

// WithParentVia marks API calls made on behalf of another event, such as
// an approval's replay (via ViaApproval).
func WithParentVia(ctx context.Context, id uuid.UUID, via string) context.Context {
	return WithCoveredReads(context.WithValue(ctx, parentKey{}, parent{id, via}))
}

// EventFrom returns the running request's event, if it is audited.
func EventFrom(ctx context.Context) *Event {
	e, _ := ctx.Value(eventKey{}).(*Event)
	return e
}

// WithCoveredReads marks API calls whose reads are not recorded on their
// own: those of an MCP tool call, and those the MCP server makes for itself
// to list a token's tools.
func WithCoveredReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, coveredKey{}, true)
}

// CoveredReads reports whether reads in ctx are not recorded on their own.
func CoveredReads(ctx context.Context) bool {
	covered, _ := ctx.Value(coveredKey{}).(bool)
	return covered
}

// Parent returns the event an API call belongs to and how it was made.
func Parent(ctx context.Context) (id uuid.UUID, via string, ok bool) {
	p, ok := ctx.Value(parentKey{}).(parent)
	return p.id, p.via, ok
}
