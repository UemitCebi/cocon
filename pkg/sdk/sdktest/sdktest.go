// Package sdktest provides an in-memory Input/Output for unit-testing nodes.
// Like the engine, it hands nodes values in the SDK value domain: items,
// parameters and ParamFunc results are converted with sdk.Value, so a test
// that sets Params{"n": 5} sees json.Number("5"), as in production.
package sdktest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"log/slog"

	"cocon.xebi.io/pkg/sdk"
)

// Input is a configurable sdk.Input.
type Input struct {
	Ports  map[string][]sdk.Item
	Params map[string]any
	// ParamFunc, if set, is consulted before Params; use it to simulate
	// per-item expression results. NodeParam calls it with i = -1.
	ParamFunc func(name string, i int) (any, bool, error)
	Info      sdk.ExecutionInfo
	// Credentials by slot.
	Credentials map[string]sdk.Credential
	Prev        json.RawMessage
	// Resume, if set, makes the run a woken run (sdk.Resumed).
	Resume *sdk.Resume
	// Blobs is an in-memory blob store (sdk.PutBlob, sdk.OpenBlob) by
	// blob ID; it is created on the first PutBlob.
	Blobs map[string][]byte
}

// PutBlob implements sdk.Blobs in memory.
func (in *Input) PutBlob(_ context.Context, r io.Reader, meta sdk.BlobMeta) (sdk.BlobRef, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return sdk.BlobRef{}, err
	}
	sum := sha256.Sum256(b)
	id := "sha256:" + hex.EncodeToString(sum[:])
	if in.Blobs == nil {
		in.Blobs = map[string][]byte{}
	}
	in.Blobs[id] = b
	return sdk.BlobRef{ID: id, Size: int64(len(b)), MimeType: meta.MimeType, FileName: meta.FileName}, nil
}

// OpenBlob implements sdk.Blobs in memory.
func (in *Input) OpenBlob(_ context.Context, ref sdk.BlobRef) (io.ReadCloser, error) {
	b, ok := in.Blobs[ref.ID]
	if !ok {
		return nil, fmt.Errorf("sdktest: blob %s not found", ref.ID)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// Resumed implements sdk.Waker.
func (in *Input) Resumed() (sdk.Resume, bool) {
	if in.Resume == nil {
		return sdk.Resume{}, false
	}
	return *in.Resume, true
}

func (in *Input) Items(port string) iter.Seq2[int, sdk.Item] {
	return func(yield func(int, sdk.Item) bool) {
		for i, it := range in.Ports[port] {
			if v, err := sdk.Value(it.JSON); err == nil {
				it.JSON, _ = v.(map[string]any)
			}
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
			if err != nil {
				return v, ok, err
			}
			v, err = sdk.Value(v)
			return v, ok, err
		}
	}
	v, ok := in.Params[name]
	if !ok {
		return nil, false, nil
	}
	v, err := sdk.Value(v)
	return v, true, err
}

func (in *Input) ParamInto(name string, i int, dst any) error {
	v, ok, err := in.Param(name, i)
	if err != nil || !ok {
		return err
	}
	return into(v, dst)
}

func (in *Input) NodeParam(name string) (any, bool, error) { return in.Param(name, -1) }

func (in *Input) NodeParamInto(name string, dst any) error {
	return in.ParamInto(name, -1, dst)
}

func into(v, dst any) error {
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
	// Response is the last sdk.Respond call (nil if none).
	Response *sdk.Response
	// Wait is the last sdk.Suspend call (nil if none).
	Wait *sdk.Wait
	// Usage is the sum of sdk.RecordUsage calls.
	Usage sdk.Usage
}

// RecordUsage implements sdk.UsageRecorder.
func (o *Output) RecordUsage(u sdk.Usage) {
	o.Usage.InputTokens += u.InputTokens
	o.Usage.OutputTokens += u.OutputTokens
}

// Suspend implements sdk.Suspender.
func (o *Output) Suspend(w sdk.Wait) { o.Wait = &w }

func (o *Output) Emit(port string, it sdk.Item) {
	if o.Ports == nil {
		o.Ports = map[string][]sdk.Item{}
	}
	o.Ports[port] = append(o.Ports[port], it)
}
func (o *Output) SetState(s json.RawMessage) { o.State = s }
func (o *Output) LoopDone()                  { o.Done = true }

// Respond implements sdk.Responder.
func (o *Output) Respond(r sdk.Response) { o.Response = &r }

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
