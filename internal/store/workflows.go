package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/workflow"
)

// CreateWorkflow creates an empty workflow in a project.
func (s *Store) CreateWorkflow(ctx context.Context, tenantID, projectID, workflowID uuid.UUID, name string) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		return q.CreateWorkflow(ctx, sqlcgen.CreateWorkflowParams{ID: workflowID, TenantID: tenantID, ProjectID: projectID, Name: name})
	})
}

// VersionKind distinguishes published versions from snapshots of drafts that were run.
type VersionKind string

const (
	VersionPublished     VersionKind = "published"
	VersionDraftSnapshot VersionKind = "draft_snapshot"
)

// SaveVersion stores a definition as an immutable, content-addressed version
// and returns its ID. Saving identical content again returns the same ID.
func (s *Store) SaveVersion(ctx context.Context, tenantID, workflowID uuid.UUID, def *workflow.Definition, kind VersionKind, parentID, message string) (string, error) {
	return s.SaveVersionAs(ctx, tenantID, workflowID, def, kind, parentID, message, uuid.Nil)
}

// SaveVersionAs is SaveVersion with an author (uuid.Nil: none).
func (s *Store) SaveVersionAs(ctx context.Context, tenantID, workflowID uuid.UUID, def *workflow.Definition, kind VersionKind, parentID, message string, author uuid.UUID) (string, error) {
	id, content, canonical, err := versionBytes(def)
	if err != nil {
		return "", err
	}
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		return q.InsertWorkflowVersion(ctx, sqlcgen.InsertWorkflowVersionParams{
			WorkflowID: workflowID, ID: id, TenantID: tenantID, Kind: string(kind), Definition: canonical, Content: pgtype.Text{String: string(content), Valid: true},
			ParentID: pgtype.Text{String: parentID, Valid: parentID != ""}, Message: pgtype.Text{String: message, Valid: message != ""},
			AuthorID: optUUID(author),
		})
	})
	if err != nil {
		return "", fmt.Errorf("store: save version: %w", err)
	}
	return id, nil
}

// versionBytes returns a definition's version id, its content (the hashed
// canonical bytes) and the canonical whole definition (ADR 0022).
func versionBytes(def *workflow.Definition) (id string, content, canonical []byte, err error) {
	if content, err = def.Content(); err != nil {
		return "", nil, nil, err
	}
	if canonical, err = def.Canonical(); err != nil {
		return "", nil, nil, err
	}
	return workflow.ContentID(content), content, canonical, nil
}

// LoadDefinition returns the definition of a version. The executable part
// comes from the stored content bytes (exactly what the id hashes); the
// workflow name and ui from the stored definition. Versions written before
// content was stored load from the definition. The id is never recomputed.
func (s *Store) LoadDefinition(ctx context.Context, tenantID, workflowID uuid.UUID, versionID string) (*workflow.Definition, error) {
	var def *workflow.Definition
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		v, err := q.GetWorkflowVersion(ctx, sqlcgen.GetWorkflowVersionParams{WorkflowID: workflowID, ID: versionID})
		if err != nil {
			return fmt.Errorf("store: load version %s: %w", versionID, err)
		}
		if !v.Content.Valid {
			def, err = workflow.Parse(v.Definition)
			return err
		}
		if def, err = workflow.Parse([]byte(v.Content.String)); err != nil {
			return err
		}
		var meta struct {
			Name string         `json:"name"`
			UI   map[string]any `json:"ui"`
		}
		dec := json.NewDecoder(bytes.NewReader(v.Definition))
		dec.UseNumber()
		if err := dec.Decode(&meta); err != nil {
			return fmt.Errorf("store: load version %s: %w", versionID, err)
		}
		def.Name, def.UI = meta.Name, meta.UI
		return nil
	})
	return def, err
}

// SetTenantCap sets the tenant's cap on concurrently running node runs (nil: installation default).
func (s *Store) SetTenantCap(ctx context.Context, tenantID uuid.UUID, maxRunning *int) error {
	var v pgtype.Int4
	if maxRunning != nil {
		v = pgtype.Int4{Int32: int32(*maxRunning), Valid: true} //nolint:gosec // small admin value
	}
	_, err := s.pool.Exec(ctx, `UPDATE tenants SET max_running_node_runs = $2 WHERE id = $1`, tenantID, v)
	return err
}

// NodeRun returns a node run (for workers and inspection).
func (s *Store) NodeRun(ctx context.Context, tenantID, nodeRunID uuid.UUID) (sqlcgen.NodeRun, error) {
	var nr sqlcgen.NodeRun
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		nr, err = q.GetNodeRun(ctx, nodeRunID)
		return err
	})
	return nr, err
}

// Execution returns an execution.
func (s *Store) Execution(ctx context.Context, tenantID, executionID uuid.UUID) (sqlcgen.Execution, error) {
	var e sqlcgen.Execution
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		e, err = q.GetExecution(ctx, executionID)
		return err
	})
	return e, notFound(err)
}
