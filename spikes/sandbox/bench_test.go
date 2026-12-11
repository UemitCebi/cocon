package sandbox

import (
	"context"
	"testing"

	"github.com/dop251/goja"
	"modernc.org/quickjs"
)

func gojaNew() *goja.Runtime { return goja.New() }

func moderncNew() *quickjs.VM {
	vm, err := quickjs.NewVM()
	if err != nil {
		panic(err)
	}
	return vm
}

func bench(b *testing.B, sb Sandbox, code string, in Input) {
	b.Helper()
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := sb.Run(ctx, code, in, DefaultLimits); err != nil {
			b.Fatal(err)
		}
	}
}

// variants: fresh = new runtime per run (tenant-safe), reused = one runtime (warm).
func variants(b *testing.B) map[string]Sandbox {
	qf, _ := NewQJS()
	qr, _ := NewQJS()
	qr.Reuse = true
	mr := &Modernc{Reuse: true}
	b.Cleanup(func() { qf.Close(); qr.Close(); mr.Close() })
	return map[string]Sandbox{
		"goja/fresh":     Goja{},
		"qjs/fresh":      qf,
		"qjs/reused":     qr,
		"modernc/fresh":  &Modernc{},
		"modernc/reused": mr,
	}
}

// BenchmarkInvocation: trivial code, one item — the per-invocation overhead.
func BenchmarkInvocation(b *testing.B) {
	for name, sb := range variants(b) {
		b.Run(name, func(b *testing.B) { bench(b, sb, "return items;", items(1)) })
	}
}

func BenchmarkTransform1k(b *testing.B) {
	in := items(1_000)
	for name, sb := range variants(b) {
		b.Run(name, func(b *testing.B) { bench(b, sb, transform, in) })
	}
}

func BenchmarkTransform10k(b *testing.B) {
	in := items(10_000)
	for name, sb := range variants(b) {
		b.Run(name, func(b *testing.B) { bench(b, sb, transform, in) })
	}
}
