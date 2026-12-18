package codenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"modernc.org/quickjs"

	"cocon.xebi.io/pkg/sdk"
)

// Limits bounds one sandbox invocation.
type Limits struct {
	MemoryMB int
	Timeout  time.Duration
}

// DefaultLimits are the slice-1 defaults (ENGINE.md §7.2, ADR 0015).
var DefaultLimits = Limits{MemoryMB: 64, Timeout: 5 * time.Second}

// Mode selects how user code is called.
type Mode string

const (
	// ModeBatch calls the code once with all items as `items`; it must
	// return an array of items.
	ModeBatch Mode = "batch"
	// ModePerItem calls the code once per item as `item`; it returns an
	// item, an array of items, or null/undefined to drop the item.
	ModePerItem Mode = "perItem"
)

// Input is what user code sees.
type Input struct {
	Mode  Mode
	Items []map[string]any // batch: all items' JSON; perItem: exactly one
	// Binary is each item's binary data as user code sees it (name →
	// {id, fileName, mimeType, size, data?}), parallel to Items; nil entries
	// mean none.
	Binary    []map[string]any
	Vars      map[string]any
	Execution map[string]any
}

// Result is what user code returned plus captured console output.
type Result struct {
	Items []map[string]any
	// Binary is the binary field of each returned item (nil: none),
	// parallel to Items.
	Binary []map[string]any
	Logs   []string
}

// Sandbox runs untrusted JavaScript.
type Sandbox interface {
	Run(ctx context.Context, code string, in Input, lim Limits) (Result, error)
}

// Error kinds, comparable with errors.Is.
var (
	ErrTimeout     = errors.New("code: time limit exceeded")
	ErrMemoryLimit = errors.New("code: memory limit exceeded")
)

// CodeError is an error raised by user code. Line is relative to the user's
// code (1-based), 0 when unknown.
type CodeError struct {
	Line    int
	Message string
}

func (e *CodeError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, e.Message)
	}
	return e.Message
}

const (
	maxLogs     = 1000
	maxLogBytes = 4096
)

// QuickJS is the production sandbox: modernc.org/quickjs (QuickJS
// transpiled to pure Go), one fresh VM per invocation. The VM has no host
// functions: no network, filesystem, timers or module loading.
type QuickJS struct{}

// Run executes code. User errors come back as *CodeError, limit violations
// as ErrTimeout / ErrMemoryLimit; logs are returned in every case.
func (QuickJS) Run(ctx context.Context, code string, in Input, lim Limits) (res Result, err error) {
	pre, err := prelude(code, in)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	vm, err := quickjs.NewVM()
	if err != nil {
		return Result{}, fmt.Errorf("code: start VM: %w", err)
	}
	defer func() { _ = vm.Close() }()
	vm.SetMemoryLimit(uintptr(lim.MemoryMB) << 20)
	// The stack limit counts JS call frames (libc.TLS slots), not bytes. The
	// library default (5,000) makes deep recursion a catchable error long
	// before the goroutine stack overflows, which would kill the process.
	vm.SetMaxStackSize(0)
	if err := vm.SetEvalTimeout(lim.Timeout); err != nil {
		return Result{}, fmt.Errorf("code: %w", err)
	}
	stop := context.AfterFunc(ctx, vm.Interrupt)
	defer stop()

	for _, script := range []string{pre, harnessScript} {
		if _, err := vm.Eval(script, quickjs.EvalGlobal); err != nil {
			return Result{}, vmError(ctx, err)
		}
	}
	v, err := vm.Eval(finalizeScript, quickjs.EvalGlobal)
	if err != nil {
		return Result{}, vmError(ctx, err)
	}
	s, ok := v.(string)
	if !ok {
		return Result{}, fmt.Errorf("code: unexpected result type %T", v)
	}
	return decodeResult(s)
}

