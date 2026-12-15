package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/pgnode"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// fakeGitHub serves GET /repos/{owner}/{repo}/issues like GitHub: issues
// updated at or after since, sorted by update time, per_page and page
// parameters, a Link header to the next page.
type fakeGitHub struct {
	mu       sync.Mutex
	issues   map[int]map[string]any // by number
	failPage int                    // answer this page with 500 (0: never)
	requests []url.Values
}

func (f *fakeGitHub) set(number int, title, updated string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	labels := []any{}
	if number%3 == 0 {
		labels = []any{map[string]any{"id": 1, "name": "bug", "color": "d73a4a"}, map[string]any{"id": 2, "name": "good first issue", "color": "7057ff"}}
	}
	f.issues[number] = map[string]any{"id": 1000 + number, "number": number, "title": title, "state": "open", "labels": labels,
		"html_url": fmt.Sprintf("https://github.com/acme/app/issues/%d", number), "updated_at": updated}
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	f.requests = append(f.requests, q)
	if r.URL.Path != "/repos/acme/app/issues" || q.Get("sort") != "updated" || q.Get("direction") != "asc" {
		http.Error(w, "unexpected request "+r.URL.String(), http.StatusBadRequest)
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(page, 1)
	if page == f.failPage {
		http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
		return
	}
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	// Like GitHub: no since means everything, and the Unix epoch matches
	// nothing (a real quirk that left a first full load empty).
	var since time.Time
	if s := q.Get("since"); s != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, s); err != nil {
			http.Error(w, "bad since", http.StatusUnprocessableEntity)
			return
		}
		if since.Unix() == 0 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return
		}
	}
	var match []map[string]any
	for _, is := range f.issues {
		u, _ := time.Parse(time.RFC3339, is["updated_at"].(string))
		if !u.Before(since) {
			match = append(match, is)
		}
	}
	slices.SortFunc(match, func(a, b map[string]any) int {
		return strings.Compare(a["updated_at"].(string), b["updated_at"].(string))
	})
	from, to := min((page-1)*perPage, len(match)), min(page*perPage, len(match))
	if to < len(match) {
		next := *r.URL
		nq := next.Query()
		nq.Set("page", strconv.Itoa(page+1))
		next.RawQuery = nq.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s>; rel="next"`, r.Host, next.RequestURI()))
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(match[from:to])
}

// pages returns the since and page parameters of the requests since the
// last call.
func (f *fakeGitHub) take() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.requests
	f.requests = nil
	return r
}

// TestReferenceSync is the slice 4 reference job (SPEC §4.5): an agent
// tests, deploys and asks to publish the incremental GitHub issues sync in
// examples/github-sync, a person approves; the scheduler and manual runs
// then sync a fake GitHub into a real Postgres table. A second run fetches
// nothing new, changes arrive incrementally, and failures part-way (an API
// error, a database error after some rows were written) leave the watermark
// where it was, so the next run repairs everything.
func TestReferenceSync(t *testing.T) {
	st, dbURL := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, dbURL, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()

	// The warehouse: a database of its own with the example's table.
	if _, err := super.Exec(ctx, "CREATE DATABASE warehouse"); err != nil {
		t.Fatal(err)
	}
	whURL, _ := url.Parse(storetest.WithUser(t, dbURL, "cocon"))
	whURL.Path = "/warehouse"
	wh, err := pgx.Connect(ctx, whURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wh.Close(ctx) }()
	schema, err := os.ReadFile("../../examples/github-sync/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wh.Exec(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}

	gh := &fakeGitHub{issues: map[int]map[string]any{}}
	ghSrv := httptest.NewServer(gh)
	defer ghSrv.Close()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) string { return t0.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339) }
	for n := 1; n <= 250; n++ {
		gh.set(n, fmt.Sprintf("issue %d", n), at(n))
	}

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).
		Register(testrun.Pinned{}, httpnode.New(netguard.NewClient(loopback, netguard.Options{})), pgnode.New(loopback)).
		RegisterCredentialTypes(httpnode.CredentialTypes()...).RegisterCredentialTypes(pgnode.CredentialType())
	var engine *runner.Engine
	c, svc := newServerWith(t, st, reg, func(d *api.Deps) { engine = d.Engine })
	sched := runner.NewScheduler(engine, time.Second, slog.New(slog.DiscardHandler))

	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Data"}), 201, "project"), "id")
	pw, _ := whURL.User.Password()
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "warehouse", "type": "postgres",
		"data": map[string]any{"host": whURL.Hostname(), "port": whURL.Port(), "database": "warehouse", "user": whURL.User.Username(),
			"password": pw, "sslmode": "disable"}}), 201, "credential")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/approval-policies/publish", owner, map[string]any{}), 200, "publish policy")
	agent := str(c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner,
		map[string]any{"name": "claude-code", "capabilities": []string{"invoke", "diagnose", "author"}}), 201, "agent token"), "token")

	// The agent's part: the example's fixture passes, the draft is deployed
	// and publishing waits for a person.
	raw, err := os.ReadFile("../../examples/github-sync/workflows/github/issues.json")
	if err != nil {
		t.Fatal(err)
	}
	def := strings.Replace(string(raw), "https://api.github.com", ghSrv.URL, 1)
	def = strings.Replace(def, "golang/go", "acme/app", 1)
	def = strings.Replace(def, `"initialDelay": "5s"`, `"initialDelay": "50ms"`, 1) // retries of the failing page, faster
	fixture, err := os.ReadFile("../../examples/github-sync/tests/github/issues/advances-watermark.json")
	if err != nil {
		t.Fatal(err)
	}
	wfs := bundle(t, "github/issues", def)
	var fx map[string]any
	if err := json.Unmarshal(fixture, &fx); err != nil {
		t.Fatal(err)
	}
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", agent, map[string]any{"workflows": wfs,
		"fixtures": []any{map[string]any{"key": "github/issues", "name": "advances-watermark", "fixture": fx}}}), 200, "agent tests")
	if rep.body["passed"] != true {
		t.Fatalf("example fixture: %v", rep.body)
	}
	wf := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", agent, map[string]any{"workflows": wfs}), 200, "agent deploys"))["github/issues"]["workflowId"].(string)
	held := c.want(c.do("POST", "/v1/workflows/"+wf+"/publish", agent, map[string]any{"message": "incremental issue sync"}), 202, "agent asks to publish")
	approval := held.body["approval"].(map[string]any)["id"].(string)
	c.want(c.do("POST", "/v1/approvals/"+approval+"/approve", owner, map[string]any{"comment": "ok"}), 200, "person approves")
	c.want(c.do("POST", "/v1/workflows/"+wf+"/activate", owner, nil), 200, "activate")

	rows := func() (n int, maxUpdated time.Time) {
		t.Helper()
		if err := wh.QueryRow(ctx, "SELECT count(*), coalesce(max(updated_at), 'epoch') FROM github_issues").Scan(&n, &maxUpdated); err != nil {
			t.Fatal(err)
		}
		return n, maxUpdated.UTC()
	}
	watermark := func() string {
		t.Helper()
		s := c.want(c.do("GET", "/v1/workflows/"+wf+"/state", owner, nil), 200, "state")
		m, _ := s.body["state"].(map[string]any)
		since, _ := m["since"].(string)
		return since
	}
	finish := func(execID string) resp {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			ex := c.want(c.do("GET", "/v1/executions/"+execID, owner, nil), 200, "execution")
			if s := str(ex, "status"); s != "running" && s != "waiting" {
				return ex
			}
			if time.Now().After(deadline) {
				t.Fatalf("execution %s did not finish", execID)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	run := func() resp {
		t.Helper()
		started := c.want(c.do("POST", "/v1/workflows/"+wf+"/executions", owner, map[string]any{"triggerNodeId": "every15m"}), 202, "run")
		return finish(str(started, "executionId"))
	}
	sinceOf := func(reqs []url.Values) []string {
		var out []string
		for _, q := range reqs {
			out = append(out, q.Get("since")+"#"+cmpOr(q.Get("page"), "1"))
		}
		return out
	}

	// Run 1, fired by the scheduler: everything, three pages.
	if _, err := super.Exec(ctx, "UPDATE schedules SET next_run_at = now() - interval '1 second' WHERE workflow_id = $1", wf); err != nil {
		t.Fatal(err)
	}
	sched.Tick(ctx)
	list := itemsOf(c.want(c.do("GET", "/v1/workflows/"+wf+"/executions", owner, nil), 200, "executions"))
	if len(list) != 1 || list[0]["mode"] != "schedule" {
		t.Fatalf("scheduler did not start the sync: %v", list)
	}
	if ex := finish(list[0]["id"].(string)); str(ex, "status") != "succeeded" {
		t.Fatalf("run 1: %v", ex.body)
	}
	if n, newest := rows(); n != 250 || !newest.Equal(t0.Add(250*time.Minute)) {
		t.Fatalf("run 1 stored %d rows up to %s", n, newest)
	}
	if got := sinceOf(gh.take()); !slices.Equal(got, []string{"#1", "#2", "#3"}) {
		t.Errorf("run 1 requests %v", got)
	}
	if w := watermark(); w != at(250) {
		t.Fatalf("watermark after run 1: %q", w)
	}

	// Run 2: nothing changed; only the boundary issue comes back (GitHub's
	// since is inclusive) and nothing moves.
	if ex := run(); str(ex, "status") != "succeeded" {
		t.Fatalf("run 2: %v", ex.body)
	}
	if got := sinceOf(gh.take()); !slices.Equal(got, []string{at(250) + "#1"}) {
		t.Errorf("run 2 requests %v", got)
	}
	if n, _ := rows(); n != 250 || watermark() != at(250) {
		t.Errorf("run 2 changed data: %d rows, watermark %s", n, watermark())
	}

	// Run 3: an edited and a new issue arrive incrementally.
	gh.set(7, "issue 7 (edited)", at(300))
	gh.set(251, "issue 251", at(301))
	if ex := run(); str(ex, "status") != "succeeded" {
		t.Fatalf("run 3: %v", ex.body)
	}
	var title string
	if err := wh.QueryRow(ctx, "SELECT title FROM github_issues WHERE number = 7").Scan(&title); err != nil || title != "issue 7 (edited)" {
		t.Errorf("issue 7: %q %v", title, err)
	}
	// Labels arrive as a jsonb array of names: an array value is written as JSON.
	var labels6, labels7 string
	if err := wh.QueryRow(ctx, "SELECT (SELECT labels::text FROM github_issues WHERE number = 6), (SELECT labels::text FROM github_issues WHERE number = 7)").
		Scan(&labels6, &labels7); err != nil || labels6 != `["bug", "good first issue"]` || labels7 != "[]" {
		t.Errorf("labels: %s, %s, %v", labels6, labels7, err)
	}
	if n, _ := rows(); n != 251 || watermark() != at(301) {
		t.Errorf("run 3: %d rows, watermark %s", n, watermark())
	}
	gh.take()

	// Run 4: 150 new issues, the API fails on page 2. Nothing is stored and
	// the watermark stays.
	for n := 252; n <= 401; n++ {
		gh.set(n, fmt.Sprintf("issue %d", n), at(400+n))
	}
	gh.failPage = 2
	if ex := run(); str(ex, "status") != "failed" {
		t.Fatalf("run 4 should fail: %v", ex.body)
	}
	if n, _ := rows(); n != 251 || watermark() != at(301) {
		t.Errorf("run 4: %d rows, watermark %s", n, watermark())
	}
	gh.failPage = 0

	// Run 5: the database rejects one issue after others were written.
	// The run fails with partial writes; the watermark stays.
	if _, err := wh.Exec(ctx, "ALTER TABLE github_issues ADD CONSTRAINT no_poison CHECK (title <> 'poison')"); err != nil {
		t.Fatal(err)
	}
	gh.set(330, "poison", at(400+330))
	if ex := run(); str(ex, "status") != "failed" {
		t.Fatalf("run 5 should fail: %v", ex.body)
	}
	n5, _ := rows()
	if n5 <= 251 || n5 >= 401 || watermark() != at(301) {
		t.Errorf("run 5: %d rows (want partial), watermark %s", n5, watermark())
	}

	// Run 6: fixed; everything since the old watermark is fetched again and
	// stored, the watermark reaches the newest issue.
	if _, err := wh.Exec(ctx, "ALTER TABLE github_issues DROP CONSTRAINT no_poison"); err != nil {
		t.Fatal(err)
	}
	gh.take()
	ex := run()
	if str(ex, "status") != "succeeded" {
		t.Fatalf("run 6: %v", ex.body)
	}
	if got := gh.take(); len(got) != 2 || got[0].Get("since") != at(301) {
		t.Errorf("run 6 requests %v", sinceOf(got))
	}
	if n, newest := rows(); n != 401 || !newest.Equal(t0.Add(801*time.Minute)) || watermark() != at(801) {
		t.Errorf("run 6: %d rows up to %s, watermark %s", n, newest, watermark())
	}
	if !strings.Contains(jsonStr(t, ex.body["stateAfter"]), at(801)) {
		t.Errorf("run 6 stateAfter %v", ex.body["stateAfter"])
	}
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
