package api

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestRoutesMatchContract checks that the server registers exactly the
// operations of api/openapi.yaml (spec-first, ADR-free guard against drift),
// and that only the public operations opt out of bearer authentication.
func TestRoutesMatchContract(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Security *[]any `yaml:"security"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var contract, public []string
	for path, ops := range spec.Paths {
		for method, op := range ops {
			if method == "parameters" {
				continue
			}
			key := strings.ToUpper(method) + " " + path
			contract = append(contract, key)
			if op.Security != nil && len(*op.Security) == 0 {
				public = append(public, key)
			}
		}
	}
	served := slices.Clone(opsRoutes)
	for _, r := range (&handlers{}).routes() {
		served = append(served, r.method+" "+r.path)
	}
	slices.Sort(contract)
	slices.Sort(served)
	for _, k := range contract {
		if !slices.Contains(served, k) {
			t.Errorf("in openapi.yaml but not served: %s", k)
		}
	}
	for _, k := range served {
		if !slices.Contains(contract, k) {
			t.Errorf("served but missing from openapi.yaml: %s", k)
		}
	}
	wantPublic := append(slices.Clone(opsRoutes), "POST /v1/auth/login")
	slices.Sort(public)
	slices.Sort(wantPublic)
	if !slices.Equal(public, wantPublic) {
		t.Errorf("public operations = %v, want %v", public, wantPublic)
	}
}
