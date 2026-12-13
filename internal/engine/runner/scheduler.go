package runner

import (
	"context"
	"log/slog"
	"time"

	"cocon.xebi.io/internal/store"
)

// Scheduler fires due schedule triggers (ADR 0023). Several schedulers may
// run against one database: each due schedule is claimed with SKIP LOCKED
// in the transaction that starts its execution.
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

// Tick fires what is due now (one batch of schedules).
func (s *Scheduler) Tick(ctx context.Context) {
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
