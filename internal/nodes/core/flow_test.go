package core_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/UemitCebi/cocon/internal/nodes/core"
	"github.com/UemitCebi/cocon/pkg/sdk"
	"github.com/UemitCebi/cocon/pkg/sdk/sdktest"
)

// byAge simulates the expression {{ json.age >= 18 }} per item.
func byAge(items []sdk.Item) func(string, int) (any, bool, error) {
	return func(name string, i int) (any, bool, error) {
		if name != "condition" {
			return nil, false, nil
		}
		age, ok := items[i].JSON["age"].(float64)
		if !ok {
			return "not a number", true, nil
		}
		return age >= 18, true, nil
	}
}

func TestIfAndFilter(t *testing.T) {
	items := sdktest.Items(obj{"age": 30.0}, obj{"age": 10.0}, obj{"age": 18.0})
	cases := []struct {
		node    sdk.Node
		yes, no string
	}{{core.If{}, "true", "false"}, {core.Filter{}, "main", "discarded"}}
	for _, c := range cases {
		out, err := sdktest.Run(context.Background(), c.node, &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, ParamFunc: byAge(items)})
		if err != nil {
			t.Fatal(err)
		}
		if got := jsons(out.Ports[c.yes]); !reflect.DeepEqual(got, []obj{{"age": 30.0}, {"age": 18.0}}) {
			t.Errorf("%T %s: %v", c.node, c.yes, got)
		}
		if got := out.Ports[c.no]; len(got) != 1 || got[0].Lineage[0].Index != 1 {
			t.Errorf("%T %s: %v (lineage must point at input item 1)", c.node, c.no, got)
		}
	}
}

func TestIfRejectsNonBoolean(t *testing.T) {
	items := sdktest.Items(obj{"age": "x"})
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, ParamFunc: byAge(items)}
	_, err := sdktest.Run(context.Background(), core.If{}, in)
	if err == nil || !strings.Contains(err.Error(), "must be true or false") || sdk.IsRetryable(err) {
		t.Fatalf("got %v", err)
	}
	// onError continue: the item becomes an error item on "false".
	in.Info.OnError = "continue"
	out, err := sdktest.Run(context.Background(), core.If{}, in)
	if err != nil || len(out.Ports["false"]) != 1 || out.Ports["false"][0].JSON["error"] == nil {
		t.Fatalf("got %v %v", out.Ports, err)
	}
}

func TestSwitch(t *testing.T) {
	items := sdktest.Items(obj{"n": 1.0}, obj{"n": 5.0}, obj{"n": 50.0})
	// Simulates rules small: n < 10, odd: n is odd.
	rules := func(name string, i int) (any, bool, error) {
		if name != "rules" {
			return nil, false, nil
		}
		n := items[i].JSON["n"].(float64)
		return []any{obj{"output": "small", "condition": n < 10}, obj{"output": "odd", "condition": int(n)%2 == 1}}, true, nil
	}
	run := func(all bool) *sdktest.Output {
		out, err := sdktest.Run(context.Background(), core.Switch{}, &sdktest.Input{
			Ports: map[string][]sdk.Item{"main": items}, Params: obj{"allMatching": all}, ParamFunc: rules})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := run(false)
	if len(first.Ports["small"]) != 2 || len(first.Ports["odd"]) != 0 || len(first.Ports["fallback"]) != 1 {
		t.Errorf("first match: %v", first.Ports)
	}
	all := run(true)
	if len(all.Ports["small"]) != 2 || len(all.Ports["odd"]) != 2 || len(all.Ports["fallback"]) != 1 {
		t.Errorf("all matching: %v", all.Ports)
	}
}

func TestSwitchOutputPorts(t *testing.T) {
	ports, err := core.Switch{}.OutputPorts(obj{"rules": []any{obj{"output": "a"}, obj{"output": "b"}}})
	if err != nil || len(ports) != 3 || ports[2].Name != "fallback" {
		t.Fatalf("got %v %v", ports, err)
	}
	for _, bad := range []obj{
		{},
		{"rules": []any{obj{"output": "fallback"}}},
		{"rules": []any{obj{"output": "a"}, obj{"output": "a"}}},
		{"rules": []any{obj{"output": "{{ json.x }}"}}},
	} {
		if _, err := (core.Switch{}).OutputPorts(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

var _ sdk.DynamicOutputs = core.Switch{}
