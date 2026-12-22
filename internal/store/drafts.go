package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

// Errors of the draft and publish operations.
var (
	ErrNotFound         = errors.New("store: not found")
	ErrRevisionConflict = errors.New("store: the draft was changed by someone else (revision conflict)")
	ErrNotPublished     = errors.New("store: version is not a published version of this workflow")
)

func optUUID(u uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: u, Valid: u != uuid.Nil} }

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// CreateWorkflowDraft creates a workflow in a project whose draft is def
// (revision 1). The workflow's name follows the draft's name.
func (s *Store) CreateWorkflowDraft(ctx context.Context, tenantID, projectID uuid.UUID, def *workflow.Definition, author uuid.UUID) (sqlcgen.Workflow, error) {
	draft, err := def.Canonical()
	if err != nil {
		return sqlcgen.Workflow{}, err
	}
	var w sqlcgen.Workflow
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		w, err = q.CreateWorkflowWithDraft(ctx, sqlcgen.CreateWorkflowWithDraftParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID,
			ProjectID: projectID, Name: def.Name, Draft: draft, Author: optUUID(author)})
		return err
	})
	return w, err
}

// Workflow returns a workflow with its draft.
func (s *Store) Workflow(ctx context.Context, tenantID, id uuid.UUID) (sqlcgen.Workflow, error) {
	var w sqlcgen.Workflow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		w, err = q.GetWorkflow(ctx, id)
		return err
	})
	return w, notFound(err)
}

// Workflows lists a project's workflows without drafts.
func (s *Store) Workflows(ctx context.Context, tenantID, projectID uuid.UUID) ([]sqlcgen.ListWorkflowsRow, error) {
	var rows []sqlcgen.ListWorkflowsRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListWorkflows(ctx, projectID)
		return err
	})
	return rows, err
}

// SaveDraft replaces the draft if baseRevision is the current revision and
// returns the new revision.
func (s *Store) SaveDraft(ctx context.Context, tenantID, id uuid.UUID, def *workflow.Definition, baseRevision int, author uuid.UUID) (int, error) {
	draft, err := def.Canonical()
	if err != nil {
		return 0, err
	}
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		n, err := q.UpdateDraft(ctx, sqlcgen.UpdateDraftParams{ID: id, Draft: draft, Name: def.Name,
			Author: optUUID(author), BaseRevision: int32(baseRevision)}) //nolint:gosec // revisions are small
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := q.GetWorkflow(ctx, id); err != nil {
				return notFound(err)
			}
			return ErrRevisionConflict
		}
		return nil
	})
	return baseRevision + 1, err
}

// Publish stores the draft at revision as a published version and moves the
// published pointer to it. It fails with ErrRevisionConflict if the draft
// changed since the caller compiled it. Publishing the version that is
// already live changes nothing (changed=false).
//
// regs are the trigger registrations of def; they become live when the
// workflow is active (ADR 0023).
func (s *Store) Publish(ctx context.Context, tenantID, id uuid.UUID, revision int, def *workflow.Definition, message string, author uuid.UUID, regs trigger.Set) (versionID string, changed bool, err error) {
	versionID, content, canonical, err := versionBytes(def)
	if err != nil {
		return "", false, err
	}
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		w, err := q.GetWorkflowForUpdate(ctx, id)
		if err != nil {
			return notFound(err)
		}
		if int(w.DraftRevision) != revision {
			return ErrRevisionConflict
		}
		// The task is not part of the version ID, so it may change alone.
		if err := linkTask(ctx, q, id, def); err != nil {
			return err
		}
		if w.PublishedVersionID.Valid && w.PublishedVersionID.String == versionID {
			return nil
		}
		if err := q.InsertWorkflowVersion(ctx, sqlcgen.InsertWorkflowVersionParams{WorkflowID: id, ID: versionID, TenantID: tenantID,
			Kind: string(VersionPublished), Definition: canonical, Content: pgtype.Text{String: string(content), Valid: true}, ParentID: w.PublishedVersionID,
			Message: pgtype.Text{String: message, Valid: message != ""}, AuthorID: optUUID(author)}); err != nil {
			return err
		}
		changed = true
		if err := movePointer(ctx, q, tenantID, id, versionID, "publish", author); err != nil {
			return err
		}
		if w.Active {
			return syncTriggers(ctx, q, tenantID, id, regs)
		}
		return nil
	})
	return versionID, changed, err
}

