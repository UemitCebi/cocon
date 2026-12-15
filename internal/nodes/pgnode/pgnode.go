// Package pgnode implements the Postgres node (postgres.query@1) and the
// postgres credential type (ENGINE.md §8). Queries are parameterized only:
// the SQL text and identifiers are fixed at save time, values are bound as
// $n parameters. Connections go through the netguard dialer.
package pgnode

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

// MaxRows caps the rows a run may return (all items together).
const MaxRows = 50_000

// CredentialType is the postgres connection credential.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: "postgres", DisplayName: "Postgres", Fields: []sdk.CredentialField{
		{Name: "host", DisplayName: "Host", Required: true},
		{Name: "port", DisplayName: "Port"},
		{Name: "database", DisplayName: "Database", Required: true},
		{Name: "user", DisplayName: "User", Required: true},
		{Name: "password", DisplayName: "Password", Secret: true},
		{Name: "sslmode", DisplayName: "SSL mode (disable, prefer, require, verify-ca, verify-full)"},
	}}
}

// Node is postgres.query@1.
type Node struct {
	policy netguard.Policy
}

// New returns the node; connections must pass policy.
func New(policy netguard.Policy) *Node { return &Node{policy: policy} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "postgres.query", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Postgres", Category: "action",
		Description: "Runs a parameterized query or inserts, updates or upserts rows.",
		Inputs:      mainPort, Outputs: mainPort,
		Idempotent:  false, // writes are possible; a crashed run is interrupted, not repeated
		Credentials: []sdk.CredentialSlot{{Name: "db", Types: []string{"postgres"}, Required: true}},
		Params: json.RawMessage(`{"type":"object","properties":{
			"operation":{"enum":["executeQuery","insert","update","upsert"],"default":"executeQuery"},
			"query":{"type":"string"},
			"parameters":{"type":"array"},
			"table":{"type":"string"},
			"columns":{"type":"object","description":"column -> value for insert, update and upsert; objects and arrays are written as JSON (for json and jsonb columns), so pass them as they are rather than as text"},
			"where":{"type":"object"},
			"conflictColumns":{"type":"array","items":{"type":"string"}}}}`),
	}
}

var (
	identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	operations   = []string{"executeQuery", "insert", "update", "upsert"}
)

// ValidateParams implements sdk.ParamValidator: the statement shape must be
// fixed at save time so expressions can only ever bind values.
func (*Node) ValidateParams(p map[string]any) error {
	op, _ := p["operation"].(string)
	if op == "" {
		op = "executeQuery"
	}
	if !slices.Contains(operations, op) {
		return fmt.Errorf("operation must be one of %v", operations)
	}
	if op == "executeQuery" {
		q, ok := p["query"].(string)
		switch {
		case !ok || strings.TrimSpace(q) == "":
			return errors.New("query is required")
		case strings.Contains(q, "{{"):
			return errors.New("query must not contain expressions; use $1, $2 … and the parameters list")
		}
		return nil
	}
	if _, err := tableIdent(p["table"]); err != nil {
		return err
	}
	cols, _ := p["columns"].(map[string]any)
	if len(cols) == 0 {
		return errors.New("columns must name at least one column")
	}
	for c := range cols {
		if !identPattern.MatchString(c) {
			return fmt.Errorf("invalid column name %q", c)
		}
	}
	switch op {
	case "update":
		where, _ := p["where"].(map[string]any)
		if len(where) == 0 {
			return errors.New("update needs a where condition (column: value)")
		}
		for c := range where {
			if !identPattern.MatchString(c) {
				return fmt.Errorf("invalid where column %q", c)
			}
		}
	case "upsert":
		keys, _ := p["conflictColumns"].([]any)
		if len(keys) == 0 {
			return errors.New("upsert needs conflictColumns")
		}
		for _, k := range keys {
			if s, ok := k.(string); !ok || !identPattern.MatchString(s) {
				return fmt.Errorf("invalid conflict column %v", k)
			}
		}
	}
	return nil
}

