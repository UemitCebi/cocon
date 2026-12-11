package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/qjs"
	"modernc.org/quickjs"
)

// engines returns fresh sandboxes (one runtime per invocation).
func engines(t testing.TB) []Sandbox {
	q, err := NewQJS()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Close)
	return []Sandbox{Goja{}, q, &Modernc{}}
}

func items(n int) Input {
	in := Input{Vars: map[string]any{"factor": 2}}
	for i := 0; i < n; i++ {
		in.Items = append(in.Items, Item{JSON: map[string]any{"id": i, "price": 1.5, "qty": i % 7, "name": "item-" + strconv.Itoa(i)}})
	}
	return in
}

const transform = `return items.map(i => ({ json: { ...i.json, total: i.json.price * i.json.qty * $vars.factor, upper: i.json.name.toUpperCase() } }));`

func TestTransform(t *testing.T) {
	for _, sb := range engines(t) {
		t.Run(sb.Name(), func(t *testing.T) {
			res, err := sb.Run(context.Background(), "console.log('n', items.length, {a: 1});\n"+transform, items(3), DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Items) != 3 || res.Items[2].JSON["total"].(float64) != 1.5*2*2 || res.Items[1].JSON["upper"] != "ITEM-1" {
				t.Fatalf("unexpected items: %+v", res.Items)
			}
			if len(res.Logs) != 1 || res.Logs[0] != `n 3 {"a":1}` {
				t.Fatalf("unexpected logs: %q", res.Logs)
			}
		})
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	for _, sb := range engines(t) {
		t.Run(sb.Name()+"/timeout", func(t *testing.T) {
			start := time.Now()
			_, err := sb.Run(context.Background(), "while (true) {}", items(1), Limits{MemoryMB: 64, Timeout: 200 * time.Millisecond})
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("want ErrTimeout, got %v", err)
			}
			t.Logf("stopped after %v", time.Since(start).Round(time.Millisecond))
			if time.Since(start) > 2*time.Second {
				t.Fatalf("took too long: %v", time.Since(start))
			}
		})
		t.Run(sb.Name()+"/catch-timeout", func(t *testing.T) {
			// User code must not be able to swallow the interrupt.
			_, err := sb.Run(context.Background(), "for (;;) { try { for (;;) {} } catch (e) {} }", items(1), Limits{MemoryMB: 64, Timeout: 200 * time.Millisecond})
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("want ErrTimeout, got %v", err)
			}
		})
		t.Run(sb.Name()+"/cancel", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(100*time.Millisecond, cancel)
			start := time.Now()
			_, err := sb.Run(ctx, "for (;;) { Math.random(); }", items(1), DefaultLimits)
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("want ErrTimeout on cancel, got %v", err)
			}
			t.Logf("cancelled after %v", time.Since(start).Round(time.Millisecond))
		})
	}
}

const (
	memoryBomb  = `const keep = []; for (let i = 0; ; i++) { keep.push({ i, s: "abc" + i }); } return [];`
	bufferBomb  = `const keep = []; for (let i = 0; i < 256; i++) { const a = new Uint8Array(1 << 20); a[0] = i; keep.push(a); } return [{ json: { mb: keep.length } }];`
	stringBomb  = `const keep = []; for (let i = 0; i < 256; i++) { keep.push("x".repeat(1 << 20) + i); } return [{ json: { mb: keep.length } }];`
	bombLimitMB = 64
	bombTimeout = 20 * time.Second
)

func TestMemoryLimitEnforced(t *testing.T) {
	bombs := map[string]string{"objects": memoryBomb, "buffers": bufferBomb, "strings": stringBomb}
	for _, sb := range engines(t) {
		if sb.Name() == "goja" {
			continue // see TestGojaMemoryUnbounded
		}
		for name, code := range bombs {
			t.Run(sb.Name()+"/"+name, func(t *testing.T) {
				if testing.Short() && name != "objects" {
					t.Skip("allocates up to 256 MB")
				}
				start := time.Now()
				res, err := sb.Run(context.Background(), code, Input{}, Limits{MemoryMB: bombLimitMB, Timeout: bombTimeout})
				took := time.Since(start).Round(time.Millisecond)
				switch {
				case errors.Is(err, ErrMemoryLimit):
					t.Logf("stopped by memory limit after %v", took)
				case err == nil && sb.Name() == "qjs-wasm" && name != "objects":
					// Documented finding: qjs does not count large allocations
					// against JS_SetMemoryLimit.
					t.Logf("NOT ENFORCED: allocated %v MB with a %d MB limit in %v", res.Items[0].JSON["mb"], bombLimitMB, took)
				default:
					t.Fatalf("want ErrMemoryLimit, got err=%v items=%v after %v", err, res.Items, took)
				}
				// The sandbox must stay usable afterwards.
				if _, err := sb.Run(context.Background(), "return items", items(1), DefaultLimits); err != nil {
					t.Fatalf("run after OOM: %v", err)
				}
			})
		}
	}
}

