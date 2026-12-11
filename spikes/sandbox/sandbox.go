// Package sandbox is a throwaway spike comparing JavaScript engines for the
// cocon Code node (ADR 0008, ENGINE.md §7.2). Not production code.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits bounds one Code node invocation.
type Limits struct {
	MemoryMB int
	Timeout  time.Duration
}

// DefaultLimits are the slice-1 defaults from ADR 0013.
var DefaultLimits = Limits{MemoryMB: 64, Timeout: 5 * time.Second}

// Item is the JSON part of a cocon item (binary refs are out of scope here).
type Item struct {
	JSON map[string]any `json:"json"`
}

// Input is what user code sees as `items` and `$vars`.
type Input struct {
	Items []Item         `json:"items"`
	Vars  map[string]any `json:"vars"`
}

// Result is what user code returned plus captured console output.
type Result struct {
	Items []Item   `json:"items"`
	Logs  []string `json:"logs"`
}

// Sandbox runs untrusted JavaScript.
type Sandbox interface {
	Name() string
	Run(ctx context.Context, code string, in Input, lim Limits) (Result, error)
}

// Error kinds, comparable with errors.Is.
var (
	ErrTimeout     = errors.New("sandbox: timeout")
	ErrMemoryLimit = errors.New("sandbox: memory limit exceeded")
)

// CodeError is a user-code error with a line number relative to the user's code.
type CodeError struct {
	Line    int // 0 when unknown
	Message string
}

func (e *CodeError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, e.Message)
	}
	return e.Message
}

const (
	maxLogs = 1000
	maxLog  = 4096
)

// prelude installs input and a capturing console. It is identical for every
// engine so the comparison is fair. Input is passed as a JSON string literal
// (engines living in WASM must copy data in anyway).
func prelude(code string, in Input) (string, error) {
	if in.Items == nil {
		in.Items = []Item{}
	}
	if in.Vars == nil {
		in.Vars = map[string]any{}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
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
globalThis.__in = JSON.parse(` + string(lit) + `);
globalThis.__logs = [];
globalThis.console = { log: function () {
  if (__logs.length >= ` + strconv.Itoa(maxLogs) + `) return;
  var parts = [];
  for (var i = 0; i < arguments.length; i++) {
    var a = arguments[i];
    parts.push(typeof a === "string" ? a : JSON.stringify(a));
  }
  __logs.push(parts.join(" ").slice(0, ` + strconv.Itoa(maxLog) + `));
} };
console.info = console.warn = console.error = console.debug = console.log;
`, nil
}

// harnessScript compiles the user code with new Function (so syntax errors
// are catchable) and records user errors as data. Line numbers come from the
// engine's stack: the body of a new Function starts at line 3 in goja and
// QuickJS alike. Engine-level aborts (interrupt, deadline) are not catchable.
const harnessScript = `"use strict";
(function () {
  function loc(e) {
    var s = String(e && e.message) + "\n" + String(e && e.stack);
    var m = /(?:<input>|<eval>):(\d+)/.exec(s);
    return m ? Math.max(0, parseInt(m[1], 10) - 2) : 0;
  }
  function fail(e) {
    var oom = e === null || /out of memory/i.test(String(e && e.message));
    globalThis.__err = { kind: oom ? "oom" : "code", line: oom ? 0 : loc(e),
      message: e === null ? "null" : String(e && e.name ? e.name + ": " + e.message : e) };
  }
  var fn;
  try { fn = new Function("items", "$vars", __code); } catch (e) { fail(e); return; }
  try { globalThis.__out = fn(__in.items, __in.vars); } catch (e) { fail(e); }
})();`

const finalizeScript = `(function () {
  if (globalThis.__err) return JSON.stringify({ error: __err, logs: __logs });
  if (!Array.isArray(__out)) return JSON.stringify({ error: { kind: "code", line: 0, message: "TypeError: Code node must return an array of items" }, logs: __logs });
  return JSON.stringify({ items: __out.map(function (i) { return { json: (i && i.json) || {} }; }), logs: __logs });
})()`

type envelope struct {
	Result
	Error *struct {
		Kind    string `json:"kind"`
		Line    int    `json:"line"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeResult(s string) (Result, error) {
	var env envelope
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		return Result{}, fmt.Errorf("sandbox: decode result: %w", err)
	}
	if e := env.Error; e != nil {
		if e.Kind == "oom" {
			return Result{Logs: env.Logs}, fmt.Errorf("%w: %s", ErrMemoryLimit, e.Message)
		}
		return Result{Logs: env.Logs}, &CodeError{Line: e.Line, Message: e.Message}
	}
	return env.Result, nil
}

// engineError wraps an error that did not come back through the harness.
func engineError(msg string) error {
	return fmt.Errorf("sandbox: engine error: %s", firstLine(msg))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
