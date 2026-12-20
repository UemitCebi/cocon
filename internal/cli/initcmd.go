package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// The starter workflow: a manual trigger, an HTTP request (a side effect, so
// the fixture pins it) and a Set node that shapes its answer.
const initWorkflow = `{
  "schemaVersion": 2,
  "name": "Hello",
  "nodes": [
    {"id": "start", "name": "Start", "type": "core.manualTrigger@1", "settings": {}},
    {"id": "fetch", "name": "Fetch repository", "type": "http.request@1",
     "params": {"url": "https://api.github.com/repos/UemitCebi/cocon"}, "settings": {}},
    {"id": "shape", "name": "Shape", "type": "core.set@1",
     "params": {"fields": {"repo": "{{ json.full_name }}", "stars": "{{ json.stargazers_count }}"}, "keepOtherFields": false}, "settings": {}}
  ],
  "connections": [
    {"from": "start", "fromPort": "main", "to": "fetch", "toPort": "main"},
    {"from": "fetch", "fromPort": "main", "to": "shape", "toPort": "main"}
  ]
}
`

// The fixture pins the HTTP request, so the test runs without network
// access and asserts on what the Set node makes of it (ADR 0028).
const initFixture = `{
  "pin": {
    "fetch": {"main": [{"full_name": "UemitCebi/cocon", "stargazers_count": 42}]}
  },
  "expect": {
    "status": "succeeded",
    "nodes": {
      "shape": {"main": {"items": [{"repo": "UemitCebi/cocon", "stars": 42}]}}
    }
  }
}
`

func newInitCmd() *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Start a workflows-as-code repository with a workflow and a test",
		Long: `Init writes cocon.json, a starter workflow (workflows/hello.json) and a test
fixture for it (tests/hello/pinned-fetch.json) into dir (default: the
current directory, created if missing). It refuses to overwrite existing
files. Then:

  cocon validate && cocon test && cocon deploy

--project names the server project to deploy to; the default matches the
first project of cocon admin bootstrap.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := dirArg(args)
			files, err := initFiles(project)
			if err != nil {
				return err
			}
			for _, f := range files {
				if _, err := os.Stat(filepath.Join(dir, f.path)); !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("%s already exists; init only starts new repositories", filepath.Join(dir, f.path))
				}
			}
			for _, f := range files {
				p := filepath.Join(dir, f.path)
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					return err
				}
				if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil { //nolint:gosec // repository files are meant to be shared
					return err
				}
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Created a cocon repository in %s (project %q):\n", dir, project)
			for _, f := range files {
				fmt.Fprintf(w, "  %s\n", f.path)
			}
			next := "cocon validate && cocon test && cocon deploy"
			if dir != "." {
				next = "cd " + dir + " && " + next
			}
			fmt.Fprintf(w, "\nNext (after cocon login <url>):\n  %s\n", next)
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "default", "project name or ID on the server")
	return cmd
}

type initFile struct{ path, body string }

func initFiles(project string) ([]initFile, error) {
	manifest, err := json.MarshalIndent(Manifest{Project: project}, "", "  ")
	if err != nil {
		return nil, err
	}
	return []initFile{
		{manifestFile, string(manifest) + "\n"},
		{filepath.Join(workflowsDir, "hello.json"), initWorkflow},
		{filepath.Join(testsDir, "hello", "pinned-fetch.json"), initFixture},
	}, nil
}
