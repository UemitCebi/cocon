package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"cocon.xebi.io/pkg/sdk"
)

// condition evaluates the boolean parameter name for item i. Conditions are
// strict: anything but true or false is an error, so a typo such as
// {{ json.staus == "new" }} (always false) is the only silent failure mode.
func condition(in sdk.Input, name string, i int) (bool, error) {
	v, ok, err := in.Param(name, i)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, sdk.Permanent(fmt.Errorf("parameter %s is required", name))
	}
	b, isBool := v.(bool)
	if !isBool {
		return false, sdk.Permanent(fmt.Errorf("%s must be true or false, got %T %v", name, v, v))
	}
	return b, nil
}

// If routes each item to "true" or "false".
type If struct{}

func (If) Describe() sdk.Description {
	return sdk.Description{Type: "core.if", Version: 1, Mode: sdk.ModePerItem, DisplayName: "If", Category: "flow",
		Description: "Routes each item to true or false by a condition.",
		Inputs:      main, Outputs: []sdk.Port{{Name: "true"}, {Name: "false"}}, Idempotent: true,
		Params: schema(`{"type":"object","required":["condition"],"properties":{"condition":{"type":["boolean","string"]}}}`)}
}

func (If) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItemRoute(ctx, in, out, "false", func(_ context.Context, in sdk.Input, i int, _ sdk.Item) ([]string, error) {
		ok, err := condition(in, "condition", i)
		if err != nil {
			return nil, err
		}
		if ok {
			return []string{"true"}, nil
		}
		return []string{"false"}, nil
	})
}

// Filter keeps items matching a condition; the others go to "discarded".
type Filter struct{}

func (Filter) Describe() sdk.Description {
	return sdk.Description{Type: "core.filter", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Filter", Category: "flow",
		Description: "Keeps items that match a condition.",
		Inputs:      main, Outputs: []sdk.Port{{Name: "main"}, {Name: "discarded"}}, Idempotent: true,
		Params: schema(`{"type":"object","required":["condition"],"properties":{"condition":{"type":["boolean","string"]}}}`)}
}

func (Filter) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItemRoute(ctx, in, out, "discarded", func(_ context.Context, in sdk.Input, i int, _ sdk.Item) ([]string, error) {
		ok, err := condition(in, "condition", i)
		if err != nil {
			return nil, err
		}
		if ok {
			return []string{"main"}, nil
		}
		return []string{"discarded"}, nil
	})
}

// Switch routes items by rules. Each rule names its output port; items that
// match no rule go to "fallback". By default the first matching rule wins;
// with allMatching the item goes to every matching rule's port.
type Switch struct{}

// switchPort is the allowed form of a rule's output name.
var switchPort = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

const maxSwitchRules = 32

func (Switch) Describe() sdk.Description {
	return sdk.Description{Type: "core.switch", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Switch", Category: "flow",
		Description: "Routes items to outputs by rules.",
		Inputs:      main, Outputs: []sdk.Port{{Name: "fallback"}}, Idempotent: true,
		Params: schema(`{"type":"object","required":["rules"],"properties":{
			"rules":{"type":"array","maxItems":32,"items":{"type":"object","required":["output","condition"],
				"properties":{"output":{"type":"string"},"condition":{"type":["boolean","string"]}}}},
			"allMatching":{"type":"boolean","default":false}}}`)}
}

// OutputPorts implements sdk.DynamicOutputs: one port per rule, then "fallback".
func (Switch) OutputPorts(params map[string]any) ([]sdk.Port, error) {
	rules, _ := params["rules"].([]any)
	if len(rules) == 0 {
		return nil, fmt.Errorf("switch needs at least one rule")
	}
	if len(rules) > maxSwitchRules {
		return nil, fmt.Errorf("switch supports at most %d rules", maxSwitchRules)
	}
	ports := make([]sdk.Port, 0, len(rules)+1)
	seen := map[string]bool{"fallback": true, "error": true}
	for i, r := range rules {
		m, _ := r.(map[string]any)
		name, _ := m["output"].(string)
		switch {
		case !switchPort.MatchString(name):
			return nil, fmt.Errorf("rules[%d].output must match %s (expressions are not allowed here)", i, switchPort)
		case seen[name]:
			return nil, fmt.Errorf("rules[%d].output %q is used twice or reserved", i, name)
		}
		seen[name] = true
		ports = append(ports, sdk.Port{Name: name})
	}
	return append(ports, sdk.Port{Name: "fallback"}), nil
}

type switchRule struct {
	Output    string `json:"output"`
	Condition any    `json:"condition"`
}

func (Switch) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	var all bool
	if err := in.NodeParamInto("allMatching", &all); err != nil {
		return sdk.Permanent(err)
	}
	return sdk.PerItemRoute(ctx, in, out, "fallback", func(_ context.Context, in sdk.Input, i int, _ sdk.Item) ([]string, error) {
		var rules []switchRule
		if err := in.ParamInto("rules", i, &rules); err != nil {
			return nil, sdk.Permanent(err)
		}
		var ports []string
		for j, r := range rules {
			b, ok := r.Condition.(bool)
			if !ok {
				return nil, sdk.Permanent(fmt.Errorf("rules[%d].condition must be true or false, got %T %v", j, r.Condition, r.Condition))
			}
			if b && !slices.Contains(ports, r.Output) {
				ports = append(ports, r.Output)
				if !all {
					break
				}
			}
		}
		if len(ports) == 0 {
			ports = []string{"fallback"}
		}
		return ports, nil
	})
}
