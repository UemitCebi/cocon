package runner_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// TestRetention: saveData prunes payloads after the grace period, tenant
// retention prunes and deletes old executions in batches, other tenants'
// policies apply to theirs, and an execution waits for its retries (ADR 0024).
func TestRetention(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 20 * time.Millisecond})
	other := newEnv(t, st, 0, runner.WorkerConfig{})

	age := func(id uuid.UUID, d time.Duration) {
		t.Helper()
		if _, err := super.Exec(ctx, "UPDATE executions SET finished_at = now() - $2::interval WHERE id = $1", id, d.String()); err != nil {
			t.Fatal(err)
		}
	}
	pruned := func(env *env, id uuid.UUID) bool {
		t.Helper()
		ex, err := st.Execution(ctx, env.tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		return ex.DataPrunedAt.Valid
	}
	flow := func(env *env, saveData string, fail bool) (uuid.UUID, string) {
		last := node("s", "core.set@1", `{"fields":{"x":"y"}}`, "")
		if fail {
			last = node("s", "test.fail@1", "", "")
		}
		def := wf(trigger+","+last, conn("t", "main", "s", "main"))
		if saveData != "" {
			def = `{"schemaVersion":2,"name":"wf","settings":{"saveData":"` + saveData + `"}` + def[len(`{"schemaVersion":2,"name":"wf","settings":{}`):]
		}
		return env.deploy(def)
	}
	run := func(env *env, w uuid.UUID, v string) uuid.UUID {
		id := env.start(w, v, `{"secret":"payload"}`)
		env.wait(id)
		return id
	}

	errW, errV := flow(e, "errorsOnly", false)
	errFailW, errFailV := flow(e, "errorsOnly", true)
	noneW, noneV := flow(e, "none", true)
	allW, allV := flow(e, "", false)
	okErrs, failedErrs, failedNone, all := run(e, errW, errV), run(e, errFailW, errFailV), run(e, noneW, noneV), run(e, allW, allV)

	if n, err := st.PruneData(ctx, time.Hour, 100); err != nil || n != 0 {
		t.Fatalf("within the grace period: %d %v", n, err)
	}
	for _, id := range []uuid.UUID{okErrs, failedErrs, failedNone, all} {
		age(id, 2*time.Hour)
	}
	if n, err := st.PruneData(ctx, time.Hour, 1); err != nil || n != 1 {
		t.Fatalf("batch of one: %d %v", n, err)
	}
	if n, err := st.PruneData(ctx, time.Hour, 100); err != nil || n != 1 {
		t.Fatalf("rest: %d %v", n, err)
	}
	if !pruned(e, okErrs) || !pruned(e, failedNone) || pruned(e, failedErrs) || pruned(e, all) {
		t.Errorf("pruned: errorsOnly ok %v, none failed %v, errorsOnly failed %v, all %v",
			pruned(e, okErrs), pruned(e, failedNone), pruned(e, failedErrs), pruned(e, all))
	}
	if raw, err := st.LoadOutputItems(ctx, e.tenant, okErrs, store.InputRef{FromNode: "t", FromPort: "main"}); err != nil || raw != nil {
		t.Errorf("trigger payload after pruning: %s %v", raw, err)
	}
	if nr := e.nodeRun(failedNone, "s"); nr.Status != "failed" || nr.Error == nil {
		t.Errorf("status and error must stay: %s %s", nr.Status, nr.Error)
	}
	if out := e.output(failedErrs, "t", "main"); len(out) != 1 {
		t.Errorf("errorsOnly keeps failed executions: %v", out)
	}

	// Tenant data retention prunes what saveData keeps, once it is old enough.
	days := func(n int) *int { return &n }
	if _, err := st.SetRetention(ctx, e.tenant, store.Retention{DataDays: days(1), ExecutionDays: days(2)}); err != nil {
		t.Fatal(err)
	}
	theirW, theirV := flow(other, "", false)
	theirs := run(other, theirW, theirV)
	age(all, 36*time.Hour)
	age(theirs, 36*time.Hour) // their default keeps data 30 days
	if n, err := st.PruneData(ctx, time.Hour, 100); err != nil || n != 1 || !pruned(e, all) || pruned(other, theirs) {
		t.Errorf("data retention: %d %v; ours %v theirs %v", n, err, pruned(e, all), pruned(other, theirs))
	}

	// Execution retention: an old execution waits for its younger retry.
	retry, err := e.engine.Retry(ctx, e.tenant, failedErrs, "s")
	if err != nil {
		t.Fatal(err)
	}
	e.wait(retry)
	for _, id := range []uuid.UUID{okErrs, failedErrs, failedNone, all, theirs} {
		age(id, 72*time.Hour)
	}
	if n, err := st.DeleteExpired(ctx, 100); err != nil || n != 3 {
		t.Fatalf("delete: %d %v", n, err)
	}
	if _, err := st.Execution(ctx, e.tenant, failedErrs); err != nil {
		t.Errorf("an execution with a younger retry was deleted: %v", err)
	}
	if _, err := st.Execution(ctx, other.tenant, theirs); err != nil {
		t.Errorf("the other tenant's execution was deleted: %v", err)
	}
	age(retry, 72*time.Hour)
	if n, err := st.DeleteExpired(ctx, 100); err != nil || n != 1 {
		t.Fatalf("retry: %d %v", n, err)
	}
	if n, err := st.DeleteExpired(ctx, 100); err != nil || n != 1 {
		t.Fatalf("original after its retry: %d %v", n, err)
	}
	if _, err := st.Execution(ctx, e.tenant, failedErrs); err == nil {
		t.Error("the original is still there")
	}
}
