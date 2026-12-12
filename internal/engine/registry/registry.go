// Package registry holds the installed node types and resolves them for
// validation (workflow.TypeResolver) and execution.
package registry

import (
	"fmt"
	"slices"
	"strings"

	"cocon.xebi.io/internal/schema"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// Registry maps node type references to implementations. Build it at startup;
// it is read-only afterwards and safe for concurrent use.
type Registry struct {
	nodes map[workflow.TypeRef]sdk.Node
	infos map[workflow.TypeRef]workflow.TypeInfo
	creds map[string]sdk.CredentialType
	// params are the compiled parameter schemas per node type.
	params map[workflow.TypeRef]*schema.Validator
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{creds: map[string]sdk.CredentialType{}, nodes: map[workflow.TypeRef]sdk.Node{}, infos: map[workflow.TypeRef]workflow.TypeInfo{},
		params: map[workflow.TypeRef]*schema.Validator{}}
}

// ParamSchema returns the compiled parameter schema of a node type (nil if
// the type is unknown). The engine checks evaluated expression results
// against it.
func (r *Registry) ParamSchema(ref workflow.TypeRef) *schema.Validator { return r.params[ref] }

// Register adds node types. It panics on invalid or duplicate types, which
// are programming errors detected at startup.
func (r *Registry) Register(nodes ...sdk.Node) *Registry {
	for _, n := range nodes {
		d := n.Describe()
		ref, err := workflow.ParseTypeRef(fmt.Sprintf("%s@%d", d.Type, d.Version))
		if err != nil {
			panic("registry: " + err.Error())
		}
		if _, dup := r.nodes[ref]; dup {
			panic("registry: duplicate node type " + ref.String())
		}
		params, err := schema.CompileValidator(d.Params)
		if err != nil {
			panic(fmt.Sprintf("registry: %s params: %v", ref, err))
		}
		r.nodes[ref] = n
		r.params[ref] = params
		r.infos[ref] = workflow.TypeInfo{
			Ref: ref, Kind: kind(d.Kind), Inputs: portNames(d.Inputs), Outputs: portNames(d.Outputs),
			RunAlways: d.RunAlways, Idempotent: d.Idempotent,
			CheckParams: func(p map[string]any) []workflow.ParamProblem {
				if p == nil {
					p = map[string]any{}
				}
				var out []workflow.ParamProblem
				for _, pr := range params.Validate(p, true) {
					out = append(out, workflow.ParamProblem{Path: pr.Path, Message: pr.Message})
				}
				return out
			},
		}
		for _, slot := range d.Credentials {
			ti := r.infos[ref]
			ti.CredentialSlots = append(ti.CredentialSlots, workflow.CredentialSlot{Name: slot.Name, Required: slot.Required})
			r.infos[ref] = ti
		}
		if pv, ok := n.(sdk.ParamValidator); ok {
			ti := r.infos[ref]
			ti.ValidateParams = pv.ValidateParams
			r.infos[ref] = ti
		}
		if dyn, ok := n.(sdk.DynamicOutputs); ok {
			ti := r.infos[ref]
			ti.OutputsFor = func(params map[string]any) ([]string, error) {
				ports, err := dyn.OutputPorts(params)
				return portNames(ports), err
			}
			r.infos[ref] = ti
		}
	}
	return r
}

// RegisterCredentialTypes adds credential types; it panics on duplicates.
func (r *Registry) RegisterCredentialTypes(types ...sdk.CredentialType) *Registry {
	for _, t := range types {
		if _, dup := r.creds[t.Type]; dup || t.Type == "" {
			panic("registry: duplicate or empty credential type " + t.Type)
		}
		r.creds[t.Type] = t
	}
	return r
}

// CredentialType implements credential.TypeResolver.
func (r *Registry) CredentialType(name string) (sdk.CredentialType, bool) {
	t, ok := r.creds[name]
	return t, ok
}

// CredentialTypes returns the installed credential types sorted by name.
func (r *Registry) CredentialTypes() []sdk.CredentialType {
	out := make([]sdk.CredentialType, 0, len(r.creds))
	for _, t := range r.creds {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b sdk.CredentialType) int { return strings.Compare(a.Type, b.Type) })
	return out
}

// Lookup implements workflow.TypeResolver.
func (r *Registry) Lookup(ref workflow.TypeRef) (workflow.TypeInfo, bool) {
	ti, ok := r.infos[ref]
	return ti, ok
}

// Node returns the implementation of a node type.
func (r *Registry) Node(ref workflow.TypeRef) (sdk.Node, bool) {
	n, ok := r.nodes[ref]
	return n, ok
}

// Descriptions lists all node types sorted by type reference.
func (r *Registry) Descriptions() []sdk.Description {
	refs := make([]workflow.TypeRef, 0, len(r.nodes))
	for ref := range r.nodes {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(a, b workflow.TypeRef) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		return a.Version - b.Version
	})
	out := make([]sdk.Description, len(refs))
	for i, ref := range refs {
		out[i] = r.nodes[ref].Describe()
	}
	return out
}

func kind(k sdk.Kind) workflow.Kind {
	switch k {
	case sdk.KindTrigger:
		return workflow.KindTrigger
	case sdk.KindLoop:
		return workflow.KindLoop
	default:
		return workflow.KindAction
	}
}

func portNames(ps []sdk.Port) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	return out
}
