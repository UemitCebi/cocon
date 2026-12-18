package codenode_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

func js(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func run(t *testing.T, code string, in codenode.Input) (codenode.Result, error) {
	t.Helper()
	return codenode.QuickJS{}.Run(context.Background(), code, in, codenode.DefaultLimits)
}

func TestBatchTransform(t *testing.T) {
	in := codenode.Input{Mode: codenode.ModeBatch,
		Items: []obj{{"price": 2.5, "qty": 4}, {"price": 1, "qty": 3}},
		Vars:  obj{"factor": 2}, Execution: obj{"id": "e1"}}
	res, err := run(t, `console.log("n", items.length, {a: 1});
return items.map(i => ({ json: { total: i.json.price * i.json.qty * $vars.factor, exec: $execution.id } }));`, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := js(t, res.Items); got != `[{"exec":"e1","total":20},{"exec":"e1","total":6}]` {
		t.Errorf("items %s", got)
	}
	if len(res.Logs) != 1 || res.Logs[0] != `n 2 {"a":1}` {
		t.Errorf("logs %q", res.Logs)
	}
	if _, ok := res.Items[0]["total"].(json.Number); !ok {
		t.Errorf("numbers must decode exactly as json.Number, got %T", res.Items[0]["total"])
	}
}

func TestPerItemReturnShapes(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{`return { json: { x: item.json.n + 1 } };`, `[{"x":2}]`},
		{`return [{ json: { a: 1 } }, { json: { b: 2 } }];`, `[{"a":1},{"b":2}]`},
		{`return null;`, `[]`},
		{`if (false) return 1;`, `[]`},
	} {
		res, err := run(t, tc.code, codenode.Input{Mode: codenode.ModePerItem, Items: []obj{{"n": 1}}})
		if err != nil {
			t.Fatalf("%s: %v", tc.code, err)
		}
		if got := js(t, res.Items); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.code, got, tc.want)
		}
	}
}

