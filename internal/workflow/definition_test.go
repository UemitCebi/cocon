package workflow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"cocon.xebi.io/internal/workflow"
)

const sample = `{
  "schemaVersion":2,
  "name": "Sync leads",
  "nodes": [
    {"id": "t", "type": "core.manualTrigger@1", "name": "Start", "settings": {}},
    {"id": "h", "type": "http.request@1", "name": "Fetch",
     "params": {"url": "https://example.com", "id": 9007199254740993},
     "settings": {"retry": {"maxAttempts": 3}}}
  ],
  "connections": [{"from": "t", "fromPort": "main", "to": "h", "toPort": "main"}],
  "settings": {"timezone": "Europe/Berlin"}
}`

func TestParse(t *testing.T) {
	def, err := workflow.Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if def.Name != "Sync leads" || len(def.Nodes) != 2 || len(def.Connections) != 1 {
		t.Fatalf("unexpected definition: %+v", def)
	}
	// 2^53+1 must survive exactly (no float64 rounding).
	if got := def.Nodes[1].Params["id"].(json.Number).String(); got != "9007199254740993" {
		t.Errorf("large integer changed: %s", got)
	}
}

func TestParseRejects(t *testing.T) {
	tests := map[string]string{
		"unknown field":   `{"schemaVersion":2,"name":"x","nodes":[],"connections":[],"settings":{},"bogus":1}`,
		"future schema":   `{"schemaVersion":3,"name":"x","nodes":[],"connections":[],"settings":{}}`,
		"trailing data":   `{"schemaVersion":2,"name":"x","nodes":[],"connections":[],"settings":{}} {}`,
		"not json":        `nope`,
		"wrong type":      `{"schemaVersion":"1"}`,
		"no schema":       `{"name":"x","nodes":[],"connections":[],"settings":{}}`,
		"unknown setting": `{"schemaVersion":2,"name":"x","nodes":[{"id":"a","type":"x.y@1","name":"a","settings":{"retries":1}}],"connections":[],"settings":{}}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := workflow.Parse([]byte(in)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestVersionIDIsContentAddressed(t *testing.T) {
	a, _ := workflow.Parse([]byte(sample))
	// Same content, different whitespace and key order.
	reordered := strings.NewReplacer(`"id": "t", "type": "core.manualTrigger@1"`, `"type": "core.manualTrigger@1", "id": "t"`, "\n", "").Replace(sample)
	b, err := workflow.Parse([]byte(reordered))
	if err != nil {
		t.Fatal(err)
	}
	idA, _ := a.VersionID()
	idB, _ := b.VersionID()
	if idA != idB {
		t.Errorf("same content, different IDs: %s vs %s", idA, idB)
	}
	if !strings.HasPrefix(idA, "sha256:") || len(idA) != len("sha256:")+64 {
		t.Errorf("unexpected ID format %q", idA)
	}

	b.Nodes[1].Params["url"] = "https://example.org"
	if idC, _ := b.VersionID(); idC == idA {
		t.Error("changed content must change the version ID")
	}
}

func TestCanonicalRoundTrip(t *testing.T) {
	a, _ := workflow.Parse([]byte(sample))
	canon, err := a.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	b, err := workflow.Parse(canon)
	if err != nil {
		t.Fatalf("canonical form must parse: %v", err)
	}
	canon2, _ := b.Canonical()
	if string(canon) != string(canon2) {
		t.Errorf("canonical encoding not stable:\n%s\n%s", canon, canon2)
	}
}

func TestParseTypeRef(t *testing.T) {
	for in, ok := range map[string]bool{
		"http.request@1": true, "core.manualTrigger@12": true, "acme.crm.contacts@3": true,
		"http@1": false, "http.request": false, "http.request@0": false, "Http.request@1": false, "http.request@v1": false,
	} {
		ref, err := workflow.ParseTypeRef(in)
		if (err == nil) != ok {
			t.Errorf("ParseTypeRef(%q) err=%v, want ok=%v", in, err, ok)
		}
		if ok && ref.String() != in {
			t.Errorf("round trip %q -> %q", in, ref)
		}
	}
}
