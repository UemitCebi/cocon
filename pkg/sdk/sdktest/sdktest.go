// Package sdktest provides an in-memory Input/Output for unit-testing nodes.
package sdktest

import (
	"context"
	"encoding/json"
	"iter"
	"log/slog"

	"github.com/UemitCebi/cocon/pkg/sdk"
)

// Input is a configurable sdk.Input.
type Input struct {
	Ports  map[string][]sdk.Item
	Params map[string]any
	// ParamFunc, if set, is consulted before Params; use it to simulate
	// per-item expression results.
	ParamFunc func(name string, i int) (any, bool, error)
	Info      sdk.ExecutionInfo
	// Credentials by slot.
	Credentials map[string]sdk.Credential
	Prev        json.RawMessage
}

func (in *Input) Items(port string) iter.Seq2[int, sdk.Item] {
	return func(yield func(int, sdk.Item) bool) {
		for i, it := range in.Ports[port] {
			if !yield(i, it) {
				return
			}
		}
	}
}

func (in *Input) Count(port string) int { return len(in.Ports[port]) }

func (in *Input) Param(name string, i int) (any, bool, error) {
	if in.ParamFunc != nil {
		if v, ok, err := in.ParamFunc(name, i); ok || err != nil {
			return v, ok, err
		}
	}
	v, ok := in.Params[name]
	return v, ok, nil
}

func (in *Input) ParamInto(name string, i int, dst any) error {
	v, ok, err := in.Param(name, i)
	if err != nil || !ok {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return sdk.DecodeJSON(b, dst)
}

func (in *Input) Execution() sdk.ExecutionInfo { return in.Info }
func (in *Input) State() json.RawMessage       { return in.Prev }
func (in *Input) Credential(slot string) (sdk.Credential, error) {
	c, ok := in.Credentials[slot]
	if !ok {
		return sdk.Credential{}, sdk.ErrNoCredential
	}
	return c, nil
}

func (in *Input) Logger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// Output records everything a node emits.
type Output struct {
	Ports map[string][]sdk.Item
	State json.RawMessage
	Done  bool // LoopDone was called
}

func (o *Output) Emit(port string, it sdk.Item) {
	if o.Ports == nil {
		o.Ports = map[string][]sdk.Item{}
	}
	o.Ports[port] = append(o.Ports[port], it)
}
func (o *Output) SetState(s json.RawMessage) { o.State = s }
func (o *Output) LoopDone()                  { o.Done = true }

// Run executes a node against in and returns what it emitted.
func Run(ctx context.Context, n sdk.Node, in *Input) (*Output, error) {
	out := &Output{}
	err := n.Execute(ctx, in, out)
	return out, err
}

// Items builds items from JSON objects.
func Items(objs ...map[string]any) []sdk.Item {
	out := make([]sdk.Item, len(objs))
	for i, o := range objs {
		out[i] = sdk.Item{JSON: o}
	}
	return out
}
