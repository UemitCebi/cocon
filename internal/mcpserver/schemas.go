package mcpserver

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// The input schemas of workflow definitions and fixtures. The inferred
// schema of a free-form object says nothing; agents had to learn the
// formats from validation errors. The server still validates strictly;
// these schemas describe the format and stay lenient about extra fields.
var (
	//go:embed schemas/definition.json
	definitionSchemaJSON []byte
	//go:embed schemas/fixture.json
	fixtureSchemaJSON []byte
	//go:embed guide.md
	authoringGuide string
)

func mustSchema(raw []byte) *jsonschema.Schema {
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		panic(fmt.Sprintf("mcpserver: embedded schema: %v", err))
	}
	return &s
}

// inputSchema infers In's schema and replaces the properties at the given
// dot paths ("workflows[].definition") with the embedded schemas.
func inputSchema[In any](replace map[string][]byte) *jsonschema.Schema {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: input schema: %v", err))
	}
	for path, raw := range replace {
		at := s
		parts := strings.Split(path, ".")
		for _, p := range parts[:len(parts)-1] {
			at = step(at, p)
		}
		last := parts[len(parts)-1]
		repl := mustSchema(raw)
		if old := at.Properties[last]; old == nil {
			panic("mcpserver: no property " + path)
		} else if old.Description != "" && repl.Description == "" {
			repl.Description = old.Description
		}
		at.Properties[last] = repl
	}
	return s
}

// step descends into a property; "name[]" descends into its items.
func step(s *jsonschema.Schema, p string) *jsonschema.Schema {
	p, array := strings.CutSuffix(p, "[]")
	next := s.Properties[p]
	if next == nil {
		panic("mcpserver: no property " + p)
	}
	if array {
		next = next.Items
	}
	if next == nil {
		panic("mcpserver: no items in " + p)
	}
	return next
}
