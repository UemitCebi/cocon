package queue

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	adminURL string // superuser, database "cocon"
	dbSeq    atomic.Int32
)

func TestMain(m *testing.M) {
	code := func() int {
		flag.Parse()
		if testing.Short() {
			return m.Run()
		}
		ctx := context.Background()
		ctr, err := postgres.Run(ctx, "postgres:18-alpine",
			postgres.WithDatabase("cocon"),
			postgres.WithUsername("cocon"),
			postgres.WithPassword("cocon"),
			testcontainers.WithFiles(testcontainers.ContainerFile{
				HostFilePath:      filepath.Join("..", "..", "deploy", "postgres", "roles.psql"),
				ContainerFilePath: "/cocon/roles.psql",
				FileMode:          0o644,
			}),
			postgres.WithInitScripts(filepath.Join("..", "..", "deploy", "postgres", "init", "01-roles.sh")),
			postgres.BasicWaitStrategies(),
			// Typical small-server settings; fsync stays on so numbers are realistic.
			testcontainers.WithCmd("postgres", "-c", "max_connections=200", "-c", "shared_buffers=256MB"),
		)
		if err != nil {
			fmt.Fprintln(os.Stderr, "start postgres:", err)
			return 1
		}
		defer func() { _ = testcontainers.TerminateContainer(ctr) }()
		adminURL, err = ctr.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

func withDB(u, db, user, pass string) string {
	p, _ := url.Parse(u)
	p.Path = "/" + db
	if user != "" {
		p.User = url.UserPassword(user, pass)
	}
	return p.String()
}

type env struct {
	ownerURL, appURL string
	app              *pgxpool.Pool // cocon_app, subject to RLS
	owner            *pgxpool.Pool // superuser, for assertions
}

// newEnv creates a fresh database with the spike schema.
func newEnv(t *testing.T, extraSchema string, appMaxConns int32) *env {
	t.Helper()
	if testing.Short() {
		t.Skip("integration spike (needs Docker)")
	}
	ctx := context.Background()
	name := fmt.Sprintf("spike_%d", dbSeq.Add(1))
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	_ = admin.Close(ctx)

	e := &env{ownerURL: withDB(adminURL, name, "", ""), appURL: withDB(adminURL, name, "cocon_app", "cocon_app")}
	e.owner, err = pgxpool.New(ctx, e.ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.owner.Close)
	if _, err := e.owner.Exec(ctx, Schema+extraSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(e.appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = appMaxConns
	e.app, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.app.Close)
	return e
}

func (e *env) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.owner.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}