// TestGojaMemoryUnbounded shows that goja ignores the memory limit. A watchdog
// interrupts the script once the process heap grows by 512 MB so the test
// cannot exhaust the machine.
func TestGojaMemoryUnbounded(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates ~512 MB")
	}
	heap := func() uint64 {
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(s)
		return s[0].Value.Uint64()
	}
	runtime.GC()
	base := heap()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var peak atomic.Uint64
	go func() {
		for ctx.Err() == nil {
			grown := heap() - min(base, heap())
			if grown > peak.Load() {
				peak.Store(grown)
			}
			if grown > 512<<20 {
				cancel()
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	_, err := Goja{}.Run(ctx, memoryBomb, Input{}, Limits{MemoryMB: bombLimitMB, Timeout: bombTimeout})
	t.Logf("goja with MemoryMB=64: heap grew to %d MB before the external watchdog stopped it (err=%v)", peak.Load()>>20, err)
	if peak.Load() < 64<<20 {
		t.Fatalf("expected goja to exceed 64 MB, peak %d MB", peak.Load()>>20)
	}
}

const hostProbe = `return [{ json: {
  require: typeof require, process: typeof process, fetch: typeof fetch, XMLHttpRequest: typeof XMLHttpRequest,
  std: typeof std, os: typeof os, setTimeout: typeof setTimeout, print: typeof print, Deno: typeof Deno, Bun: typeof Bun,
} }];`

func TestNoHostAccess(t *testing.T) {
	for _, sb := range engines(t) {
		t.Run(sb.Name(), func(t *testing.T) {
			res, err := sb.Run(context.Background(), hostProbe, Input{}, DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range res.Items[0].JSON {
				if v != "undefined" {
					t.Errorf("global %s is reachable (%v)", k, v)
				}
			}
		})
	}
}

// TestQJSHostExposureWithoutHardening documents qjs defaults: std/os are
// globals and the WASI root is the process working directory.
func TestQJSHostExposureWithoutHardening(t *testing.T) {
	wd, _ := os.Getwd()
	unsafeQ := &QJS{EmptyDir: wd, NoHarden: true}
	res, err := unsafeQ.Run(context.Background(), `const s = std.loadFile("go.mod"); return [{ json: { head: s && s.slice(0, 13) } }];`, Input{}, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("unhardened qjs read host file go.mod: %q", res.Items[0].JSON["head"])
	if res.Items[0].JSON["head"] != "module cocon/" {
		t.Fatalf("expected host file to be readable without hardening, got %v", res.Items[0].JSON["head"])
	}
}

// TestQJSDynamicImport: deleting the std/os globals is not enough, import()
// still reaches qjs:std. Only an empty WASI root keeps host files out.
func TestQJSDynamicImport(t *testing.T) {
	wd, _ := os.Getwd()
	probe := func(root string) string {
		q := &QJS{EmptyDir: root, Reuse: true}
		defer func() { q.EmptyDir = ""; q.Close() }()
		if _, err := q.Run(context.Background(), `import("qjs:std").then(m => { globalThis.__leak = String(m.loadFile("go.mod")); }, e => { globalThis.__leak = "rejected: " + e; }); return [];`, Input{}, DefaultLimits); err != nil {
			return "error: " + err.Error()
		}
		res, err := q.Run(context.Background(), `return [{ json: { leak: typeof __leak === "undefined" ? "no job ran" : __leak.slice(0, 13) } }];`, Input{}, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(res.Items[0].JSON["leak"])
	}
	withWD := probe(wd)
	t.Logf("hardened, working dir mounted: import(\"qjs:std\") read go.mod -> %q", withWD)
	if withWD != "module cocon/" {
		t.Errorf("expected dynamic import to bypass global hardening, got %q", withWD)
	}
	empty := t.TempDir()
	withEmpty := probe(empty)
	t.Logf("hardened, empty root: %q", withEmpty)
	if withEmpty == "module cocon/" {
		t.Errorf("host file readable with empty root")
	}
}

func TestStateLeaksOnReuse(t *testing.T) {
	q, _ := NewQJS()
	q.Reuse = true
	defer q.Close()
	m := &Modernc{Reuse: true}
	defer m.Close()
	for _, sb := range []Sandbox{q, m} {
		t.Run(sb.Name(), func(t *testing.T) {
			if _, err := sb.Run(context.Background(), `globalThis.secret = "tenant-a"; return [];`, Input{}, DefaultLimits); err != nil {
				t.Fatal(err)
			}
			res, err := sb.Run(context.Background(), `return [{ json: { s: typeof secret === "undefined" ? null : secret } }];`, Input{}, DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("second run on reused runtime sees: %v", res.Items[0].JSON["s"])
			if res.Items[0].JSON["s"] != "tenant-a" {
				t.Fatalf("expected leak to be demonstrated")
			}
		})
	}
}

func TestErrorLineNumbers(t *testing.T) {
	cases := []struct {
		name, code string
		line       int
		msg        string
	}{
		{"runtime", "const a = 1;\nconst b = null;\nreturn b.foo;", 3, "TypeError"},
		{"throw", "\n\nthrow new Error('boom');", 3, "boom"},
		{"syntax", "const x = ;", 1, "SyntaxError"},
		{"in callback", "const xs = [1, 2];\nreturn xs.map(x => {\n  if (x === 2) undefinedFn();\n  return { json: { x } };\n});", 3, "undefinedFn"},
		{"bad return", "return 42;", 0, "must return an array"},
	}
	for _, sb := range engines(t) {
		for _, c := range cases {
			t.Run(sb.Name()+"/"+c.name, func(t *testing.T) {
				_, err := sb.Run(context.Background(), c.code, Input{}, DefaultLimits)
				var ce *CodeError
				if !errors.As(err, &ce) {
					t.Fatalf("want CodeError, got %T %v", err, err)
				}
				t.Logf("%v", ce)
				if ce.Line != c.line && sb.Name() == "qjs-wasm" {
					// Documented finding: QuickJS-NG in qjs attributes some
					// runtime errors in new Function bodies to line 1.
					t.Logf("qjs line mismatch: got %d, want %d", ce.Line, c.line)
				} else if ce.Line != c.line {
					t.Errorf("line = %d, want %d (%s)", ce.Line, c.line, ce.Message)
				}
				if !strings.Contains(ce.Message, c.msg) {
					t.Errorf("message %q does not contain %q", ce.Message, c.msg)
				}
			})
		}
	}
}

func TestLargeOutput(t *testing.T) {
	code := `const out = []; for (let i = 0; i < 100000; i++) out.push({ json: { i, s: "x".repeat(100) } }); return out;`
	for _, sb := range engines(t) {
		for _, mb := range []int{64, 256} {
			t.Run(fmt.Sprintf("%s/%dMB", sb.Name(), mb), func(t *testing.T) {
				start := time.Now()
				res, err := sb.Run(context.Background(), code, Input{}, Limits{MemoryMB: mb, Timeout: 30 * time.Second})
				switch {
				case err == nil:
					t.Logf("100k items (~12 MB JSON) ok in %v", time.Since(start).Round(time.Millisecond))
					if len(res.Items) != 100000 {
						t.Fatalf("got %d items", len(res.Items))
					}
				case errors.Is(err, ErrMemoryLimit):
					t.Logf("memory limit hit cleanly after %v", time.Since(start).Round(time.Millisecond))
				default:
					t.Fatalf("unexpected error: %v", err)
				}
			})
		}
	}
}

// TestMemoryOverhead reports the memory cost of a live runtime per engine
// (after evaluating a tiny script, so lazily allocated memory is touched).
func TestMemoryOverhead(t *testing.T) {
	if testing.Short() {
		t.Skip("measurement")
	}
	const n = 50
	rss := func() int64 {
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			return 0
		}
		v, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		return v << 10
	}
	heap := func() int64 {
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return int64(ms.HeapInuse)
	}
	const script = `var o = { a: [1, 2, 3], s: "x".repeat(100) }; JSON.stringify(o).length`
	measure := func(name string, mk func() func()) {
		h0, r0 := heap(), rss()
		closers := make([]func(), 0, n)
		for i := 0; i < n; i++ {
			closers = append(closers, mk())
		}
		h1, r1 := heap(), rss()
		t.Logf("%-16s per live runtime: Go heap %6.2f MB, process RSS %6.2f MB", name,
			float64(h1-h0)/n/(1<<20), float64(r1-r0)/n/(1<<20))
		for _, c := range closers {
			c()
		}
	}
	measure("goja", func() func() {
		vm := gojaNew()
		if _, err := vm.RunString(script); err != nil {
			t.Fatal(err)
		}
		return func() { _ = vm }
	})
	q, _ := NewQJS()
	defer q.Close()
	measure("qjs-wasm", func() func() {
		rt, err := q.newRuntime(context.Background(), DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		v, err := rt.Eval("m.js", qjs.Code(script))
		if err != nil {
			t.Fatal(err)
		}
		v.Free()
		return func() { safeClose(rt) }
	})
	measure("modernc-quickjs", func() func() {
		vm := moderncNew()
		if _, err := vm.Eval(script, quickjs.EvalGlobal); err != nil {
			t.Fatal(err)
		}
		return func() { _ = vm.Close() }
	})
}
