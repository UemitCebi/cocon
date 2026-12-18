package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

func jsons(items []sdk.Item) []obj {
	out := make([]obj, len(items))
	for i, it := range items {
		out[i] = it.JSON
	}
	return out
}

// sameJSON compares by JSON encoding: nodes see numbers as json.Number
// (the SDK value domain), tests write them as Go literals.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func TestAllRegister(t *testing.T) {
	r := registry.New().Register(core.All()...)
	if got := len(r.Descriptions()); got != len(core.All()) {
		t.Fatalf("registered %d types", got)
	}
}

func TestSet(t *testing.T) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{"a": 1.0}, obj{"a": 2.0})},
		Params: obj{"fields": obj{"b": "x"}}}
	out, err := sdktest.Run(context.Background(), core.Set{}, in)
	if err != nil {
		t.Fatal(err)
	}
	want := []obj{{"a": 1.0, "b": "x"}, {"a": 2.0, "b": "x"}}
	if !sameJSON(jsons(out.Ports["main"]), want) {
		t.Errorf("got %v", jsons(out.Ports["main"]))
	}
	if l := out.Ports["main"][1].Lineage; len(l) != 1 || l[0].Index != 1 {
		t.Errorf("lineage %v", l)
	}

	in.Params["keepOtherFields"] = false
	out, _ = sdktest.Run(context.Background(), core.Set{}, in)
	if !sameJSON(jsons(out.Ports["main"]), []obj{{"b": "x"}, {"b": "x"}}) {
		t.Errorf("keepOtherFields=false: %v", jsons(out.Ports["main"]))
	}
}

func TestMergeAppendsInOrder(t *testing.T) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{
		"input2": sdktest.Items(obj{"n": 3.0}), "input1": sdktest.Items(obj{"n": 1.0}, obj{"n": 2.0})}}
	out, _ := sdktest.Run(context.Background(), core.Merge{}, in)
	if !sameJSON(jsons(out.Ports["main"]), []obj{{"n": 1.0}, {"n": 2.0}, {"n": 3.0}}) {
		t.Errorf("got %v", jsons(out.Ports["main"]))
	}
	if l := out.Ports["main"][2].Lineage[0]; l.Port != "input2" || l.Index != 0 {
		t.Errorf("lineage %v", l)
	}
}

func TestSplitOutAndAggregate(t *testing.T) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{"tags": []any{"a", obj{"id": 1.0}}})},
		Params: obj{"field": "tags"}}
	out, err := sdktest.Run(context.Background(), core.SplitOut{}, in)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(jsons(out.Ports["main"]), []obj{{"tags": "a"}, {"id": 1.0}}) {
		t.Errorf("split: %v", jsons(out.Ports["main"]))
	}
	agg, _ := sdktest.Run(context.Background(), core.Aggregate{}, &sdktest.Input{Ports: map[string][]sdk.Item{"main": out.Ports["main"]}})
	if !sameJSON(jsons(agg.Ports["main"]), []obj{{"items": []any{obj{"tags": "a"}, obj{"id": 1.0}}}}) {
		t.Errorf("aggregate: %v", jsons(agg.Ports["main"]))
	}

	in.Ports["main"] = sdktest.Items(obj{"tags": "notarray"})
	if _, err := sdktest.Run(context.Background(), core.SplitOut{}, in); err == nil || sdk.IsRetryable(err) {
		t.Errorf("non-array must be a permanent error, got %v", err)
	}
}

func TestSplitOutBinary(t *testing.T) {
	csv := sdk.BlobRef{ID: "sha256:" + strings.Repeat("a", 64), Size: 3, FileName: "a.csv"}
	pdf := sdk.BlobRef{ID: "sha256:" + strings.Repeat("b", 64), Size: 9, FileName: "b.pdf"}
	mail := sdk.Item{JSON: obj{"attachments": []any{obj{"field": "attachment0"}, obj{"field": "attachment1"}}},
		Binary: map[string]sdk.BlobRef{"attachment0": csv, "attachment1": pdf}}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": {mail}}, Params: obj{"field": "attachments"}}
	out, err := sdktest.Run(context.Background(), core.SplitOut{}, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range out.Ports["main"] {
		if len(it.Binary) != 2 || it.Binary["attachment1"] != pdf {
			t.Errorf("by default items keep all binary data: %v", it.Binary)
		}
	}

	in.Params["binaryFromField"] = "field"
	out, err = sdktest.Run(context.Background(), core.SplitOut{}, in)
	if err != nil {
		t.Fatal(err)
	}
	got := out.Ports["main"]
	if len(got) != 2 || len(got[0].Binary) != 1 || got[0].Binary["data"] != csv || got[1].Binary["data"] != pdf {
		t.Errorf("binaryFromField: %v", got)
	}

	in.Ports["main"] = []sdk.Item{{JSON: obj{"attachments": []any{obj{"field": "attachment7"}}}, Binary: mail.Binary}}
	if _, err := sdktest.Run(context.Background(), core.SplitOut{}, in); err == nil || sdk.IsRetryable(err) ||
		!strings.Contains(err.Error(), `attachments[0].field: the item has no binary data "attachment7"`) {
		t.Errorf("unknown binary name: %v", err)
	}
}

func TestPerItemOnError(t *testing.T) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{"tags": []any{1.0}}, obj{"tags": "bad"})},
		Params: obj{"field": "tags"}, Info: sdk.ExecutionInfo{OnError: "errorOutput"}}
	out, err := sdktest.Run(context.Background(), core.SplitOut{}, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Ports["main"]) != 1 || len(out.Ports["error"]) != 1 || out.Ports["error"][0].Lineage[0].Index != 1 {
		t.Fatalf("main=%v error=%v", out.Ports["main"], out.Ports["error"])
	}
	in.Info.OnError = "continue"
	out, _ = sdktest.Run(context.Background(), core.SplitOut{}, in)
	if len(out.Ports["main"]) != 2 || out.Ports["main"][1].JSON["error"] == nil {
		t.Fatalf("continue: %v", out.Ports["main"])
	}
}

