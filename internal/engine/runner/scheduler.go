package runner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/store"
)

// Scheduler fires due schedule triggers, wakes durable waits whose time
// has come (ADR 0023) and starts error workflows of failed executions (ADR
// 0024). Several schedulers may run against one database: each
// due schedule is claimed with SKIP LOCKED in the transaction that starts
// its execution, and waking is idempotent.
type Scheduler struct {
	engine   *Engine
	interval time.Duration
	batch    int
	log      *slog.Logger
}

// NewScheduler creates a scheduler that looks for due work every interval
// (default 1s).
func NewScheduler(e *Engine, interval time.Duration, log *slog.Logger) *Scheduler {
	if interval <= 0 {
		interval = time.Second
	}
	return &Scheduler{engine: e, interval: interval, batch: 100, log: log.With("component", "scheduler")}
}

// Run fires due schedules until ctx ends.
func (s *Scheduler) Run(ctx context.Context) error {
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		s.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Tick fires what is due now (one batch of schedules and of waits).
func (s *Scheduler) Tick(ctx context.Context) {
	s.fireSchedules(ctx)
	s.wakeWaits(ctx)
	s.fireErrorTriggers(ctx)
	s.fireRegressionNotices(ctx)
}

func (s *Scheduler) fireRegressionNotices(ctx context.Context) {
	due, err := s.engine.store.DueRegressionNotices(ctx, s.batch)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("listing regression notices failed", "err", err)
		}
		return
	}
	for _, d := range due {
		log := s.log.With("tenant_id", d.TenantID, "execution_id", d.ExecutionID)
		id, err := s.engine.FireRegressionNotice(ctx, d)
		switch {
		case errors.Is(err, store.ErrNotifyWorkflow):
			log.Warn("notification workflow not started", "err", err)
		case err != nil && ctx.Err() == nil:
			log.Error("starting the notification workflow failed", "err", err)
		case id != uuid.Nil:
			log.Info("notification workflow started", "notify_execution_id", id)
		}
	}
}

func (s *Scheduler) fireErrorTriggers(ctx context.Context) {
	due, err := s.engine.store.DueErrorTriggers(ctx, s.batch)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("listing error triggers failed", "err", err)
		}
		return
	}
	for _, d := range due {
		log := s.log.With("tenant_id", d.TenantID, "execution_id", d.ExecutionID)
		id, err := s.engine.FireErrorTrigger(ctx, d)
		switch {
		case errors.Is(err, store.ErrErrorWorkflow):
			log.Warn("error workflow not started", "err", err)
		case err != nil && ctx.Err() == nil:
			log.Error("starting error workflow failed", "err", err)
		case id != uuid.Nil:
			log.Info("error workflow started", "error_execution_id", id)
		}
	}
}

func (s *Scheduler) wakeWaits(ctx context.Context) {
	due, err := s.engine.store.DueWaits(ctx, s.batch)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("listing due waits failed", "err", err)
		}
		return
	}
	for _, d := range due {
		if n, err := s.engine.store.WakeDue(ctx, d); err != nil && ctx.Err() == nil {
			s.log.Error("waking waits failed", "tenant_id", d.TenantID, "execution_id", d.ExecutionID, "err", err)
		} else if n > 0 {
			s.log.Debug("woke waiting node runs", "tenant_id", d.TenantID, "execution_id", d.ExecutionID, "count", n)
		}
	}
}

func (s *Scheduler) fireSchedules(ctx context.Context) {
	due, err := s.engine.store.DueSchedules(ctx, s.batch)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("listing due schedules failed", "err", err)
		}
		return
	}
	for _, d := range due {
		log := s.log.With("tenant_id", d.TenantID, "workflow_id", d.WorkflowID, "node_id", d.NodeID)
		outcome, err := s.engine.FireSchedule(ctx, d)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Error("firing schedule failed", "err", err)
		case outcome == store.FireSkipped:
			log.Info("schedule skipped: the previous execution is still running")
		case outcome == store.FireStarted:
			log.Debug("schedule fired")
		}
	}
}
