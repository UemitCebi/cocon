package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	trig "cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

const scheduledWF = `{"schemaVersion":2,"name":"report","settings":{"timezone":"Europe/Berlin"},"nodes":[
 {"id":"tick","name":"Tick","type":"core.scheduleTrigger@1","params":{%s},"settings":{}},
 {"id":"next","name":"Next","type":"core.noop@1","settings":{}}],
 "connections":[{"from":"tick","fromPort":"main","to":"next","toPort":"main"}]}`

// TestSchedules fires schedules with two schedulers racing, after downtime,
// with both overlap policies, across republishing and deactivation. No
// workers run, so executions stay running (overlap).
func TestSchedules(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	e := newEnv(t, st, 0, runner.WorkerConfig{})

	parse := func(params string) (*workflow.Definition, trig.Set) {
		t.Helper()
		def, err := workflow.Parse([]byte(fmt.Sprintf(scheduledWF, params)))
		if err != nil {
			t.Fatal(err)
		}
		regs, issues := trig.Collect(def)
		if issues.HasErrors() {
			t.Fatal(issues)
		}
		return def, regs
	}
	def, regs := parse(`"cron":"*/5 * * * *"`)
	w, err := st.CreateWorkflowDraft(ctx, e.tenant, e.project, def, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(ctx, e.tenant, w.ID, 1, def, "", uuid.Nil, regs); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Schedules(ctx, e.tenant, w.ID); len(s) != 0 {
		t.Fatalf("inactive workflow has schedules: %v", s)
	}
	if err := st.SetActive(ctx, e.tenant, w.ID, true, regs); err != nil {
		t.Fatal(err)
	}
	schedule := func() store.ScheduleReg {
		t.Helper()
		s, err := st.Schedules(ctx, e.tenant, w.ID)
		if err != nil || len(s) != 1 {
			t.Fatalf("schedules = %v, %v", s, err)
		}
		return s[0]
	}
	sc := schedule()
	if sc.Spec != "cron:*/5 * * * *" || sc.Timezone != "Europe/Berlin" || sc.NextRunAt.Minute()%5 != 0 || !sc.NextRunAt.After(time.Now()) {
		t.Fatalf("registered %+v", sc)
	}
	makeDue := func(ago string) time.Time {
		t.Helper()
		var due time.Time
		if err := super.QueryRow(ctx, "UPDATE schedules SET next_run_at = date_trunc('minute', now()) - $1::interval WHERE workflow_id = $2 RETURNING next_run_at", ago, w.ID).Scan(&due); err != nil {
			t.Fatal(err)
		}
		return due
	}
	executions := func() []uuid.UUID {
		t.Helper()
		rows, err := st.Executions(ctx, e.tenant, store.ExecutionFilter{WorkflowID: w.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var ids []uuid.UUID
		for _, r := range rows {
			if r.Mode != "schedule" {
				t.Errorf("mode %s", r.Mode)
			}
			ids = append(ids, r.ID)
		}
		return ids
	}

	// Due two hours ago; two schedulers race, several ticks each: one
	// execution, for the old run time, and the next run is in the future.
	due := makeDue("2 hours")
	s1, s2 := runner.NewScheduler(e.engine, time.Second, e.log), runner.NewScheduler(e.engine, time.Second, e.log)
	var wg sync.WaitGroup
	for _, s := range []*runner.Scheduler{s1, s2, s1, s2} {
		wg.Add(1)
		go func() { defer wg.Done(); s.Tick(ctx) }()
	}
	wg.Wait()
	ids := executions()
	if len(ids) != 1 {
		t.Fatalf("executions = %d, want 1", len(ids))
	}
	items, err := st.LoadOutputItems(ctx, e.tenant, ids[0], store.InputRef{FromNode: "tick", FromPort: "main"})
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		JSON map[string]any `json:"json"`
	}
	_ = json.Unmarshal(items, &out)
	if len(out) != 1 || out[0].JSON["scheduledAt"] != due.UTC().Format(time.RFC3339) || out[0].JSON["timezone"] != "Europe/Berlin" {
		t.Errorf("trigger item = %s (due %s)", items, due)
	}
	sc = schedule()
	if !sc.NextRunAt.After(time.Now()) || time.Until(sc.NextRunAt) > 5*time.Minute || sc.LastExecutionID == nil || *sc.LastExecutionID != ids[0] {
		t.Errorf("after firing %+v", sc)
	}

	// Overlap skip: the first execution still runs (no workers).
	makeDue("1 minute")
	s1.Tick(ctx)
	if n := len(executions()); n != 1 {
		t.Errorf("overlap skip started an execution (%d)", n)
	}
	if sc = schedule(); !sc.NextRunAt.After(time.Now()) {
		t.Errorf("skipped run must advance: %+v", sc)
	}

	// Republishing the same cron with overlap allow keeps the next run time.
	before := sc.NextRunAt
	def2, regs2 := parse(`"cron":"*/5 * * * *","overlap":"allow"`)
	if _, err := st.SaveDraft(ctx, e.tenant, w.ID, def2, 1, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(ctx, e.tenant, w.ID, 2, def2, "", uuid.Nil, regs2); err != nil {
		t.Fatal(err)
	}
	if sc = schedule(); !sc.NextRunAt.Equal(before) || sc.Overlap != "allow" {
		t.Errorf("republish: %+v (before %s)", sc, before)
	}
	makeDue("1 minute")
	s2.Tick(ctx)
	if n := len(executions()); n != 2 {
		t.Errorf("overlap allow: executions = %d, want 2", n)
	}

	// A new spec takes a new next run time.
	def3, regs3 := parse(`"interval":"1h"`)
	if _, err := st.SaveDraft(ctx, e.tenant, w.ID, def3, 2, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(ctx, e.tenant, w.ID, 3, def3, "", uuid.Nil, regs3); err != nil {
		t.Fatal(err)
	}
	if sc = schedule(); sc.Spec != "every:1h" || time.Until(sc.NextRunAt) < 59*time.Minute {
		t.Errorf("new spec: %+v", sc)
	}

	// Other tenants see nothing; deactivation removes the schedule.
	other := storetest.Tenant(t, st, "other-"+strings.ToLower(uuid.NewString()[:8]))
	if s, _ := st.Schedules(ctx, other, w.ID); len(s) != 0 {
		t.Errorf("other tenant sees %v", s)
	}
	if err := st.SetActive(ctx, e.tenant, w.ID, false, trig.Set{}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Schedules(ctx, e.tenant, w.ID); len(s) != 0 {
		t.Errorf("deactivated workflow has schedules: %v", s)
	}
	if due, err := st.DueSchedules(ctx, 10); err != nil || len(due) != 0 {
		t.Errorf("due after deactivation: %v %v", due, err)
	}
}