// tableIdent parses "table" or "schema.table".
func tableIdent(v any) (pgx.Identifier, error) {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil, errors.New("table is required")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return nil, fmt.Errorf("invalid table %q (use table or schema.table)", s)
	}
	for _, part := range parts {
		if !identPattern.MatchString(part) {
			return nil, fmt.Errorf("invalid table %q (letters, digits, _; no expressions)", s)
		}
	}
	return pgx.Identifier(parts), nil
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	raw := map[string]any{}
	for _, name := range []string{"operation", "query", "table", "columns", "where", "conflictColumns"} {
		if v, ok, err := in.Param(name, 0); err != nil {
			return sdk.Permanent(err)
		} else if ok {
			raw[name] = v
		}
	}
	// The engine validates every version (ValidateParams) before running it;
	// checking the statement shape again here is a cheap second line.
	if err := n.ValidateParams(raw); err != nil {
		return sdk.Permanent(err)
	}
	cred, err := in.Credential("db")
	if err != nil {
		return err
	}
	conn, err := n.connect(ctx, cred)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	rows := 0
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, _ sdk.Item) ([]sdk.Item, error) {
		sql, args, err := statement(in, i, raw)
		if err != nil {
			return nil, err
		}
		items, err := run(ctx, conn, sql, args, MaxRows-rows)
		rows += len(items)
		return items, err
	})
}

func (n *Node) connect(ctx context.Context, c sdk.Credential) (*pgx.Conn, error) {
	port := c.String("port")
	if port == "" {
		port = "5432"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, sdk.Permanent(fmt.Errorf("credential port %q is not a number", port))
	}
	sslmode := c.String("sslmode")
	if sslmode == "" {
		sslmode = "prefer"
	}
	if !slices.Contains([]string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}, sslmode) {
		return nil, sdk.Permanent(fmt.Errorf("credential sslmode %q is invalid", sslmode))
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword(c.String("user"), c.String("password")),
		Host: c.String("host") + ":" + port, Path: "/" + c.String("database"),
		RawQuery: url.Values{"sslmode": {sslmode}, "connect_timeout": {"10"}, "application_name": {"cocon"}}.Encode()}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, sdk.Permanent(errors.New("invalid postgres credential (host, database, user)"))
	}
	cfg.DialFunc = n.policy.Dialer(10 * time.Second).DialContext
	cfg.Fallbacks = nil // no silent fallback hosts or ports
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, sdk.Permanent(err)
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) { // authentication, unknown database, …
			return nil, sdk.Permanent(fmt.Errorf("connect: %s (%s)", pgErr.Message, pgErr.Code))
		}
		return nil, sdk.Retryable(fmt.Errorf("connect to %s: %w", c.String("host"), errors.Unwrap(err)))
	}
	// json/jsonb with exact numbers (large IDs inside JSON documents).
	conn.TypeMap().RegisterType(&pgtype.Type{Name: "json", OID: pgtype.JSONOID, Codec: &pgtype.JSONCodec{Marshal: json.Marshal, Unmarshal: sdk.DecodeJSON}})
	conn.TypeMap().RegisterType(&pgtype.Type{Name: "jsonb", OID: pgtype.JSONBOID, Codec: &pgtype.JSONBCodec{Marshal: json.Marshal, Unmarshal: sdk.DecodeJSON}})
	return conn, nil
}

// statement builds the SQL and arguments for item i.
func statement(in sdk.Input, i int, raw map[string]any) (string, []any, error) {
	op, _ := raw["operation"].(string)
	if op == "" || op == "executeQuery" {
		var params []any
		if err := in.ParamInto("parameters", i, &params); err != nil {
			return "", nil, sdk.Permanent(err)
		}
		args := make([]any, len(params))
		for j, p := range params {
			args[j] = arg(p)
		}
		return raw["query"].(string), args, nil
	}
	table, _ := tableIdent(raw["table"])
	var cols, where map[string]any
	if err := in.ParamInto("columns", i, &cols); err != nil {
		return "", nil, sdk.Permanent(err)
	}
	if err := in.ParamInto("where", i, &where); err != nil {
		return "", nil, sdk.Permanent(err)
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for k := range cols {
			if !yield(k) {
				return
			}
		}
	})
	var args []any
	ph := func(v any) string {
		args = append(args, arg(v))
		return "$" + strconv.Itoa(len(args))
	}
	quoted := make([]string, len(names))
	values := make([]string, len(names))
	for j, c := range names {
		quoted[j] = pgx.Identifier{c}.Sanitize()
		values[j] = ph(cols[c])
	}
	switch op {
	case "insert", "upsert":
		sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table.Sanitize(), strings.Join(quoted, ", "), strings.Join(values, ", "))
		if op == "upsert" {
			keys, _ := raw["conflictColumns"].([]any)
			k := make([]string, len(keys))
			for j, key := range keys {
				k[j] = pgx.Identifier{key.(string)}.Sanitize()
			}
			set := make([]string, 0, len(quoted))
			for _, q := range quoted {
				set = append(set, q+" = EXCLUDED."+q)
			}
			sql += fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s", strings.Join(k, ", "), strings.Join(set, ", "))
		}
		return sql + " RETURNING *", args, nil
	default: // update
		set := make([]string, len(names))
		for j := range names {
			set[j] = quoted[j] + " = " + values[j]
		}
		conds := make([]string, 0, len(where))
		for _, c := range slices.Sorted(func(yield func(string) bool) {
			for k := range where {
				if !yield(k) {
					return
				}
			}
		}) {
			conds = append(conds, pgx.Identifier{c}.Sanitize()+" = "+ph(where[c]))
		}
		return fmt.Sprintf("UPDATE %s SET %s WHERE %s RETURNING *", table.Sanitize(), strings.Join(set, ", "), strings.Join(conds, " AND ")), args, nil
	}
}