func TestLoopIterations(t *testing.T) {
	ctx := context.Background()
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{"n": 1.0}, obj{"n": 2.0}, obj{"n": 3.0})},
		Params: obj{"batchSize": 2}, Info: sdk.ExecutionInfo{Iteration: 1}}
	out, err := sdktest.Run(ctx, core.Loop{}, in)
	if err != nil || len(out.Ports["loop"]) != 2 || out.Done {
		t.Fatalf("iteration 1: %v %v", out, err)
	}
	// Iteration 2: body sent one item back.
	in2 := &sdktest.Input{Ports: map[string][]sdk.Item{"continue": sdktest.Items(obj{"r": "a"})},
		Params: obj{"batchSize": 2}, Info: sdk.ExecutionInfo{Iteration: 2}, Prev: out.State}
	out2, _ := sdktest.Run(ctx, core.Loop{}, in2)
	if len(out2.Ports["loop"]) != 1 || out2.Done {
		t.Fatalf("iteration 2: %v", out2.Ports)
	}
	in3 := &sdktest.Input{Ports: map[string][]sdk.Item{"continue": sdktest.Items(obj{"r": "b"})},
		Params: obj{"batchSize": 2}, Info: sdk.ExecutionInfo{Iteration: 3}, Prev: out2.State}
	out3, _ := sdktest.Run(ctx, core.Loop{}, in3)
	if !out3.Done || !sameJSON(jsons(out3.Ports["done"]), []obj{{"r": "a"}, {"r": "b"}}) {
		t.Fatalf("iteration 3: done=%v %v", out3.Done, out3.Ports)
	}

	in.Params["maxIterations"] = 1
	in.Info.Iteration = 2
	in.Prev = out.State
	if _, err := sdktest.Run(ctx, core.Loop{}, in); err == nil {
		t.Error("maxIterations must be enforced")
	}
}

func TestStopAndErrorAndWait(t *testing.T) {
	_, err := sdktest.Run(context.Background(), core.StopAndError{}, &sdktest.Input{Params: obj{"message": "nope"}})
	if err == nil || err.Error() != "nope" || sdk.IsRetryable(err) {
		t.Errorf("got %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = sdktest.Run(ctx, core.Wait{}, &sdktest.Input{Params: obj{"seconds": 3}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an in-process wait must stop on context, got %v", err)
	}
	if _, err := sdktest.Run(context.Background(), core.Wait{}, &sdktest.Input{Params: obj{"seconds": 40_000_000}}); err == nil {
		t.Error("more than a year must be rejected")
	}
}

