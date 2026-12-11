// Package workflowtest provides node type fixtures and a compact definition
// builder for tests.
package workflowtest

import (
	"strings"

	"github.com/UemitCebi/cocon/internal/workflow"
)

// Types returns a resolver with a representative set of core node types.
func Types() workflow.StaticTypes {
	ref := func(s string) workflow.TypeRef {
		r, err := workflow.ParseTypeRef(s)
		if err != nil {
			panic(err)
		}
		return r
	}
	main := []string{workflow.PortMain}
	return workflow.StaticTypes{}.
		Register(workflow.TypeInfo{Ref: ref("core.manualTrigger@1"), Kind: workflow.KindTrigger, Outputs: main}).
		Register(workflow.TypeInfo{Ref: ref("core.set@1"), Inputs: main, Outputs: main, Idempotent: true}).
		Register(workflow.TypeInfo{Ref: ref("core.noop@1"), Inputs: main, Outputs: main}).
		Register(workflow.TypeInfo{Ref: ref("core.if@1"), Inputs: main, Outputs: []string{"true", "false"}}).
		Register(workflow.TypeInfo{Ref: ref("core.merge@1"), Inputs: []string{"input1", "input2"}, Outputs: main, RunAlways: true}).
		Register(workflow.TypeInfo{Ref: ref("http.request@1"), Inputs: main, Outputs: main}).
		Register(workflow.TypeInfo{
			Ref: ref("core.loop@1"), Kind: workflow.KindLoop, RunAlways: true, Idempotent: true,
			Inputs:  []string{workflow.PortMain, workflow.PortContinue},
			Outputs: []string{workflow.PortLoop, workflow.PortDone},
		})
}

// Short type aliases for Def.
var aliases = map[string]string{
	"trigger": "core.manualTrigger@1", "set": "core.set@1", "noop": "core.noop@1",
	"if": "core.if@1", "merge": "core.merge@1", "http": "http.request@1", "loop": "core.loop@1",
}

// Def builds a definition. Nodes are "id:alias" (name = id); edges are
// "from.port>to.port". Example: Def([]string{"t:trigger", "a:set"}, "t.main>a.main").
func Def(nodes []string, edges ...string) *workflow.Definition {
	d := &workflow.Definition{SchemaVersion: workflow.SchemaVersion, Name: "test"}
	for _, n := range nodes {
		id, alias, _ := strings.Cut(n, ":")
		typ := aliases[alias]
		if typ == "" {
			typ = alias
		}
		d.Nodes = append(d.Nodes, workflow.Node{ID: id, Name: id, Type: typ})
	}
	for _, e := range edges {
		from, to, _ := strings.Cut(e, ">")
		fn, fp, _ := strings.Cut(from, ".")
		tn, tp, _ := strings.Cut(to, ".")
		d.Connections = append(d.Connections, workflow.Connection{From: fn, FromPort: fp, To: tn, ToPort: tp})
	}
	return d
}