// arg converts expression values into something pgx encodes for any column
// type: exact integers as int64, other numbers as text (numeric parses it),
// objects and arrays as JSON.
func arg(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		return t.String()
	case map[string]any, []any:
		b, _ := json.Marshal(t)
		return string(b)
	default:
		return v
	}
}

func run(ctx context.Context, conn *pgx.Conn, sql string, args []any, budget int) ([]sdk.Item, error) {
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	var items []sdk.Item
	for rows.Next() {
		if len(items) >= budget {
			return nil, sdk.Permanent(fmt.Errorf("query returned more than %d rows in this run; add LIMIT or paginate", MaxRows))
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, classify(err)
		}
		row := make(map[string]any, len(vals))
		for j, f := range fields {
			row[f.Name] = jsonValue(vals[j])
		}
		items = append(items, sdk.Item{JSON: row})
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	if len(fields) == 0 {
		items = []sdk.Item{{JSON: map[string]any{"rowsAffected": rows.CommandTag().RowsAffected()}}}
	}
	return items, nil
}

// classify: SQL errors (syntax, constraints, permissions) are permanent;
// serialization failures, deadlocks and connection problems are retryable.
func classify(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		msg := fmt.Errorf("%s (SQLSTATE %s)", pgErr.Message, pgErr.Code)
		switch {
		case pgErr.Code == "40001" || pgErr.Code == "40P01" || strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "57P01":
			return sdk.Retryable(msg)
		default:
			return sdk.Permanent(msg)
		}
	}
	if pgconn.SafeToRetry(err) || pgconn.Timeout(err) {
		return sdk.Retryable(err)
	}
	return err
}

// jsonValue converts pgx values into JSON-friendly values without losing
// precision.
func jsonValue(v any) any {
	switch t := v.(type) {
	case nil, bool, string, int16, int32, int64, float32, float64, map[string]any:
		return t
	case json.Number:
		return t
	case time.Time:
		// UTC, so output does not depend on the worker's time zone.
		return t.UTC().Format(time.RFC3339Nano)
	case []byte:
		return base64.StdEncoding.EncodeToString(t)
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", t[0:4], t[4:6], t[6:8], t[8:10], t[10:16])
	case pgtype.Numeric:
		if !t.Valid {
			return nil
		}
		if t.NaN || t.InfinityModifier != pgtype.Finite {
			b, _ := t.MarshalJSON()
			return string(b)
		}
		return json.Number(numericString(t))
	case netip.Prefix:
		return t.String()
	case netip.Addr:
		return t.String()
	case pgtype.Interval:
		if !t.Valid {
			return nil
		}
		// ISO 8601 duration, e.g. P1M2DT3.5S
		return fmt.Sprintf("P%dM%dDT%gS", t.Months, t.Days, float64(t.Microseconds)/1e6)
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = jsonValue(x)
		}
		return out
	case fmt.Stringer:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

// numericString renders an exact decimal (no float rounding).
func numericString(n pgtype.Numeric) string {
	if n.Int == nil {
		return "0"
	}
	digits := new(big.Int).Abs(n.Int).String()
	neg := n.Int.Sign() < 0
	switch {
	case n.Exp >= 0:
		digits += strings.Repeat("0", int(n.Exp))
	default:
		scale := int(-n.Exp)
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale-len(digits)+1) + digits
		}
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	if neg {
		return "-" + digits
	}
	return digits
}