func TestDurableWait(t *testing.T) {
	ctx := context.Background()
	items := map[string][]sdk.Item{"main": sdktest.Items(obj{"id": 1}, obj{"id": 2})}
	run := func(params obj, resume *sdk.Resume) (*sdktest.Output, error) {
		return sdktest.Run(ctx, core.Wait{}, &sdktest.Input{Ports: items, Params: params, Resume: resume})
	}

	// Long durations and points in time suspend; nothing is emitted.
	out, err := run(obj{"seconds": 3600}, nil)
	if err != nil || out.Wait == nil || out.Wait.Resumable || time.Until(out.Wait.Until) < 59*time.Minute || len(out.Ports) != 0 {
		t.Fatalf("duration: %v %+v", err, out)
	}
	at := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	out, err = run(obj{"mode": "until", "until": at.Format(time.RFC3339)}, nil)
	if err != nil || out.Wait == nil || !out.Wait.Until.Equal(at) {
		t.Fatalf("until: %v %+v", err, out.Wait)
	}
	// A time in the past passes at once; short waits happen in-process.
	out, err = run(obj{"mode": "until", "until": "2020-01-01T00:00:00Z"}, nil)
	if err != nil || out.Wait != nil || len(out.Ports["main"]) != 2 {
		t.Fatalf("past: %v %+v", err, out)
	}
	if _, err := run(obj{"mode": "until", "until": "tomorrow"}, nil); err == nil {
		t.Error("bad until must fail")
	}
	// Woken by the timer: the items pass.
	out, err = run(obj{"seconds": 3600}, &sdk.Resume{Reason: sdk.WakeTimer})
	if err != nil || out.Wait != nil || len(out.Ports["main"]) != 2 {
		t.Fatalf("timer: %v %+v", err, out)
	}

	// Resume mode: resumable, with or without timeout.
	out, err = run(obj{"mode": "resume"}, nil)
	if err != nil || out.Wait == nil || !out.Wait.Resumable || !out.Wait.Until.IsZero() {
		t.Fatalf("resume: %v %+v", err, out.Wait)
	}
	out, err = run(obj{"mode": "resume", "timeout": "2h"}, nil)
	if err != nil || out.Wait == nil || time.Until(out.Wait.Until) < 119*time.Minute {
		t.Fatalf("resume timeout: %v %+v", err, out.Wait)
	}
	if _, err := run(obj{"mode": "resume", "timeout": "soon"}, nil); err == nil {
		t.Error("bad timeout must fail")
	}
	at = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	out, err = run(obj{"mode": "resume"}, &sdk.Resume{Reason: sdk.WakeResumed, Data: json.RawMessage(`{"ok":true}`), By: "u1", At: at})
	got := out.Ports["main"]
	if err != nil || len(got) != 1 || len(got[0].Lineage) != 2 || got[0].JSON["by"] != "u1" || got[0].JSON["reason"] != "resumed" ||
		got[0].JSON["at"] != "2026-05-01T12:00:00Z" || got[0].JSON["data"].(map[string]any)["ok"] != true {
		t.Fatalf("resumed: %v %+v", err, got)
	}
	out, _ = run(obj{"mode": "resume"}, &sdk.Resume{Reason: sdk.WakeTimeout, At: at})
	if got := out.Ports["main"]; len(got) != 1 || got[0].JSON["reason"] != "timeout" || got[0].JSON["data"] != nil {
		t.Errorf("timeout: %+v", got)
	}
}

func TestApproval(t *testing.T) {
	ctx := context.Background()
	items := map[string][]sdk.Item{"main": sdktest.Items(obj{"id": 1})}
	run := func(resume *sdk.Resume) *sdktest.Output {
		t.Helper()
		out, err := sdktest.Run(ctx, core.Approval{}, &sdktest.Input{Ports: items, Params: obj{"timeout": "24h"}, Resume: resume})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := run(nil); out.Wait == nil || !out.Wait.Resumable || time.Until(out.Wait.Until) < 23*time.Hour {
		t.Fatalf("first run must suspend: %+v", out.Wait)
	}
	for name, tt := range map[string]struct {
		resume sdk.Resume
		port   string
	}{
		"approved":    {sdk.Resume{Reason: sdk.WakeResumed, Data: json.RawMessage(`{"approved":true,"comment":"ok"}`), By: "u1"}, "approved"},
		"rejected":    {sdk.Resume{Reason: sdk.WakeResumed, Data: json.RawMessage(`{"approved":false}`)}, "rejected"},
		"string true": {sdk.Resume{Reason: sdk.WakeResumed, Data: json.RawMessage(`{"approved":"true"}`)}, "rejected"},
		"not object":  {sdk.Resume{Reason: sdk.WakeResumed, Data: json.RawMessage(`true`)}, "rejected"},
		"timed out":   {sdk.Resume{Reason: sdk.WakeTimeout}, "rejected"},
	} {
		out := run(&tt.resume)
		got := out.Ports[tt.port]
		if len(got) != 1 || len(out.Ports) != 1 || got[0].JSON["approved"] != (tt.port == "approved") {
			t.Errorf("%s: %+v", name, out.Ports)
		}
		if name == "approved" && (got[0].JSON["comment"] != "ok" || got[0].JSON["by"] != "u1") {
			t.Errorf("approved item: %+v", got[0].JSON)
		}
		if name == "timed out" && got[0].JSON["timedOut"] != true {
			t.Errorf("timeout item: %+v", got[0].JSON)
		}
	}
}

func TestErrorsClassification(t *testing.T) {
	if !sdk.IsRetryable(sdk.Retryable(errors.New("x"))) || sdk.IsRetryable(sdk.Permanent(errors.New("x"))) || sdk.IsRetryable(errors.New("plain")) {
		t.Error("classification wrong")
	}
}

// TestExecuteWorkflowNeedsRunner: outside the cocon runner the node fails
// clearly instead of silently doing nothing.
func TestExecuteWorkflowNeedsRunner(t *testing.T) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{"a": 1.0})},
		Params: map[string]any{"workflowId": "0193b0c4-1c2d-7e3f-8a9b-0c1d2e3f4a5b"}}
	if _, err := sdktest.Run(context.Background(), core.ExecuteWorkflow{}, in); !errors.Is(err, sdk.ErrUnsupported) {
		t.Errorf("err = %v", err)
	}
}
