package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fastschema/qjs"
)

// QJS runs code in QuickJS-NG compiled to WASM, executed by wazero
// (github.com/fastschema/qjs). One runtime per invocation unless Reuse is set.
type QJS struct {
	// EmptyDir is mounted as the WASI root. qjs defaults to mounting the
	// process working directory, which would expose host files.
	EmptyDir string
	// Reuse keeps one runtime across invocations (warm path). Unsafe across
	// tenants: globals persist between runs.
	Reuse bool
	// NoHarden skips removing the std/os globals (to demonstrate exposure).
	NoHarden bool
	rt       *qjs.Runtime
}

func (*QJS) Name() string { return "qjs-wasm" }

// NewQJS creates the sandbox with an empty, private directory as WASI root.
func NewQJS() (*QJS, error) {
	dir, err := os.MkdirTemp("", "cocon-qjs-root-")
	if err != nil {
		return nil, err
	}
	return &QJS{EmptyDir: dir}, nil
}

// Close releases the reused runtime and the empty root.
func (s *QJS) Close() {
	if s.rt != nil {
		safeClose(s.rt)
		s.rt = nil
	}
	if s.EmptyDir != "" {
		_ = os.RemoveAll(s.EmptyDir)
	}
}

// hardenScript removes the QuickJS std/os helpers qjs installs as globals.
const hardenScript = `"use strict";
for (const k of ["std", "os", "bjson", "setTimeout", "setInterval", "clearTimeout", "clearInterval", "print", "scriptArgs"]) {
  try { delete globalThis[k]; } catch (e) {}
}`

func (s *QJS) newRuntime(ctx context.Context, lim Limits) (*qjs.Runtime, error) {
	return qjs.New(qjs.Option{
		Context:            ctx,
		CloseOnContextDone: true, // NB: process-global in qjs (first compile wins)
		CWD:                s.EmptyDir,
		MemoryLimit:        lim.MemoryMB << 20,
		MaxStackSize:       1 << 20,
		Stdout:             io.Discard,
		Stderr:             io.Discard,
	})
}

func (s *QJS) Run(ctx context.Context, code string, in Input, lim Limits) (res Result, err error) {
	pre, err := prelude(code, in)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	var rt *qjs.Runtime
	if s.Reuse && s.rt != nil {
		rt = s.rt
		rt.Context().Context = ctx // per-run deadline on a reused runtime
	} else {
		if rt, err = s.newRuntime(ctx, lim); err != nil {
			return Result{}, err
		}
		if !s.NoHarden {
			v, herr := rt.Eval("harden.js", qjs.Code(hardenScript))
			if herr != nil {
				rt.Close()
				return Result{}, herr
			}
			v.Free()
		}
		if s.Reuse {
			s.rt = rt
		}
	}
	defer func() {
		if r := recover(); r != nil { // qjs panics when wazero aborts the module
			err = qjsErr(ctx, fmt.Errorf("%v", r))
		}
		if s.Reuse && err == nil {
			// The module is closed once the context it runs under is done,
			// so a reused runtime must not keep the per-run context.
			rt.Context().Context = context.Background()
		}
		if !s.Reuse || err != nil {
			safeClose(rt)
			if s.rt == rt {
				s.rt = nil
			}
		}
	}()

	v, err := rt.Eval("prelude.js", qjs.Code(pre))
	if err != nil {
		return Result{}, qjsErr(ctx, err)
	}
	v.Free()
	if v, err = rt.Eval("harness.js", qjs.Code(harnessScript)); err != nil {
		return Result{}, qjsErr(ctx, err)
	}
	v.Free()
	if v, err = rt.Eval("finalize.js", qjs.Code(finalizeScript)); err != nil {
		return Result{}, qjsErr(ctx, err)
	}
	out := v.String()
	v.Free()
	return decodeResult(out)
}

// safeClose: after wazero aborted the module (deadline), qjs's Close panics
// because it calls into the closed module.
func safeClose(rt *qjs.Runtime) {
	defer func() { _ = recover() }()
	rt.Close()
}

func qjsErr(ctx context.Context, err error) error {
	msg := err.Error()
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%w", ErrTimeout)
	case strings.Contains(msg, "out of memory"):
		return fmt.Errorf("%w: %s", ErrMemoryLimit, firstLine(msg))
	}
	return engineError(msg)
}