// Rollback makes an earlier published version live again. regs are the
// trigger registrations of that version.
func (s *Store) Rollback(ctx context.Context, tenantID, id uuid.UUID, versionID string, actor uuid.UUID, regs trigger.Set) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		w, err := q.GetWorkflowForUpdate(ctx, id)
		if err != nil {
			return notFound(err)
		}
		v, err := q.GetWorkflowVersion(ctx, sqlcgen.GetWorkflowVersionParams{WorkflowID: id, ID: versionID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && v.Kind != string(VersionPublished)) {
			return ErrNotPublished
		}
		if err != nil {
			return err
		}
		if w.PublishedVersionID.String == versionID {
			return nil
		}
		if err := movePointer(ctx, q, tenantID, id, versionID, "rollback", actor); err != nil {
			return err
		}
		def, err := workflow.Parse(v.Definition)
		if err != nil {
			return err
		}
		if err := linkTask(ctx, q, id, def); err != nil {
			return err
		}
		if w.Active {
			return syncTriggers(ctx, q, tenantID, id, regs)
		}
		return nil
	})
}

// linkTask records the agent task that the published definition does (ADR
// 0045 step 3), or that it does none. A task belongs to one workflow of the
// project; the latest publish takes it.
func linkTask(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, def *workflow.Definition) error {
	var task pgtype.Text
	if def.CrystallizedFrom != nil {
		task = pgtype.Text{String: def.CrystallizedFrom.Task, Valid: true}
		if err := q.UnlinkTask(ctx, sqlcgen.UnlinkTaskParams{ID: id, Task: task.String}); err != nil {
			return err
		}
	}
	return q.LinkTask(ctx, sqlcgen.LinkTaskParams{ID: id, Task: task})
}

// TaskWorkflow returns the published workflow that does an agent task.
func (s *Store) TaskWorkflow(ctx context.Context, tenantID, projectID uuid.UUID, task string) (sqlcgen.Workflow, bool, error) {
	var w sqlcgen.Workflow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		w, err = q.TaskWorkflow(ctx, sqlcgen.TaskWorkflowParams{ProjectID: projectID, Task: task})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return w, false, nil
	}
	return w, err == nil, err
}

func movePointer(ctx context.Context, q *sqlcgen.Queries, tenantID, id uuid.UUID, versionID, action string, actor uuid.UUID) error {
	if err := q.SetPublishedVersion(ctx, sqlcgen.SetPublishedVersionParams{ID: id, PublishedVersionID: pgtype.Text{String: versionID, Valid: true}}); err != nil {
		return err
	}
	return q.InsertPublication(ctx, sqlcgen.InsertPublicationParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID, WorkflowID: id,
		VersionID: versionID, Action: action, ActorID: optUUID(actor)})
}

// Versions lists a workflow's versions, newest first (without definitions).
func (s *Store) Versions(ctx context.Context, tenantID, id uuid.UUID) ([]sqlcgen.ListVersionsRow, error) {
	var rows []sqlcgen.ListVersionsRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListVersions(ctx, id)
		return err
	})
	return rows, err
}

// Version returns one version with its definition.
func (s *Store) Version(ctx context.Context, tenantID, id uuid.UUID, versionID string) (sqlcgen.WorkflowVersion, error) {
	var v sqlcgen.WorkflowVersion
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		v, err = q.GetWorkflowVersion(ctx, sqlcgen.GetWorkflowVersionParams{WorkflowID: id, ID: versionID})
		return err
	})
	return v, notFound(err)
}

