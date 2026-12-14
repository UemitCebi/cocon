package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func resolved(t *testing.T, raw []byte) *jsonschema.Resolved {
	t.Helper()
	rs, err := mustSchema(raw).Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// guideExamples returns the JSON blocks of the authoring guide: the
// pairs of a definition and its fixture.
func guideExamples(t *testing.T) []map[string]any {
	t.Helper()
	var blocks []map[string]any
	for _, part := range strings.Split(authoringGuide, "```json\n")[1:] {
		var m map[string]any
		if err := json.Unmarshal([]byte(part[:strings.Index(part, "```")]), &m); err != nil {
			t.Fatalf("guide example: %v", err)
		}
		blocks = append(blocks, m)
	}
	if len(blocks) != 4 {
		t.Fatalf("guide has %d JSON examples, want 4", len(blocks))
	}
	return blocks
}

// TestSchemas: the schemas accept every real workflow and the guide's
// examples, and catch the mistakes agents made before they existed.
func TestSchemas(t *testing.T) {
	defs, fixtures := resolved(t, definitionSchemaJSON), resolved(t, fixtureSchemaJSON)
	examples := guideExamples(t)
	for i := 0; i < len(examples); i += 2 {
		if err := defs.Validate(examples[i]); err != nil {
			t.Errorf("guide definition %d: %v", i, err)
		}
		if err := fixtures.Validate(examples[i+1]); err != nil {
			t.Errorf("guide fixture %d: %v", i+1, err)
		}
	}
	files, _ := filepath.Glob("../engine/runner/testdata/golden/*.workflow.json")
	files = append(files, "../../examples/vat.json", "../../examples/github-sync/workflows/github/issues.json")
	for _, f := range files {
		var m map[string]any
		raw, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if err := defs.Validate(m); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	fixtureFiles, _ := filepath.Glob("../../examples/*/tests/*/*/*.json")
	for _, f := range fixtureFiles {
		var m map[string]any
		raw, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if err := fixtures.Validate(m); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if len(fixtureFiles) == 0 {
		t.Error("no example fixtures")
	}
	if len(files) < 5 {
		t.Errorf("only %d workflow files", len(files))
	}

	bad := []string{
		`{"name":"x","nodes":[],"connections":[]}`,                                                     // no schemaVersion
		`{"schemaVersion":2,"name":"x","nodes":[],"connections":[{"from":"a","to":"b"}]}`,              // ports
		`{"schemaVersion":2,"name":"x","nodes":[{"id":"a","name":"A","type":"Set"}],"connections":[]}`, // type
	}
	for _, b := range bad {
		var m map[string]any
		_ = json.Unmarshal([]byte(b), &m)
		if defs.Validate(m) == nil {
			t.Errorf("accepted %s", b)
		}
	}
	for _, b := range []string{
		`{"input":{}}`, // no expect
		`{"expect":{"nodes":{"n":{"main":{"items":{"a":1}}}}}}`, // items not an array
		`{"expect":{"nodes":{"n":{"ran":"yes"}}}}`,
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(b), &m)
		if fixtures.Validate(m) == nil {
			t.Errorf("accepted fixture %s", b)
		}
	}

	// The schemas land at the right places of the tool inputs.
	s := inputSchema[testsIn](map[string][]byte{"workflows[].definition": definitionSchemaJSON, "fixtures[].fixture": fixtureSchemaJSON})
	if s.Properties["workflows"].Items.Properties["definition"].Properties["schemaVersion"] == nil ||
		s.Properties["fixtures"].Items.Properties["fixture"].Properties["expect"] == nil {
		t.Error("schemas not placed")
	}
}
