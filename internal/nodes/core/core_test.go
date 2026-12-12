package core_test

import (
	"context"
	"encoding/json"
	"errors"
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
	_, err = sdktest.Run(ctx, core.Wait{}, &sdktest.Input{Params: obj{"seconds": 30}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("wait must stop on context, got %v", err)
	}
	if _, err := sdktest.Run(context.Background(), core.Wait{}, &sdktest.Input{Params: obj{"seconds": 61}}); err == nil {
		t.Error("more than 60s must be rejected")
	}
}

func TestErrorsClassification(t *testing.T) {
	if !sdk.IsRetryable(sdk.Retryable(errors.New("x"))) || sdk.IsRetryable(sdk.Permanent(errors.New("x"))) || sdk.IsRetryable(errors.New("plain")) {
		t.Error("classification wrong")
	}
}
