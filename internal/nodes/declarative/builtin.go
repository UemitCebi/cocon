package declarative

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"

	"cocon.xebi.io/pkg/sdk"
)

//go:embed defs/*.json
var builtinDefs embed.FS

// Builtin loads the definitions built into the binary and returns their
// nodes and credential types. A broken built-in definition panics, like a
// duplicate node type in the registry.
func Builtin(client *http.Client) ([]sdk.Node, []sdk.CredentialType) {
	defs, err := BuiltinDefinitions()
	if err != nil {
		panic(err)
	}
	var nodes []sdk.Node
	var creds []sdk.CredentialType
	for _, d := range defs {
		nodes = append(nodes, New(d, client))
		creds = append(creds, d.SDKCredentialTypes()...)
	}
	return nodes, creds
}

// BuiltinDefinitions loads the embedded definitions in file name order.
func BuiltinDefinitions() ([]*Definition, error) {
	files, err := fs.Glob(builtinDefs, "defs/*.json")
	if err != nil {
		return nil, err
	}
	var defs []*Definition
	for _, f := range files {
		data, err := builtinDefs.ReadFile(f)
		if err != nil {
			return nil, err
		}
		d, err := Load(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		defs = append(defs, d)
	}
	return defs, nil
}
