package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/trigger"
)

// ScheduleReg is a stored schedule registration.
type ScheduleReg struct {
	NodeID          string     `json:"nodeId"`
	Spec            string     `json:"spec"`
	Timezone        string     `json:"timezone"`
	Overlap         string     `json:"overlap"`
	NextRunAt       time.Time  `json:"nextRunAt"`
	LastRunAt       *time.Time `json:"lastRunAt,omitempty"`
	LastExecutionID *uuid.UUID `json:"lastExecutionId,omitempty"`
}

// Schedules lists a workflow's schedule registrations (only while active).
func (s *Store) Schedules(ctx context.Context, tenantID, workflowID uuid.UUID) ([]ScheduleReg, error) {
	var out []ScheduleReg
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		rows, err := q.ListSchedules(ctx, workflowID)
		for _, r := range rows {
			reg := ScheduleReg{NodeID: r.NodeID, Spec: r.Spec, Timezone: r.Timezone, Overlap: r.Overlap, NextRunAt: r.NextRunAt}
			if r.LastRunAt.Valid {
				reg.LastRunAt = &r.LastRunAt.Time
			}
			if r.LastExecutionID.Valid {
				id := uuid.UUID(r.LastExecutionID.Bytes)
				reg.LastExecutionID = &id
			}
			out = append(out, reg)
		}
		return err
	})
	return out, err
}

// DueSchedule identifies a schedule whose next run time has passed.
type DueSchedule struct {
	TenantID   uuid.UUID
	WorkflowID uuid.UUID
	NodeID     string
}

// DueSchedules lists up to limit due schedules across tenants
// (due_schedules bypasses RLS and returns ids only).
func (s *Store) DueSchedules(ctx context.Context, limit int) ([]DueSchedule, error) {
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, workflow_id, node_id FROM due_schedules($1)", limit)
	if err != nil {
		return nil, fmt.Errorf("store: due schedules: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DueSchedule, error) {
		var d DueSchedule
		err := r.Scan(&d.TenantID, &d.WorkflowID, &d.NodeID)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: due schedules: %w", err)
	}
	return due, nil
}

// Firing is what the caller needs to build the execution of a firing.
type Firing struct {
	VersionID string    // the published version at this moment
	Due       time.Time // the run time that was due
	Timezone  string
}

// FireOutcome says what FireSchedule did.
type FireOutcome string

const (
	FireStarted FireOutcome = "started" // an execution was started
	FireSkipped FireOutcome = "skipped" // overlap skip: the previous execution still runs
	FireNone    FireOutcome = "none"    // not due any more, or claimed by another scheduler
)

// FireSchedule claims a due schedule (FOR UPDATE SKIP LOCKED), starts its
// execution with the params build returns, and moves next_run_at, all in
// one transaction: a firing is never lost or doubled (ADR 0023).
func (s *Store) FireSchedule(ctx context.Context, d DueSchedule, build func(Firing) (StartParams, error), plan PlanFunc) (FireOutcome, error) {
	outcome := FireNone
	var buildErr error
	err := s.InTenant(ctx, d.TenantID, func(q *sqlcgen.Queries) error {
		row, err := q.LockDueSchedule(ctx, sqlcgen.LockDueScheduleParams{WorkflowID: d.WorkflowID, NodeID: d.NodeID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: lock schedule: %w", err)
		}
		spec, err := trigger.ParseSpec(row.Spec, row.Timezone)
		if err != nil {
			return fmt.Errorf("store: schedule %s/%s: %w", d.WorkflowID, d.NodeID, err)
		}
		now := time.Now()
		next := spec.After(row.NextRunAt, now)
		w, err := q.GetWorkflow(ctx, d.WorkflowID)
		if err != nil {
			return fmt.Errorf("store: load workflow: %w", err)
		}
		if !w.Active || !w.PublishedVersionID.Valid { // registrations are removed on deactivation; be safe
			return q.DeleteSchedules(ctx, d.WorkflowID)
		}
		if row.Overlap == trigger.OverlapSkip && row.LastExecutionID.Valid {
			last, err := q.GetExecution(ctx, uuid.UUID(row.LastExecutionID.Bytes))
			if err == nil && (last.Status == "running" || last.Status == "waiting") {
				outcome = FireSkipped
				return q.AdvanceSchedule(ctx, sqlcgen.AdvanceScheduleParams{WorkflowID: d.WorkflowID, NodeID: d.NodeID, NextRunAt: next})
			}
		}
		p, err := build(Firing{VersionID: w.PublishedVersionID.String, Due: row.NextRunAt, Timezone: row.Timezone})
		if err != nil { // e.g. the version cannot be compiled: skip this run time instead of retrying it every tick
			buildErr = err
			return q.AdvanceSchedule(ctx, sqlcgen.AdvanceScheduleParams{WorkflowID: d.WorkflowID, NodeID: d.NodeID, NextRunAt: next})
		}
		if err := startExecution(ctx, q, p, plan); err != nil {
			return err
		}
		outcome = FireStarted
		return q.ScheduleFired(ctx, sqlcgen.ScheduleFiredParams{WorkflowID: d.WorkflowID, NodeID: d.NodeID, NextRunAt: next,
			LastExecutionID: pgtype.UUID{Bytes: p.ExecutionID, Valid: true}})
	})
	if err == nil {
		err = buildErr
	}
	if err != nil {
		return FireNone, err
	}
	return outcome, nil
}
