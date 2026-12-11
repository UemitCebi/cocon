package sandbox

import (
	"context"
	"errors"
	"fmt"

	"github.com/dop251/goja"
)

// Goja runs code in a fresh goja runtime per invocation. goja cannot limit
// memory: Limits.MemoryMB is not enforced.
type Goja struct{}

func (Goja) Name() string { return "goja" }

func (Goja) Run(ctx context.Context, code string, in Input, lim Limits) (Result, error) {
	pre, err := prelude(code, in)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	vm := goja.New()
	vm.SetMaxCallStackSize(10_000)
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ErrTimeout) })
	defer stop()

	if _, err := vm.RunScript("prelude.js", pre); err != nil {
		return Result{}, gojaErr(err)
	}
	if _, err := vm.RunScript("harness.js", harnessScript); err != nil {
		return Result{}, gojaErr(err)
	}
	v, err := vm.RunScript("finalize.js", finalizeScript)
	if err != nil {
		return Result{}, gojaErr(err)
	}
	return decodeResult(v.String())
}

func gojaErr(err error) error {
	var ie *goja.InterruptedError
	if errors.As(err, &ie) {
		return fmt.Errorf("%w", ErrTimeout)
	}
	var ex *goja.Exception
	if errors.As(err, &ex) {
		return engineError(ex.String())
	}
	return engineError(err.Error())
}
