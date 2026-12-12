package runner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

var update = flag.Bool("update", false, "rewrite testdata/golden/*.golden.json from the current results")

// goldenRun is what a golden file records about an execution: its status and,
// per node run (node ID, plus "@scope" inside loops), the status, error
// message, output items and inferred schema per port.
type goldenRun struct {
	Status string                `json:"status"`
	Nodes  map[string]goldenNode `json:"nodes"`
}

type goldenNode struct {
	Status  string                     `json:"status"`
	Error   string                     `json:"error,omitempty"`
	Outputs map[string]json.RawMessage `json:"outputs,omitempty"`
	Schemas map[string]json.RawMessage `json:"schemas,omitempty"`
}

// TestGolden runs every testdata/golden/<name>.workflow.json with
// <name>.input.json and compares the result with <name>.golden.json
// (ENGINE.md §11). Regenerate after an intended change with
// `go test ./internal/engine/runner -run TestGolden -update` and review the diff.
func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/golden/*.workflow.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden workflows: %v", err)
	}
	st := storetest.Setup(t)
	e := newEnv(t, st, 2, runner.WorkerConfig{PollInterval: 100 * time.Millisecond})
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".workflow.json")
		t.Run(name, func(t *testing.T) {
			def, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			input, err := os.ReadFile(filepath.Join("testdata/golden", name+".input.json"))
			if err != nil {
				t.Fatal(err)
			}
			e := *e // report helper failures to this subtest
			e.t = t
			w, v := e.deploy(string(def))
			id := e.start(w, v, string(input))
			ex := e.wait(id)

			got := goldenRun{Status: ex.Status, Nodes: map[string]goldenNode{}}
			runs, err := st.NodeRuns(context.Background(), e.tenant, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range runs {
				key := r.NodeID
				if r.Scope != "" {
					key += "@" + r.Scope
				}
				n := goldenNode{Status: r.Status, Outputs: map[string]json.RawMessage{}}
				var e1 struct{ Message string }
				if len(r.Error) > 0 && json.Unmarshal(r.Error, &e1) == nil {
					n.Error = e1.Message
				}
				for port, count := range r.ItemCounts {
					if count == 0 {
						continue
					}
					raw, err := st.LoadOutputItems(context.Background(), e.tenant, id, store.InputRef{FromNode: r.NodeID, FromScope: r.Scope, FromPort: port})
					if err != nil {
						t.Fatal(err)
					}
					n.Outputs[port] = itemJSON(t, raw)
				}
				if n.Schemas, err = st.OutputSchemas(context.Background(), e.tenant, id, r.NodeID, r.Scope); err != nil {
					t.Fatal(err)
				}
				got.Nodes[key] = n
			}
			actual, err := json.MarshalIndent(got, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			actual = append(actual, '\n')

			path := filepath.Join("testdata/golden", name+".golden.json")
			if *update {
				if err := os.WriteFile(path, actual, 0o644); err != nil { //nolint:gosec // test fixture
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if !bytes.Equal(want, actual) {
				t.Errorf("%s differs from the result (run with -update and review the diff):\n%s", path, actual)
			}
		})
	}
}

// itemJSON strips the item envelope: [{"json": {...}}, …] → [{...}, …],
// keeping numbers exact.
func itemJSON(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var items []struct {
		JSON map[string]any `json:"json"`
	}
	if err := dec.Decode(&items); err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = it.JSON
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