// Publications lists the moves of the published pointer, newest first.
func (s *Store) Publications(ctx context.Context, tenantID, id uuid.UUID) ([]sqlcgen.WorkflowPublication, error) {
	var rows []sqlcgen.WorkflowPublication
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListPublications(ctx, id)
		return err
	})
	return rows, err
}

// ExecutionFilter selects executions of a workflow, newest first.
type ExecutionFilter struct {
	WorkflowID uuid.UUID
	Status     string    // "" for all
	Before     uuid.UUID // cursor: only IDs below this one
	Limit      int
}

// Executions lists executions of a workflow.
func (s *Store) Executions(ctx context.Context, tenantID uuid.UUID, f ExecutionFilter) ([]sqlcgen.ListExecutionsRow, error) {
	var rows []sqlcgen.ListExecutionsRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListExecutions(ctx, sqlcgen.ListExecutionsParams{WorkflowID: f.WorkflowID,
			Status: pgtype.Text{String: f.Status, Valid: f.Status != ""}, Before: optUUID(f.Before), MaxRows: int32(f.Limit)}) //nolint:gosec // bounded by the API
		return err
	})
	return rows, err
}

// NodeRunByKey returns the run of a node in a scope of an execution.
func (s *Store) NodeRunByKey(ctx context.Context, tenantID, executionID uuid.UUID, nodeID, scope string) (sqlcgen.NodeRun, error) {
	var nr sqlcgen.NodeRun
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		nr, err = q.GetNodeRunByKey(ctx, sqlcgen.GetNodeRunByKeyParams{ExecutionID: executionID, NodeID: nodeID, Scope: scope})
		return err
	})
	return nr, notFound(err)
}

// DraftDefinition parses a stored draft.
func DraftDefinition(w sqlcgen.Workflow) (*workflow.Definition, error) {
	if len(w.Draft) == 0 {
		return nil, fmt.Errorf("store: workflow %s has no draft", w.ID)
	}
	return workflow.Parse(json.RawMessage(w.Draft))
}

// SchemaWindow is how many recent executions LatestSchemas reads.
const SchemaWindow = 50

// PortSchema is the newest inferred schema of a node's output port.
type PortSchema struct {
	NodeID      string          `json:"nodeId"`
	Port        string          `json:"port"`
	Schema      json.RawMessage `json:"schema"`
	ExecutionID uuid.UUID       `json:"executionId"`
	VersionID   string          `json:"versionId"`
	ObservedAt  time.Time       `json:"observedAt"`
}

// LatestSchemas returns the newest inferred schema per node and port among
// the workflow's last SchemaWindow executions; versionID "" means any version.
func (s *Store) LatestSchemas(ctx context.Context, tenantID, workflowID uuid.UUID, versionID string) ([]PortSchema, error) {
	var rows []sqlcgen.LatestOutputSchemasRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.LatestOutputSchemas(ctx, sqlcgen.LatestOutputSchemasParams{
			WorkflowID: workflowID, VersionID: optText(versionID), Window: SchemaWindow})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: latest schemas: %w", err)
	}
	out := make([]PortSchema, len(rows))
	for i, r := range rows {
		out[i] = PortSchema{NodeID: r.NodeID, Port: r.Port, Schema: r.Schema, ExecutionID: r.ExecutionID, VersionID: r.VersionID, ObservedAt: r.FinishedAt.Time}
	}
	return out, nil
}

// OutputSchemas returns the inferred schema per port of one node run.
func (s *Store) OutputSchemas(ctx context.Context, tenantID, executionID uuid.UUID, nodeID, scope string) (map[string]json.RawMessage, error) {
	var rows []sqlcgen.NodeRunOutputSchemasRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.NodeRunOutputSchemas(ctx, sqlcgen.NodeRunOutputSchemasParams{ExecutionID: executionID, NodeID: nodeID, Scope: scope})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: output schemas: %w", err)
	}
	out := make(map[string]json.RawMessage, len(rows))
	for _, r := range rows {
		out[r.Port] = r.Schema
	}
	return out, nil
}