func TestUserErrors(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		line       int
		msg        string
	}{
		{"runtime", "const a = 1;\nconst b = null;\nreturn b.foo;", 3, "TypeError"},
		{"throw", "\n\nthrow new Error('boom');", 3, "boom"},
		{"syntax", "const x = ;", 1, "SyntaxError"},
		{"in callback", "const xs = [1, 2];\nreturn xs.map(x => {\n  if (x === 2) undefinedFn();\n  return { json: { x } };\n});", 3, "undefinedFn"},
		{"not an array", "return 42;", 0, "must return an array"},
		{"bad item", "return [{ json: 1 }];", 0, "item 0 has no json object"},
		{"not an item", "return [1];", 0, "item 0 is not an object"},
		{"cyclic", "const a = {}; a.self = a; return [{ json: a }];", 0, "TypeError"},
		{"stack overflow", "function f() { return f() + 1; } f();", 1, "stack overflow"},
		{"deep JSON", "let o = {}; for (let i = 0; i < 1e5; i++) o = { o }; return [{ json: o }];", 0, "stack overflow"},
		{"deep parse", "JSON.parse('['.repeat(1e6)); return [];", 0, "stack overflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := run(t, tc.code, codenode.Input{Mode: codenode.ModeBatch, Items: []obj{{}}})
			var ce *codenode.CodeError
			if !errors.As(err, &ce) {
				t.Fatalf("want CodeError, got %v", err)
			}
			if ce.Line != tc.line || !strings.Contains(ce.Message, tc.msg) {
				t.Errorf("got line %d %q, want line %d containing %q", ce.Line, ce.Message, tc.line, tc.msg)
			}
		})
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	lim := codenode.Limits{MemoryMB: 64, Timeout: 200 * time.Millisecond}
	for _, code := range []string{"while (true) {}", "for (;;) { try { for (;;) {} } catch (e) {} }"} {
		start := time.Now()
		_, err := codenode.QuickJS{}.Run(context.Background(), code, codenode.Input{}, lim)
		if !errors.Is(err, codenode.ErrTimeout) {
			t.Fatalf("%s: want ErrTimeout, got %v", code, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("%s: took %v", code, d)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := (codenode.QuickJS{}).Run(ctx, "for (;;) { Math.random(); }", codenode.Input{}, codenode.DefaultLimits); !errors.Is(err, codenode.ErrTimeout) {
		t.Fatalf("cancel: want ErrTimeout, got %v", err)
	}
}

func TestMemoryLimit(t *testing.T) {
	bombs := map[string]string{
		"objects": `const keep = []; for (let i = 0; ; i++) { keep.push({ i, s: "abc" + i }); }`,
		"buffers": `const keep = []; for (let i = 0; i < 256; i++) { keep.push(new Uint8Array(1 << 20)); } return [];`,
		"strings": `const keep = []; for (let i = 0; i < 256; i++) { keep.push("x".repeat(1 << 20) + i); } return [];`,
	}
	for name, code := range bombs {
		t.Run(name, func(t *testing.T) {
			if testing.Short() && name != "objects" {
				t.Skip("allocates up to 64 MB")
			}
			_, err := codenode.QuickJS{}.Run(context.Background(), code, codenode.Input{},
				codenode.Limits{MemoryMB: 32, Timeout: 20 * time.Second})
			if !errors.Is(err, codenode.ErrMemoryLimit) {
				t.Fatalf("want ErrMemoryLimit, got %v", err)
			}
		})
	}
}

func TestNoHostAccess(t *testing.T) {
	res, err := run(t, `return [{ json: {
  require: typeof require, process: typeof process, fetch: typeof fetch, XMLHttpRequest: typeof XMLHttpRequest,
  std: typeof std, os: typeof os, setTimeout: typeof setTimeout, print: typeof print, scriptArgs: typeof scriptArgs,
} }];`, codenode.Input{})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range res.Items[0] {
		if v != "undefined" {
			t.Errorf("global %s is reachable (%v)", k, v)
		}
	}
	// Dynamic import must not load host modules.
	res, err = run(t, `let r = "sync"; import("std").then(() => { r = "loaded"; }, e => { r = "rejected"; });
import("os").then(() => { r = "loaded"; }, () => {});
return [{ json: { r } }];`, codenode.Input{})
	var ce *codenode.CodeError
	if err != nil && !errors.As(err, &ce) {
		t.Fatalf("dynamic import: %v", err)
	}
	if err == nil && res.Items[0]["r"] == "loaded" {
		t.Errorf("host module loaded via dynamic import")
	}
}

func TestFreshVMPerInvocation(t *testing.T) {
	if _, err := run(t, `globalThis.leak = 1; Object.prototype.polluted = 1; return [];`, codenode.Input{}); err != nil {
		t.Fatal(err)
	}
	res, err := run(t, `return [{ json: { leak: typeof leak, polluted: typeof ({}).polluted } }];`, codenode.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if got := js(t, res.Items); got != `[{"leak":"undefined","polluted":"undefined"}]` {
		t.Errorf("state leaked: %s", got)
	}
}

func TestLogCaps(t *testing.T) {
	// A generous limit: the loop is heavy under -race on shared CI runners,
	// and the test is about log caps, not time.
	res, err := codenode.QuickJS{}.Run(context.Background(), `for (let i = 0; i < 2000; i++) console.log("x".repeat(10000)); return [];`,
		codenode.Input{}, codenode.Limits{MemoryMB: codenode.DefaultLimits.MemoryMB, Timeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Logs) != 1000 || len(res.Logs[0]) != 4096 {
		t.Errorf("logs not capped: %d lines, first %d bytes", len(res.Logs), len(res.Logs[0]))
	}
}

func TestNodeBatch(t *testing.T) {
	in := &sdktest.Input{
		Ports:  map[string][]sdk.Item{"main": sdktest.Items(obj{"n": 1}, obj{"n": 2})},
		Params: obj{"code": "return items.filter(i => i.json.n > 1).map(i => ({ json: { n: i.json.n, v: $vars.v } }));"},
		Info:   sdk.ExecutionInfo{Vars: obj{"v": "x"}},
	}
	out, err := sdktest.Run(context.Background(), codenode.New(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := js(t, out.Ports["main"]); got != `[{"json":{"n":2,"v":"x"}}]` {
		t.Errorf("got %s", got)
	}
}

func TestNodePerItemOnError(t *testing.T) {
	in := &sdktest.Input{
		Ports:  map[string][]sdk.Item{"main": sdktest.Items(obj{"n": 1}, obj{"n": 0})},
		Params: obj{"mode": "perItem", "code": "if (item.json.n === 0) throw new Error('zero');\nreturn { json: { inv: 1 / item.json.n } };"},
		Info:   sdk.ExecutionInfo{OnError: "continue"},
	}
	out, err := sdktest.Run(context.Background(), codenode.New(), in)
	if err != nil {
		t.Fatal(err)
	}
	items := out.Ports["main"]
	if len(items) != 2 || js(t, items[0].JSON) != `{"inv":1}` {
		t.Fatalf("got %s", js(t, items))
	}
	if l := items[0].Lineage; len(l) != 1 || l[0].Index != 0 {
		t.Errorf("lineage %v", l)
	}
	if e := js(t, items[1].JSON); !strings.Contains(e, "line 1: Error: zero") {
		t.Errorf("error item %s", e)
	}

	in.Info.OnError = "stop"
	_, err = sdktest.Run(context.Background(), codenode.New(), in)
	if err == nil || sdk.IsRetryable(err) {
		t.Fatalf("want permanent error, got %v", err)
	}
}

func TestNodeCancelledReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: obj{"code": "for (;;) {}"}}
	_, err := sdktest.Run(ctx, codenode.New(), in)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestValidateParams(t *testing.T) {
	c := codenode.New()
	for _, tc := range []struct {
		params obj
		ok     bool
	}{
		{obj{"code": "return items;"}, true},
		{obj{"code": "return items;", "mode": "perItem"}, true},
		{obj{}, false},
		{obj{"code": "  "}, false},
		{obj{"code": "return [{ json: {{ json.x }} }];"}, false},
		{obj{"code": "return items;", "mode": "stream"}, false},
	} {
		if err := c.ValidateParams(tc.params); (err == nil) != tc.ok {
			t.Errorf("%v: err %v", tc.params, err)
		}
	}
}

func TestRegisters(t *testing.T) {
	r := registry.New().Register(codenode.New())
	if len(r.Descriptions()) != 1 {
		t.Fatal("not registered")
	}
}

func TestExpressionInCodeRejectedOnSave(t *testing.T) {
	reg := registry.New().Register(core.All()...).Register(codenode.New())
	def, err := workflow.Parse([]byte(`{"schemaVersion":2,"name":"w","settings":{},"nodes":[
		{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},
		{"id":"c","name":"c","type":"core.code@1","params":{"code":"return [{ json: { a: {{ json.a }} } }];"},"settings":{}}],
		"connections":[{"from":"t","fromPort":"main","to":"c","toPort":"main"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = graph.Compile(def, reg)
	if err == nil || !strings.Contains(err.Error(), "nodes[1].params") {
		t.Fatalf("got %v", err)
	}
}

func TestNodeBinary(t *testing.T) {
	ctx := context.Background()
	in := &sdktest.Input{}
	csv, err := in.PutBlob(ctx, strings.NewReader("no,amount\nA-1,9.50\n"), sdk.BlobMeta{FileName: "a.csv", MimeType: "text/csv"})
	if err != nil {
		t.Fatal(err)
	}
	pdf, _ := in.PutBlob(ctx, strings.NewReader("%PDF\xff"), sdk.BlobMeta{FileName: "b.pdf"})
	in.Ports = map[string][]sdk.Item{"main": {{JSON: obj{"n": 1.0}, Binary: map[string]sdk.BlobRef{"data": csv}}}}

	// Metadata only by default; text with readBinary; the file passes on.
	in.Params = obj{"code": `var b = items[0].binary.data;
return [{ json: { name: b.fileName, size: b.size, hasData: "data" in b }, binary: items[0].binary }];`}
	out, err := sdktest.Run(ctx, codenode.New(), in)
	if err != nil {
		t.Fatal(err)
	}
	it := out.Ports["main"][0]
	if got := js(t, []sdk.Item{{JSON: it.JSON}}); got != `[{"json":{"hasData":false,"name":"a.csv","size":19}}]` || it.Binary["data"] != csv {
		t.Errorf("metadata: %v %v", it.JSON, it.Binary)
	}

	in.Params = obj{"mode": "perItem", "readBinary": "text", "code": `var rows = item.binary.data.data.trim().split("\n").slice(1);
return rows.map(function (r) { var c = r.split(","); return { json: { no: c[0], amount: Number(c[1]) } }; });`}
	out, err = sdktest.Run(ctx, codenode.New(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := js(t, out.Ports["main"]); got != `[{"json":{"amount":9.5,"no":"A-1"},"lineage":[{"port":"main","index":0}]}]` {
		t.Errorf("text: %v", got)
	}

	// Renamed and relabelled pass-through.
	in.Params = obj{"code": `var b = items[0].binary.data; b.fileName = "x.csv";
return [{ json: {}, binary: { report: b } }];`}
	out, err = sdktest.Run(ctx, codenode.New(), in)
	if err != nil || out.Ports["main"][0].Binary["report"].FileName != "x.csv" || out.Ports["main"][0].Binary["report"].ID != csv.ID {
		t.Errorf("rename: %v %v", out.Ports, err)
	}

	in.Ports["main"] = []sdk.Item{{JSON: obj{}, Binary: map[string]sdk.BlobRef{"data": pdf}}}
	for _, c := range []struct {
		params obj
		err    string
	}{
		{obj{"readBinary": "text", "code": `return [];`}, `binary data "data" of item 0: not UTF-8 text; use readBinary "base64"`},
		{obj{"code": `return [{ json: {}, binary: { x: { id: "sha256:` + strings.Repeat("0", 64) + `" } } }];`}, "code cannot create files"},
		{obj{"code": `return [{ json: {}, binary: 1 }];`}, "binary field that is not an object"},
	} {
		_, err := sdktest.Run(ctx, codenode.New(), &sdktest.Input{Ports: in.Ports, Blobs: in.Blobs, Params: c.params})
		if err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%v: %v, want %q", c.params, err, c.err)
		}
	}
	in.Params = obj{"readBinary": "base64", "code": `return [{ json: { b: items[0].binary.data.data } }];`}
	out, err = sdktest.Run(ctx, codenode.New(), in)
	if err != nil || out.Ports["main"][0].JSON["b"] != "JVBERv8=" {
		t.Errorf("base64: %v %v", out.Ports, err)
	}
}
