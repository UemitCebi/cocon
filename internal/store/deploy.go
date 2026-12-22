package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/trigger"
)

// Errors of deploys and keys.
var (
	// ErrDeployConflict reports that the project changed between planning
	// and applying a deploy; plan again.
	ErrDeployConflict = errors.New("store: the project changed since the deploy was planned; plan again")
	// ErrKeyTaken reports a workflow key used by another workflow of the project.
	ErrKeyTaken = errors.New("store: another workflow of the project has this key")
)

// DeployState returns what a deploy is planned against: the project's
// workflows (with parsed drafts) and its credentials by name.
func (s *Store) DeployState(ctx context.Context, tenantID, projectID uuid.UUID) ([]deploy.Current, map[string]string, error) {
	var cur []deploy.Current
	creds := map[string]string{}
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		rows, err := q.ProjectWorkflowsForDeploy(ctx, projectID)
		if err != nil {
			return err
		}
		for _, w := range rows {
			c := deploy.Current{ID: w.ID, Key: w.Key.String, Name: w.Name, DraftRevision: int(w.DraftRevision),
				Published: w.PublishedVersionID.String, Active: w.Active}
			if len(w.Draft) > 0 {
				if c.Draft, err = DraftDefinition(w); err != nil {
					return err
				}
			}
			cur = append(cur, c)
		}
		cs, err := q.ListCredentials(ctx, projectID)
		for _, c := range cs {
			creds[c.Name] = c.ID.String()
		}
		return err
	})
	return cur, creds, err
}

// DeployStep applies one entry of a deploy plan.
type DeployStep struct {
	deploy.Entry
	// Regs are the trigger registrations of the version that is live after
	// the step (needed when the workflow is or becomes active).
	Regs trigger.Set
	// Active is the requested activation (nil: unchanged).
	Active *bool
}

// ApplyDeploy applies a plan in one transaction: it creates workflows,
// replaces drafts, publishes and switches activation. Every workflow must
// still be as planned (draft revision, published version), otherwise
// nothing is applied and ErrDeployConflict is returned.
func (s *Store) ApplyDeploy(ctx context.Context, tenantID, projectID uuid.UUID, steps []DeployStep, message string, author uuid.UUID) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		locked, err := q.LockProjectWorkflows(ctx, projectID)
		if err != nil {
			return err
		}
		rows := make(map[uuid.UUID]sqlcgen.Workflow, len(locked))
		for _, w := range locked {
			rows[w.ID] = w
		}
		for _, st := range steps {
			if err := applyStep(ctx, q, tenantID, projectID, rows, st, message, author); err != nil {
				return fmt.Errorf("%s: %w", st.Key, err)
			}
		}
		return nil
	})
}

func applyStep(ctx context.Context, q *sqlcgen.Queries, tenantID, projectID uuid.UUID, rows map[uuid.UUID]sqlcgen.Workflow,
	st DeployStep, message string, author uuid.UUID) error {
	id := st.WorkflowID
	var w sqlcgen.Workflow
	if st.Draft == deploy.Create {
		draft, err := st.Def.Canonical()
		if err != nil {
			return err
		}
		err = q.CreateKeyedWorkflow(ctx, sqlcgen.CreateKeyedWorkflowParams{ID: id, TenantID: tenantID, ProjectID: projectID, Name: st.Def.Name,
			Key: pgtype.Text{String: st.Key, Valid: true}, Draft: draft, Author: optUUID(author)})
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return ErrDeployConflict
		}
		if err != nil {
			return err
		}
	} else {
		var ok bool
		w, ok = rows[id]
		if !ok || w.Key.String != st.Key || int(w.DraftRevision) != st.BaseRevision || w.PublishedVersionID.String != st.WasPublished {
			return ErrDeployConflict
		}
		if st.Draft == deploy.Update {
			draft, err := st.Def.Canonical()
			if err != nil {
				return err
			}
			if _, err := q.UpdateDraft(ctx, sqlcgen.UpdateDraftParams{ID: id, Draft: draft, Name: st.Def.Name,
				Author: optUUID(author), BaseRevision: int32(st.BaseRevision)}); err != nil { //nolint:gosec // revisions are small
				return err
			}
		}
	}
	if st.Publish != "" { // publishing, also when the live version stays
		if err := linkTask(ctx, q, id, st.Def); err != nil {
			return err
		}
	}
	published := false
	if st.Publish == deploy.Publish {
		versionID, content, canonical, err := versionBytes(st.Def)
		if err != nil {
			return err
		}
		if err := q.InsertWorkflowVersion(ctx, sqlcgen.InsertWorkflowVersionParams{WorkflowID: id, ID: versionID, TenantID: tenantID,
			Kind: string(VersionPublished), Definition: canonical, Content: pgtype.Text{String: string(content), Valid: true},
			ParentID: pgtype.Text{String: st.WasPublished, Valid: st.WasPublished != ""},
			Message:  pgtype.Text{String: message, Valid: message != ""}, AuthorID: optUUID(author)}); err != nil {
			return err
		}
		if err := movePointer(ctx, q, tenantID, id, versionID, "publish", author); err != nil {
			return err
		}
		published = true
	}
	active := w.Active
	if st.Active != nil && *st.Active != active {
		if err := q.SetWorkflowActive(ctx, sqlcgen.SetWorkflowActiveParams{ID: id, Active: *st.Active}); err != nil {
			return err
		}
		active = *st.Active
		if !active {
			if err := q.DeleteSchedules(ctx, id); err != nil {
				return err
			}
			return q.DeactivateWebhooks(ctx, id)
		}
		return syncTriggers(ctx, q, tenantID, id, st.Regs)
	}
	if active && published {
		return syncTriggers(ctx, q, tenantID, id, st.Regs)
	}
	return nil
}

// SetWorkflowKey sets or clears (key "") a workflow's key.
func (s *Store) SetWorkflowKey(ctx context.Context, tenantID, id uuid.UUID, key string) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		n, err := q.SetWorkflowKey(ctx, sqlcgen.SetWorkflowKeyParams{ID: id, Key: pgtype.Text{String: key, Valid: key != ""}})
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return ErrKeyTaken
		}
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}
