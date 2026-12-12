package workflow

import (
	"fmt"
	"regexp"
	"strconv"
)

// Well-known port names.
const (
	PortMain     = "main"
	PortError    = "error"    // extra output when a node uses onError: errorOutput
	PortLoop     = "loop"     // Loop node: emits the current batch into the body
	PortDone     = "done"     // Loop node: emits all accumulated items after the last batch
	PortContinue = "continue" // Loop node: back-edge input from the body
)

// TypeRef identifies a node type implementation, e.g. "http.request@1".
type TypeRef struct {
	Name    string // "http.request"
	Version int    // 1
}

func (r TypeRef) String() string { return fmt.Sprintf("%s@%d", r.Name, r.Version) }

var typeRefPattern = regexp.MustCompile(`^([a-z][a-zA-Z0-9]*(?:\.[a-z][a-zA-Z0-9]*)+)@([1-9][0-9]{0,3})$`)

// ParseTypeRef parses "<namespace>.<name>@<version>".
func ParseTypeRef(s string) (TypeRef, error) {
	m := typeRefPattern.FindStringSubmatch(s)
	if m == nil {
		return TypeRef{}, fmt.Errorf("invalid node type %q (want e.g. \"http.request@1\")", s)
	}
	v, _ := strconv.Atoi(m[2])
	return TypeRef{Name: m[1], Version: v}, nil
}

// Kind classifies node types with special graph semantics.
type Kind int

const (
	KindAction  Kind = iota // regular node
	KindTrigger             // starts executions; has no inputs
	KindLoop                // Loop node: ports main/continue in, loop/done out (ENGINE.md §4.5)
)

// TypeInfo is what validation and compilation need to know about a node type.
// It is derived from the node SDK description once that exists.
type TypeInfo struct {
	Ref     TypeRef
	Kind    Kind
	Inputs  []string // input port names
	Outputs []string // output port names (PortError is added implicitly for onError: errorOutput)
	// OutputsFor, if set, derives the output ports from a node's params
	// (e.g. one port per Switch rule) and replaces Outputs for that node.
	OutputsFor func(params map[string]any) ([]string, error)
	// ValidateParams, if set, checks a node's raw params at save time.
	ValidateParams func(params map[string]any) error
	// CheckParams, if set, checks raw params against the node type's
	// parameter schema at save time; values with expressions are checked
	// when the node runs (ADR 0022).
	CheckParams func(params map[string]any) []ParamProblem
	// CredentialSlots the node type accepts (node.credentials keys).
	CredentialSlots []CredentialSlot
	// RunAlways selects run policy Always: the node runs even with zero input
	// items (e.g. Merge, Aggregate). Default is AnyItems: skipped without items.
	RunAlways bool
	// Idempotent: re-running after a crash is safe, so an expired lease is
	// requeued; otherwise the run is marked interrupted (ADR 0005).
	Idempotent bool
}

// ParamProblem is a schema violation in a node's params; Path is relative to
// params ("rules[0].output").
type ParamProblem struct {
	Path    string
	Message string
}

// TypeResolver looks up node types by reference.
type TypeResolver interface {
	Lookup(ref TypeRef) (TypeInfo, bool)
}

// StaticTypes is a map-backed TypeResolver.
type StaticTypes map[TypeRef]TypeInfo

// Lookup implements TypeResolver.
func (s StaticTypes) Lookup(ref TypeRef) (TypeInfo, bool) {
	ti, ok := s[ref]
	return ti, ok
}

// Register adds a type; it panics on duplicates (programming error at startup).
func (s StaticTypes) Register(ti TypeInfo) StaticTypes {
	if _, dup := s[ti.Ref]; dup {
		panic("workflow: duplicate node type " + ti.Ref.String())
	}
	s[ti.Ref] = ti
	return s
}

// CredentialSlot is a credential slot of a node type.
type CredentialSlot struct {
	Name     string
	Required bool
}
