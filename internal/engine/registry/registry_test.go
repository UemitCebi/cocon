package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// TestParamSchemasAreEnforcedOnSave: params are checked against the node
// type's schema when a workflow is compiled; expressions pass (ADR 0022).
func TestParamSchemasAreEnforcedOnSave(t *testing.T) {
	reg := registry.New().Register(core.All()...)
	compile := func(waitParams string) error {
		def, err := workflow.Parse([]byte(`{"schemaVersion":2,"name":"w","settings":{},"nodes":[
			{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},
			{"id":"w","name":"w","type":"core.wait@1","params":` + waitParams + `,"settings":{}}],
			"connections":[{"from":"t","fromPort":"main","to":"w","toPort":"main"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = graph.Compile(def, reg)
		return err
	}
	if err := compile(`{"seconds":5}`); err != nil {
		t.Fatal(err)
	}
	if err := compile(`{"seconds":"{{ vars.delay }}"}`); err != nil {
		t.Fatalf("expressions must pass at save time: %v", err)
	}
	err := compile(`{"seconds":40000000}`)
	var ve *workflow.ValidationError
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), "nodes[1].params.seconds") || !strings.Contains(err.Error(), "must be at most 31622400") {
		t.Fatalf("got %v", err)
	}
	if err := compile(`{"seconds":"soon"}`); err == nil || !strings.Contains(err.Error(), "must be number") {
		t.Fatalf("got %v", err)
	}
}

type badSchema struct{}

func (badSchema) Describe() sdk.Description {
	return sdk.Description{Type: "test.bad", Version: 1, Params: json.RawMessage(`{"properties":{"a":{"oneOf":[]}}}`)}
}
func (badSchema) Execute(context.Context, sdk.Input, sdk.Output) error { return nil }

func TestUnsupportedSchemaPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), `"oneOf" is not supported`) {
			t.Fatalf("recovered %v", r)
		}
	}()
	registry.New().Register(badSchema{})
}
