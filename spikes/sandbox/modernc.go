package sandbox

import (
	"context"
	"fmt"
	"strings"

	"modernc.org/quickjs"
)

// Modernc runs code in modernc.org/quickjs: QuickJS transpiled from C to pure
// Go (no cgo, no WASM). One VM per invocation unless Reuse is set.
type Modernc struct {
	Reuse bool
	vm    *quickjs.VM
}

func (*Modernc) Name() string { return "modernc-quickjs" }

// Close releases a reused VM.
func (s *Modernc) Close() {
	if s.vm != nil {
		_ = s.vm.Close()
		s.vm = nil
	}
}

func (s *Modernc) Run(ctx context.Context, code string, in Input, lim Limits) (res Result, err error) {
	pre, err := prelude(code, in)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	vm := s.vm
	if vm == nil {
		if vm, err = quickjs.NewVM(); err != nil {
			return Result{}, err
		}
		vm.SetMemoryLimit(uintptr(lim.MemoryMB) << 20)
		vm.SetMaxStackSize(1 << 20)
		if s.Reuse {
			s.vm = vm
		}
	}
	if err := vm.SetEvalTimeout(lim.Timeout); err != nil {
		return Result{}, err
	}
	stop := context.AfterFunc(ctx, vm.Interrupt)
	defer func() {
		stop()
		if !s.Reuse || err != nil {
			_ = vm.Close()
			if s.vm == vm {
				s.vm = nil
			}
		}
	}()

	if _, err := vm.Eval(pre, quickjs.EvalGlobal); err != nil {
		return Result{}, modErr(ctx, err)
	}
	if _, err := vm.Eval(harnessScript, quickjs.EvalGlobal); err != nil {
		return Result{}, modErr(ctx, err)
	}
	v, err := vm.Eval(finalizeScript, quickjs.EvalGlobal)
	if err != nil {
		return Result{}, modErr(ctx, err)
	}
	str, ok := v.(string)
	if !ok {
		return Result{}, fmt.Errorf("sandbox: unexpected result type %T", v)
	}
	return decodeResult(str)
}

func modErr(ctx context.Context, err error) error {
	msg := err.Error()
	switch {
	case ctx.Err() != nil || strings.Contains(msg, "interrupted"):
		return fmt.Errorf("%w", ErrTimeout)
	case strings.Contains(msg, "out of memory"), msg == "null":
		// Under memory pressure QuickJS may fail to allocate the exception
		// object itself and surface a bare "null" exception.
		return fmt.Errorf("%w: %s", ErrMemoryLimit, firstLine(msg))
	}
	return engineError(msg)
}
