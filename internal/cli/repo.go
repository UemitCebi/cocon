package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/workflow"
)

// manifestFile is the optional repository manifest (ADR 0027).
const manifestFile = "cocon.json"

// workflowsDir holds one file per workflow: workflows/<key>.json.
const workflowsDir = "workflows"

// testsDir holds fixtures: tests/<key>/<name>.json (ADR 0028).
const testsDir = "tests"

// Manifest is cocon.json.
type Manifest struct {
	// Project is the project's name (or ID) on the server.
	Project   string                      `json:"project,omitempty"`
	Workflows map[string]ManifestWorkflow `json:"workflows,omitempty"`
}

// ManifestWorkflow holds per-workflow deploy settings.
type ManifestWorkflow struct {
	Active *bool `json:"active,omitempty"`
}

// repo is a loaded repository.
type repo struct {
	dir      string
	manifest Manifest
	items    []deploy.Item // sorted by key
	fixtures []fixtureFile // sorted by key, then name
}

// fixtureFile is one test fixture of the repository.
type fixtureFile struct {
	Key  string
	Name string
	Path string
	Data json.RawMessage
}

// loadRepo reads cocon.json (optional) and workflows/**/*.json.
func loadRepo(dir string) (*repo, error) {
	r := &repo{dir: dir}
	raw, err := os.ReadFile(filepath.Join(dir, manifestFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r.manifest); err != nil {
			return nil, fmt.Errorf("%s: %w", manifestFile, err)
		}
	}
	root := filepath.Join(dir, workflowsDir)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key := strings.TrimSuffix(filepath.ToSlash(rel), ".json")
		if !deploy.ValidKey(key) {
			return fmt.Errorf("%s: %q is not a valid workflow key (lower-case letters, digits and dashes; / separates folders)", path, key)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		r.items = append(r.items, deploy.Item{Key: key, Definition: b})
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no %s directory in %s", workflowsDir, dir)
	}
	if err != nil {
		return nil, err
	}
	if len(r.items) == 0 {
		return nil, fmt.Errorf("no workflow files in %s", root)
	}
	slices.SortFunc(r.items, func(a, b deploy.Item) int { return strings.Compare(a.Key, b.Key) })
	for k := range r.manifest.Workflows {
		if !r.hasKey(k) {
			return nil, fmt.Errorf("%s names workflow %q, which has no file", manifestFile, k)
		}
	}
	if err := r.loadFixtures(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *repo) hasKey(k string) bool {
	return slices.ContainsFunc(r.items, func(it deploy.Item) bool { return it.Key == k })
}

// loadFixtures reads tests/<key>/<name>.json; the tests directory is
// optional.
func (r *repo) loadFixtures() error {
	root := filepath.Join(r.dir, testsDir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key, name := filepath.Split(strings.TrimSuffix(filepath.ToSlash(rel), ".json"))
		key = strings.TrimSuffix(key, "/")
		if key == "" || !r.hasKey(key) {
			return fmt.Errorf("%s: fixtures live in %s/<key>/<name>.json for a workflow of the repository", path, testsDir)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		r.fixtures = append(r.fixtures, fixtureFile{Key: key, Name: name, Path: path, Data: b})
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	slices.SortFunc(r.fixtures, func(a, b fixtureFile) int {
		return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Name, b.Name))
	})
	return nil
}

// activation returns the manifest's activation settings.
func (r *repo) activation() map[string]bool {
	out := map[string]bool{}
	for k, w := range r.manifest.Workflows {
		if w.Active != nil {
			out[k] = *w.Active
		}
	}
	return out
}

// placeholderNS derives stand-in IDs for offline validation.
var placeholderNS = uuid.MustParse("0b6c8d4e-3d7a-4f61-9f1e-7c2b5a9e4d10")

// placeholders resolves def's portable references to stand-in IDs so that it
// can be compiled offline: every credential name exists; workflow keys must
// be among known (the repository's keys), others are reported. With known
// nil every key is accepted.
func placeholders(def *workflow.Definition, known []string) workflow.Issues {
	if known == nil {
		known = referencedKeys(def)
	}
	refs := deploy.Refs{Credentials: map[string]string{}, Workflows: map[string]string{}}
	for _, n := range def.Nodes {
		for _, c := range n.Credentials {
			if c.Name != "" {
				refs.Credentials[c.Name] = uuid.NewSHA1(placeholderNS, []byte("credential/"+c.Name)).String()
			}
		}
	}
	for _, k := range known {
		refs.Workflows[k] = uuid.NewSHA1(placeholderNS, []byte("workflow/"+k)).String()
	}
	return deploy.Resolve(def, refs)
}

// referencedKeys returns the keys def references with key:.
func referencedKeys(def *workflow.Definition) []string {
	keys := []string{}
	add := func(v any) {
		if s, ok := v.(string); ok {
			if k, ok := strings.CutPrefix(s, deploy.KeyPrefix); ok {
				keys = append(keys, k)
			}
		}
	}
	add(def.Settings.ErrorWorkflow)
	for _, n := range def.Nodes {
		for _, v := range n.Params {
			add(v)
		}
	}
	return keys
}
