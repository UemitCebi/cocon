package store_test

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/store/storetest"
)

// TestOutputQueriesUseIndexes plans every query that reads node_run_outputs
// as cocon_app (RLS active) with sequential scans disabled: the outputs must
// be looked up by node_run_id through the primary key. Guards against join
// conditions RLS cannot push into an index scan, such as coalesce() (which
// once made every commit scan all outputs; see the comment in executions.sql).
func TestOutputQueriesUseIndexes(t *testing.T) {
	_, url := storetest.SetupURL(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()

	src, err := os.ReadFile("queries/executions.sql")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, block := range strings.Split(string(src), "-- name: ")[1:] {
		name := strings.Fields(block)[0]
		body := block[strings.Index(block, "\n")+1:]
		if !strings.Contains(body, "node_run_outputs") || !isRead(stripComments(body)) {
			continue
		}
		checked++
		t.Run(name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", uuid.NewString()); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				t.Fatal(err)
			}
			// Raw protocol: pgx would treat the $n placeholders as arguments.
			res, err := tx.Conn().PgConn().Exec(ctx, "EXPLAIN (GENERIC_PLAN, COSTS OFF) "+placeholders(strings.TrimSuffix(strings.TrimSpace(body), ";"))).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			for _, r := range res {
				for _, row := range r.Rows {
					plan = append(plan, string(row[0]))
				}
			}
			// enable_seqscan=off still allows a full index scan, so require an
			// index condition on node_run_id, not just the absence of Seq Scan.
			text := strings.Join(plan, "\n")
			if !indexedOutputs.MatchString(text) {
				t.Fatalf("node_run_outputs is not looked up by node_run_id:\n%s", text)
			}
		})
	}
	if checked < 5 {
		t.Fatalf("checked %d queries, expected at least 5 (parser out of date?)", checked)
	}
}

var indexedOutputs = regexp.MustCompile(`Index Cond: \(+(o\.)?node_run_id = `)

func stripComments(sql string) string {
	var out []string
	for _, l := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "--") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func isRead(sql string) bool {
	sql = strings.TrimSpace(sql)
	return strings.HasPrefix(sql, "SELECT") || strings.HasPrefix(sql, "WITH")
}

var sqlcMacro = regexp.MustCompile(`sqlc\.n?arg\('(\w+)'\)`)

// placeholders replaces sqlc.arg('x') / sqlc.narg('x') with numbered
// parameters after the highest $n already used, as sqlc does.
func placeholders(sql string) string {
	next := 0
	for _, m := range regexp.MustCompile(`\$(\d+)`).FindAllStringSubmatch(sql, -1) {
		if n, _ := strconv.Atoi(m[1]); n > next {
			next = n
		}
	}
	nums := map[string]int{}
	return sqlcMacro.ReplaceAllStringFunc(sql, func(m string) string {
		name := sqlcMacro.FindStringSubmatch(m)[1]
		if nums[name] == 0 {
			next++
			nums[name] = next
		}
		return "$" + strconv.Itoa(nums[name])
	})
}
