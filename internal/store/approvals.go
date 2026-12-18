package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// Approval actions and statuses (ADR 0031).
const (
	ApprovalPublish = "publish"
	ApprovalRun     = "run"
	ApprovalDeploy  = "deploy"
	ApprovalAct     = "act"

	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalFailed   = "failed"
	ApprovalRejected = "rejected"
	ApprovalExpired  = "expired"
)

// ErrApprovalClosed reports a decision on an approval that is no longer
// pending: decided already, or expired.
var ErrApprovalClosed = errors.New("store: the approval is no longer pending")

// ApprovalPolicy gates an agent action in a project.
type ApprovalPolicy struct {
	Action string `json:"action"`
	// Workflows limits the policy; empty: every workflow of the project.
	Workflows []uuid.UUID `json:"workflows"`
	// NodeTypes limits an act policy to agent actions with these node
	// types (ADR 0045); empty: every node type.
	NodeTypes        []string   `json:"nodeTypes"`
	ExpiresAfter     Duration   `json:"expiresAfter"`
	NotifyWorkflowID *uuid.UUID `json:"notifyWorkflowId"`
	UpdatedBy        uuid.UUID  `json:"updatedBy"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// Covers reports whether the policy applies to a workflow.
func (p ApprovalPolicy) Covers(workflowID uuid.UUID) bool {
	if len(p.Workflows) == 0 {
		return true
	}
	for _, id := range p.Workflows {
		if id == workflowID {
			return true
		}
	}
	return false
}

// CoversType reports whether an act policy applies to a node type.
func (p ApprovalPolicy) CoversType(nodeType string) bool {
	return len(p.NodeTypes) == 0 || slices.Contains(p.NodeTypes, nodeType)
}

// Duration is a time.Duration written as a Go duration string ("24h0m0s").
type Duration time.Duration

// MarshalJSON writes the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func policyOf(r sqlcgen.ApprovalPolicy) ApprovalPolicy {
	p := ApprovalPolicy{Action: r.Action, Workflows: r.Workflows, ExpiresAfter: Duration(time.Duration(r.ExpiresAfter) * time.Second),
		UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt}
	if p.Workflows == nil {
		p.Workflows = []uuid.UUID{}
	}
	p.NodeTypes = r.NodeTypes
	if p.NodeTypes == nil {
		p.NodeTypes = []string{}
	}
	if r.NotifyWorkflowID.Valid {
		id := uuid.UUID(r.NotifyWorkflowID.Bytes)
		p.NotifyWorkflowID = &id
	}
	return p
}

// ApprovalPolicies lists a project's policies.
func (s *Store) ApprovalPolicies(ctx context.Context, tenantID, projectID uuid.UUID) ([]ApprovalPolicy, error) {
	var rows []sqlcgen.ApprovalPolicy
	if err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListApprovalPolicies(ctx, projectID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("store: approval policies: %w", err)
	}
	out := make([]ApprovalPolicy, len(rows))
	for i, r := range rows {
		out[i] = policyOf(r)
	}
	return out, nil
}

// ApprovalPolicyFor returns the project's policy for an action, if any.
func (s *Store) ApprovalPolicyFor(ctx context.Context, tenantID, projectID uuid.UUID, action string) (ApprovalPolicy, bool, error) {
	var row sqlcgen.ApprovalPolicy
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		row, err = q.GetApprovalPolicy(ctx, sqlcgen.GetApprovalPolicyParams{ProjectID: projectID, Action: action})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalPolicy{}, false, nil
	}
	if err != nil {
		return ApprovalPolicy{}, false, fmt.Errorf("store: approval policy: %w", err)
	}
	return policyOf(row), true, nil
}

// SetApprovalPolicy creates or replaces the project's policy for p.Action.
func (s *Store) SetApprovalPolicy(ctx context.Context, tenantID, projectID uuid.UUID, p ApprovalPolicy, by uuid.UUID) (ApprovalPolicy, error) {
	var row sqlcgen.ApprovalPolicy
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpsertApprovalPolicy(ctx, sqlcgen.UpsertApprovalPolicyParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID,
			ProjectID: projectID, Action: p.Action, Workflows: nonNilIDs(p.Workflows),
			ExpiresAfter:     int32(time.Duration(p.ExpiresAfter) / time.Second), //nolint:gosec // bounded by the API
			NotifyWorkflowID: ptrUUID(p.NotifyWorkflowID), UpdatedBy: by, NodeTypes: nonNilStrings(p.NodeTypes)})
		return err
	})
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: set approval policy: %w", err)
	}
	return policyOf(row), nil
}

// DeleteApprovalPolicy removes the project's policy for an action.
func (s *Store) DeleteApprovalPolicy(ctx context.Context, tenantID, projectID uuid.UUID, action string) error {
	var n int64
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		n, err = q.DeleteApprovalPolicy(ctx, sqlcgen.DeleteApprovalPolicyParams{ProjectID: projectID, Action: action})
		return err
	})
	if err != nil {
		return fmt.Errorf("store: delete approval policy: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Approval is a request of an agent that waits for, or got, a decision.
type Approval struct {
	ID         uuid.UUID  `json:"id"`
	ProjectID  uuid.UUID  `json:"projectId"`
	Action     string     `json:"action"`
	WorkflowID *uuid.UUID `json:"workflowId,omitempty"`
	TokenID    uuid.UUID  `json:"tokenId"`
	// UserID is the agent token's issuer.
	UserID uuid.UUID `json:"userId"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	// Request is the stored request; nil once decided or expired.
	Request      json.RawMessage `json:"request,omitempty"`
	Summary      json.RawMessage `json:"summary"`
	Status       string          `json:"status"`
	CreatedAt    time.Time       `json:"createdAt"`
	ExpiresAt    time.Time       `json:"expiresAt"`
	DecidedAt    *time.Time      `json:"decidedAt,omitempty"`
	DecidedBy    *uuid.UUID      `json:"decidedBy,omitempty"`
	Comment      string          `json:"comment,omitempty"`
	ResultStatus *int            `json:"resultStatus,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	// Pin is what the request was checked against (ADR 0031).
	Pin string `json:"-"`
}

func approvalOf(r sqlcgen.Approval, now time.Time) Approval {
	a := Approval{ID: r.ID, ProjectID: r.ProjectID, Action: r.Action, TokenID: r.TokenID, UserID: r.UserID, Method: r.Method,
		Path: r.Path, Request: r.Request, Summary: r.Summary, Status: r.Status, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
		Comment: r.Comment.String, Result: r.Result, Pin: r.Pin}
	if r.WorkflowID.Valid {
		id := uuid.UUID(r.WorkflowID.Bytes)
		a.WorkflowID = &id
	}
	if r.DecidedAt.Valid {
		a.DecidedAt = &r.DecidedAt.Time
	}
	if r.DecidedBy.Valid {
		id := uuid.UUID(r.DecidedBy.Bytes)
		a.DecidedBy = &id
	}
	if r.ResultStatus.Valid {
		st := int(r.ResultStatus.Int32)
		a.ResultStatus = &st
	}
	// Expiry takes effect when it passes, before retention marks the row.
	if a.Status == ApprovalPending && !now.Before(a.ExpiresAt) {
		a.Status, a.Request = ApprovalExpired, nil
		a.DecidedAt = &a.ExpiresAt
	}
	if len(a.Summary) == 0 {
		a.Summary = json.RawMessage("{}")
	}
	return a
}

// NewApproval is an approval request as a gate records it.
type NewApproval struct {
	TenantID, ProjectID uuid.UUID
	Action              string
	WorkflowID          *uuid.UUID
	TokenID, UserID     uuid.UUID
	Method, Path        string
	Request             json.RawMessage
	Pin                 string
	Summary             json.RawMessage
	ExpiresAt           time.Time
}

// CreateApproval stores an approval request.
func (s *Store) CreateApproval(ctx context.Context, n NewApproval) (Approval, error) {
	var row sqlcgen.Approval
	summary := n.Summary
	if len(summary) == 0 {
		summary = json.RawMessage("{}")
	}
	err := s.InTenant(ctx, n.TenantID, func(q *sqlcgen.Queries) (err error) {
		row, err = q.InsertApproval(ctx, sqlcgen.InsertApprovalParams{ID: uuid.Must(uuid.NewV7()), TenantID: n.TenantID,
			ProjectID: n.ProjectID, Action: n.Action, WorkflowID: ptrUUID(n.WorkflowID), TokenID: n.TokenID, UserID: n.UserID,
			Method: n.Method, Path: n.Path, Request: n.Request, Pin: n.Pin, Summary: summary, ExpiresAt: n.ExpiresAt})
		return err
	})
	if err != nil {
		return Approval{}, fmt.Errorf("store: create approval: %w", err)
	}
	return approvalOf(row, time.Now()), nil
}

// Approval returns an approval.
func (s *Store) Approval(ctx context.Context, tenantID, id uuid.UUID) (Approval, error) {
	var row sqlcgen.Approval
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		row, err = q.GetApproval(ctx, id)
		return notFound(err)
	})
	if err != nil {
		return Approval{}, err
	}
	return approvalOf(row, time.Now()), nil
}

// ApprovalFilter selects approvals; zero fields do not filter.
type ApprovalFilter struct {
	TokenID *uuid.UUID
	Status  string
	Before  *uuid.UUID
	Limit   int
}

// Approvals lists a project's approvals, newest first.
func (s *Store) Approvals(ctx context.Context, tenantID, projectID uuid.UUID, f ApprovalFilter) ([]Approval, error) {
	var rows []sqlcgen.Approval
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListApprovals(ctx, sqlcgen.ListApprovalsParams{ProjectID: projectID, Limit: int32(f.Limit), //nolint:gosec // bounded by the API
			TokenID: ptrUUID(f.TokenID), Status: optText(f.Status), Before: ptrUUID(f.Before)})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list approvals: %w", err)
	}
	now := time.Now()
	out := make([]Approval, len(rows))
	for i, r := range rows {
		out[i] = approvalOf(r, now)
	}
	return out, nil
}

// DecideApproval approves or rejects a pending approval and deletes its
// stored request. It returns the approval as it was before, with the
// request, so that an approved request can be replayed.
func (s *Store) DecideApproval(ctx context.Context, tenantID, id uuid.UUID, approve bool, by uuid.UUID, comment string) (Approval, error) {
	status := ApprovalRejected
	if approve {
		status = ApprovalApproved
	}
	var before sqlcgen.Approval
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		before, err = q.GetPendingApprovalForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, gerr := q.GetApproval(ctx, id); gerr != nil {
				return notFound(gerr)
			}
			return ErrApprovalClosed
		}
		if err != nil {
			return err
		}
		_, err = q.DecideApproval(ctx, sqlcgen.DecideApprovalParams{ID: id, Status: status, DecidedBy: optUUID(by), Comment: optText(comment)})
		return err
	})
	if err != nil {
		return Approval{}, err
	}
	return approvalOf(before, time.Now()), nil
}

// SetApprovalResult records the outcome of an approved request's replay:
// approved when it succeeded, failed otherwise.
func (s *Store) SetApprovalResult(ctx context.Context, tenantID, id uuid.UUID, ok bool, status int, result json.RawMessage) error {
	st := ApprovalFailed
	if ok {
		st = ApprovalApproved
	}
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		err := q.SetApprovalResult(ctx, sqlcgen.SetApprovalResultParams{ID: id, Status: st,
			ResultStatus: pgtype.Int4{Int32: int32(status), Valid: true}, //nolint:gosec // HTTP status codes
			Result:       result})
		if err != nil {
			return fmt.Errorf("store: approval result: %w", err)
		}
		return nil
	})
}

// PruneApprovals marks expired approvals (deleting their stored request)
// and deletes decided ones older than their tenant's audit retention, up
// to limit each; it returns how many rows it touched.
func (s *Store) PruneApprovals(ctx context.Context, limit int) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT prune_approvals($1)", limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: prune approvals: %w", err)
	}
	return n, nil
}

// ActiveTokenOwner returns a token's owner by ID if the token is usable:
// not revoked or expired, and its user not disabled.
func (s *Store) ActiveTokenOwner(ctx context.Context, tenantID, tokenID uuid.UUID) (TokenOwner, error) {
	var r sqlcgen.ActiveTokenOwnerRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		r, err = q.ActiveTokenOwner(ctx, tokenID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenOwner{}, ErrTokenNotFound
	}
	if err != nil {
		return TokenOwner{}, fmt.Errorf("store: token owner: %w", err)
	}
	o := TokenOwner{TokenID: r.TokenID, TenantID: r.TenantID, UserID: r.UserID, Kind: r.Kind, TenantRole: r.TenantRole,
		Capabilities: r.Capabilities, Workflows: r.Workflows, ActTypes: r.ActTypes, ActCredentials: r.ActCredentials}
	if r.ProjectID.Valid {
		id := uuid.UUID(r.ProjectID.Bytes)
		o.ProjectID = &id
	}
	return o, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilIDs(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

// ProjectHasWorkflows reports whether every workflow belongs to the project.
func (s *Store) ProjectHasWorkflows(ctx context.Context, tenantID, projectID uuid.UUID, ids []uuid.UUID) (bool, error) {
	if len(ids) == 0 {
		return true, nil
	}
	var found []uuid.UUID
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		found, err = q.ProjectWorkflowIDs(ctx, sqlcgen.ProjectWorkflowIDsParams{ProjectID: projectID, Ids: ids})
		return err
	})
	if err != nil {
		return false, fmt.Errorf("store: project workflows: %w", err)
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range found {
		seen[id] = true
	}
	for _, id := range ids {
		if !seen[id] {
			return false, nil
		}
	}
	return true, nil
}