// prelude installs the input and a capturing console. Input travels as a
// JSON string literal parsed inside the VM.
func prelude(code string, in Input) (string, error) {
	items := make([]map[string]any, len(in.Items))
	for i, it := range in.Items {
		items[i] = map[string]any{"json": orEmpty(it)}
		if i < len(in.Binary) && in.Binary[i] != nil {
			items[i]["binary"] = in.Binary[i]
		}
	}
	payload := map[string]any{"items": items, "vars": orEmpty(in.Vars), "execution": orEmpty(in.Execution)}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("code: encode input: %w", err)
	}
	lit, err := json.Marshal(string(raw)) // a JSON string literal is a valid JS string literal
	if err != nil {
		return "", err
	}
	codeLit, err := json.Marshal(code)
	if err != nil {
		return "", err
	}
	return `"use strict";
globalThis.__code = ` + string(codeLit) + `;
globalThis.__perItem = ` + strconv.FormatBool(in.Mode == ModePerItem) + `;
globalThis.__in = JSON.parse(` + string(lit) + `);
globalThis.__logs = [];
globalThis.console = { log: function () {
  if (__logs.length >= ` + strconv.Itoa(maxLogs) + `) return;
  var parts = [];
  for (var i = 0; i < arguments.length; i++) {
    var a = arguments[i];
    var s;
    try { s = typeof a === "string" ? a : JSON.stringify(a); } catch (e) { s = String(a); }
    parts.push(s === undefined ? String(a) : s);
  }
  __logs.push(parts.join(" ").slice(0, ` + strconv.Itoa(maxLogBytes) + `));
} };
console.info = console.warn = console.error = console.debug = console.log;
`, nil
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// harnessScript compiles the user code with new Function, so syntax errors
// are catchable, and records user errors as data. The body of a new Function
// starts at line 3 of its source in QuickJS. Interrupts and the deadline are
// not catchable by user code.
const harnessScript = `"use strict";
(function () {
  function loc(e) {
    var s = String(e && e.message) + "\n" + String(e && e.stack);
    var m = /<input>:(\d+)/.exec(s);
    return m ? Math.max(0, parseInt(m[1], 10) - 2) : 0;
  }
  function fail(e) {
    var oom = e === null || /out of memory/i.test(String(e && e.message));
    globalThis.__err = { kind: oom ? "oom" : "code", line: oom ? 0 : loc(e),
      message: e === null ? "null" : String(e && e.name ? e.name + ": " + e.message : e) };
  }
  var fn;
  try {
    fn = __perItem ? new Function("item", "$vars", "$execution", __code)
                   : new Function("items", "$vars", "$execution", __code);
  } catch (e) { fail(e); return; }
  try {
    var arg = __perItem ? __in.items[0] : __in.items;
    globalThis.__out = fn(arg, __in.vars, __in.execution);
  } catch (e) { fail(e); }
})();`

// finalizeScript validates the returned value and serializes it. Items are
// { json: object }; anything else is a user error naming the bad index.
const finalizeScript = `(function () {
  function err(msg) { return JSON.stringify({ error: { kind: "code", line: 0, message: msg }, logs: __logs }); }
  if (globalThis.__err) return JSON.stringify({ error: __err, logs: __logs });
  var out = __out;
  if (__perItem) {
    if (out === null || out === undefined) out = [];
    else if (!Array.isArray(out)) out = [out];
  } else if (!Array.isArray(out)) {
    return err("TypeError: Code node must return an array of items, e.g. [{ json: {...} }]");
  }
  var items = [], binary = [];
  for (var i = 0; i < out.length; i++) {
    var it = out[i];
    if (it === null || typeof it !== "object" || Array.isArray(it)) return err("TypeError: returned item " + i + " is not an object of the form { json: {...} }");
    var j = it.json;
    if (j === null || typeof j !== "object" || Array.isArray(j)) return err("TypeError: returned item " + i + " has no json object");
    var b = it.binary;
    if (b !== undefined && b !== null && (typeof b !== "object" || Array.isArray(b))) return err("TypeError: returned item " + i + " has a binary field that is not an object");
    items.push(j);
    binary.push(b === undefined ? null : b);
  }
  var s;
  try { s = JSON.stringify({ items: items, binary: binary, logs: __logs }); } catch (e) { return err(String(e && e.name ? e.name + ": " + e.message : e)); }
  return s;
})()`

type envelope struct {
	Items  []json.RawMessage `json:"items"`
	Binary []json.RawMessage `json:"binary"`
	Logs   []string          `json:"logs"`
	Error  *struct {
		Kind    string `json:"kind"`
		Line    int    `json:"line"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeResult(s string) (Result, error) {
	var env envelope
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		return Result{}, fmt.Errorf("code: decode result: %w", err)
	}
	res := Result{Logs: env.Logs}
	if e := env.Error; e != nil {
		if e.Kind == "oom" {
			return res, fmt.Errorf("%w: %s", ErrMemoryLimit, e.Message)
		}
		return res, &CodeError{Line: e.Line, Message: e.Message}
	}
	res.Items = make([]map[string]any, len(env.Items))
	for i, raw := range env.Items {
		// Exact numbers, like every other node's items.
		if err := sdk.DecodeJSON(raw, &res.Items[i]); err != nil {
			return Result{}, fmt.Errorf("code: decode item %d: %w", i, err)
		}
	}
	res.Binary = make([]map[string]any, len(env.Items))
	for i := range env.Items {
		if i < len(env.Binary) && len(env.Binary[i]) > 0 && string(env.Binary[i]) != "null" {
			if err := sdk.DecodeJSON(env.Binary[i], &res.Binary[i]); err != nil {
				return Result{}, fmt.Errorf("code: decode binary of item %d: %w", i, err)
			}
		}
	}
	return res, nil
}

// vmError classifies an error that did not come back through the harness.
func vmError(ctx context.Context, err error) error {
	msg := err.Error()
	switch {
	case ctx.Err() != nil || strings.Contains(msg, "interrupted"):
		return ErrTimeout
	case strings.Contains(msg, "out of memory"), msg == "null":
		// Under memory pressure QuickJS may fail to allocate the exception
		// object itself and surface a bare "null" exception.
		return fmt.Errorf("%w: %s", ErrMemoryLimit, firstLine(msg))
	}
	return fmt.Errorf("code: engine error: %s", firstLine(msg))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
