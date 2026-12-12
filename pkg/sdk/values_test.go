package sdk_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"cocon.xebi.io/pkg/sdk"
)

func TestValue(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	got, err := sdk.Value(map[string]any{"i": 5, "i64": int64(9007199254740993), "f": 1.5, "t": when, "l": []any{1, "x", nil}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"i": json.Number("5"), "i64": json.Number("9007199254740993"), "f": json.Number("1.5"),
		"t": "2026-01-02T03:04:05Z", "l": []any{json.Number("1"), "x", nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
	if _, err := sdk.Value(map[string]any{"x": 1.0 / zero()}); err == nil {
		t.Error("+Inf must have no JSON form")
	}
	for v, want := range map[any]int64{json.Number("42"): 42, json.Number("1e3"): 1000, 7: 7, 2.0: 2} {
		if got, ok := sdk.Int64(v); !ok || got != want {
			t.Errorf("Int64(%v) = %d %v", v, got, ok)
		}
	}
	for _, v := range []any{json.Number("1.5"), "3", 2.5, nil} {
		if _, ok := sdk.Int64(v); ok {
			t.Errorf("Int64(%v) must fail", v)
		}
	}
	if f, ok := sdk.Float64(json.Number("0.25")); !ok || f != 0.25 {
		t.Errorf("Float64 = %v %v", f, ok)
	}
}

func zero() float64 { return 0 }

func TestErrorItems(t *testing.T) {
	err := sdk.WithCode(sdk.Retryable(errors.New("503")), "http_503")
	it := sdk.ErrorItem(err, 2, sdk.Item{JSON: map[string]any{"id": json.Number("7")}})
	b, _ := json.Marshal(it)
	if want := `{"json":{"error":{"code":"http_503","itemIndex":2,"message":"503","retryable":true},"json":{"id":7}},"lineage":[{"port":"main","index":2}]}`; string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if !sdk.IsRetryable(err) || sdk.ErrorCode(errors.New("x")) != "error" {
		t.Error("classification or default code lost")
	}
	run, _ := json.Marshal(sdk.RunErrorItem(errors.New("down")))
	if want := `{"json":{"error":{"code":"error","message":"down","retryable":false}}}`; string(run) != want {
		t.Errorf("got %s", run)
	}
}
