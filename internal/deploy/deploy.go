// Package deploy plans deployments of workflows from files (ADR 0027): it
// resolves portable references (credentials by name, workflows by key),
// validates, and compares content with the project's current state. It is
// pure: the store applies a plan, the API and the CLI drive it.
package deploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/workflow"
)

// KeyPrefix marks a workflow reference by key in source files.
const KeyPrefix = "key:"

// MaxWorkflows bounds one deploy.
const MaxWorkflows = 500

var keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$`)

// ValidKey reports whether k is a workflow key: lower-case path segments of
// letters, digits and dashes, at most 200 characters.
func ValidKey(k string) bool { return len(k) <= 200 && keyRe.MatchString(k) }

// SuggestKey derives a key from a workflow name ("Sync new leads" →
// "sync-new-leads").
func SuggestKey(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	k := strings.TrimSuffix(b.String(), "-")
	if len(k) > 200 {
		k = strings.TrimSuffix(k[:200], "-")
	}
	if k == "" {
		return "workflow"
	}
	return k
}

// workflowRefParams are node parameters that hold a workflow ID.
var workflowRefParams = map[string][]string{"core.executeWorkflow@1": {"workflowId"}}

// Refs maps between portable references and IDs within a project.
type Refs struct {
	Credentials map[string]string // name → id
	Workflows   map[string]string // key → id
}

// Resolve rewrites portable references in def to IDs: credentials by name
// and workflow references "key:<key>" (settings.errorWorkflow and workflow
// ID parameters). Unknown names and keys are reported as issues.
func Resolve(def *workflow.Definition, refs Refs) workflow.Issues {
	var issues workflow.Issues
	add := func(path, format string, args ...any) {
		issues = append(issues, workflow.Issue{Severity: workflow.SeverityError, Code: workflow.CodeInvalidValue, Path: path, Message: fmt.Sprintf(format, args...)})
	}
	resolveKey := func(path, v string) (string, bool) {
		key, ok := strings.CutPrefix(v, KeyPrefix)
		if !ok {
			return v, true
		}
		id, found := refs.Workflows[key]
		if !found {
			add(path, "no workflow with key %q in this deploy or project", key)
			return v, false
		}
		return id, true
	}
	if def.Settings.ErrorWorkflow != "" {
		def.Settings.ErrorWorkflow, _ = resolveKey("settings.errorWorkflow", def.Settings.ErrorWorkflow)
	}
	for i := range def.Nodes {
		n := &def.Nodes[i]
		p := fmt.Sprintf("nodes[%d]", i)
		for _, slot := range slices.Sorted(maps.Keys(n.Credentials)) {
			ref := n.Credentials[slot]
			if ref.Name == "" {
				continue
			}
			if ref.ID != "" {
				add(fmt.Sprintf("%s.credentials.%s", p, slot), "use id or name, not both")
				continue
			}
			id, ok := refs.Credentials[ref.Name]
			if !ok {
				add(fmt.Sprintf("%s.credentials.%s.name", p, slot), "no credential named %q in this project", ref.Name)
				continue
			}
			n.Credentials[slot] = workflow.CredentialRef{ID: id}
		}
		for _, param := range workflowRefParams[n.Type] {
			if v, ok := n.Params[param].(string); ok && !expression.HasExpression(v) {
				n.Params[param], _ = resolveKey(fmt.Sprintf("%s.params.%s", p, param), v)
			}
		}
	}
	return issues
}

// Portable rewrites IDs in def to portable references where the project
// knows them (the inverse of Resolve, for exports).
func Portable(def *workflow.Definition, refs Refs) {
	credName := invert(refs.Credentials)
	wfKey := invert(refs.Workflows)
	toKey := func(id string) string {
		if k, ok := wfKey[id]; ok {
			return KeyPrefix + k
		}
		return id
	}
	if def.Settings.ErrorWorkflow != "" {
		def.Settings.ErrorWorkflow = toKey(def.Settings.ErrorWorkflow)
	}
	for i := range def.Nodes {
		n := &def.Nodes[i]
		for slot, ref := range n.Credentials {
			if name, ok := credName[ref.ID]; ok {
				n.Credentials[slot] = workflow.CredentialRef{Name: name}
			}
		}
		for _, param := range workflowRefParams[n.Type] {
			if v, ok := n.Params[param].(string); ok {
				n.Params[param] = toKey(v)
			}
		}
	}
}

func invert(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

// Item is one workflow file of a deploy.
type Item struct {
	Key        string          `json:"key"`
	Definition json.RawMessage `json:"definition"`
}

// Request is a deploy.
type Request struct {
	Workflows []Item `json:"workflows"`
	// Publish also publishes every changed workflow.
	Publish bool   `json:"publish"`
	Message string `json:"message,omitempty"`
	// Activation switches workflows (by key, of this deploy) on or off
	// after publishing; workflows not named keep their state.
	Activation map[string]bool `json:"activation,omitempty"`
	// DryRun plans without applying.
	DryRun bool `json:"dryRun"`
}

// NeedsPublish reports whether the request needs the publish permission.
func (r Request) NeedsPublish() bool { return r.Publish || len(r.Activation) > 0 }

// Current is a workflow of the project as it is.
type Current struct {
	ID            uuid.UUID
	Key           string // "" if the workflow has no key
	Name          string
	Draft         *workflow.Definition // nil without a draft
	DraftRevision int
	Published     string // version ID, "" if unpublished
	Active        bool
}

// Actions of a plan entry.
const (
	Create     = "create"
	Update     = "update"
	Unchanged  = "unchanged"
	Publish    = "publish"
	Activate   = "activate"
	Deactivate = "deactivate"
)

// Entry is the plan for one workflow.
type Entry struct {
	Key        string          `json:"key"`
	WorkflowID uuid.UUID       `json:"workflowId"`
	Draft      string          `json:"draft"`                // create | update | unchanged
	Publish    string          `json:"publish,omitempty"`    // publish | unchanged (when publishing)
	Activation string          `json:"activation,omitempty"` // activate | deactivate | unchanged (when named)
	VersionID  string          `json:"versionId,omitempty"`
	Issues     workflow.Issues `json:"issues,omitempty"`

	// Def is the resolved definition; BaseRevision the draft revision the
	// plan was made against (0 for creates); Published the version ID that
	// was live.
	Def          *workflow.Definition `json:"-"`
	BaseRevision int                  `json:"-"`
	WasPublished string               `json:"-"`
	WasActive    bool                 `json:"-"`
}

// Plan is the result of planning a deploy.
type Plan struct {
	Entries []Entry `json:"workflows"`
	// Unmanaged are keys of the project that the deploy does not contain;
	// deploy never deletes them.
	Unmanaged []string `json:"unmanaged"`
	Valid     bool     `json:"valid"`
	Applied   bool     `json:"applied"`
}

// Changes reports whether applying the plan would change anything.
func (p *Plan) Changes() bool {
	for _, e := range p.Entries {
		if e.Draft != Unchanged || e.Publish == Publish || e.Activation == Activate || e.Activation == Deactivate {
			return true
		}
	}
	return false
}

// ErrBadRequest marks request errors (as opposed to workflow issues).
var ErrBadRequest = errors.New("deploy: bad request")

// Compiler validates a resolved definition against the node registry.
type Compiler func(*workflow.Definition) workflow.Issues

// MakePlan plans req against the project's current workflows and
// credentials (name → id). New workflows get IDs here so that references
// between them resolve.
func MakePlan(req Request, current []Current, credentials map[string]string, compile Compiler) (*Plan, error) {
	if len(req.Workflows) == 0 {
		return nil, fmt.Errorf("%w: no workflows", ErrBadRequest)
	}
	if len(req.Workflows) > MaxWorkflows {
		return nil, fmt.Errorf("%w: more than %d workflows", ErrBadRequest, MaxWorkflows)
	}
	byKey := map[string]Current{}
	for _, c := range current {
		if c.Key != "" {
			byKey[c.Key] = c
		}
	}
	refs := Refs{Credentials: credentials, Workflows: map[string]string{}}
	for k, c := range byKey {
		refs.Workflows[k] = c.ID.String()
	}
	seen := map[string]bool{}
	plan := &Plan{Valid: true, Unmanaged: []string{}}
	for _, it := range req.Workflows {
		if !ValidKey(it.Key) {
			return nil, fmt.Errorf("%w: invalid key %q", ErrBadRequest, it.Key)
		}
		if seen[it.Key] {
			return nil, fmt.Errorf("%w: duplicate key %q", ErrBadRequest, it.Key)
		}
		seen[it.Key] = true
		e := Entry{Key: it.Key, Draft: Create}
		if c, ok := byKey[it.Key]; ok {
			e.WorkflowID, e.BaseRevision, e.WasPublished, e.WasActive = c.ID, c.DraftRevision, c.Published, c.Active
		} else {
			e.WorkflowID = uuid.Must(uuid.NewV7())
			refs.Workflows[it.Key] = e.WorkflowID.String()
		}
		plan.Entries = append(plan.Entries, e)
	}
	for k := range req.Activation {
		if !seen[k] {
			return nil, fmt.Errorf("%w: activation names %q, which is not part of the deploy", ErrBadRequest, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		if !seen[k] {
			plan.Unmanaged = append(plan.Unmanaged, k)
		}
	}
	for i, it := range req.Workflows {
		e := &plan.Entries[i]
		def, err := workflow.Parse(it.Definition)
		if err != nil {
			e.Issues = workflow.Issues{{Severity: workflow.SeverityError, Code: workflow.CodeInvalidFormat, Message: err.Error()}}
			plan.Valid = false
			continue
		}
		e.Issues = Resolve(def, refs)
		if !e.Issues.HasErrors() {
			e.Issues = append(e.Issues, compile(def)...)
		}
		if e.Issues.HasErrors() {
			plan.Valid = false
			continue
		}
		e.Def = def
		if e.VersionID, err = def.VersionID(); err != nil {
			return nil, err
		}
		if c, ok := byKey[it.Key]; ok {
			e.Draft = Update
			if same, err := sameDraft(c.Draft, def); err != nil {
				return nil, err
			} else if same {
				e.Draft = Unchanged
			}
		}
		live := e.WasPublished
		if req.Publish {
			e.Publish = Unchanged
			if e.VersionID != e.WasPublished {
				e.Publish = Publish
			}
			live = e.VersionID
		}
		if active, ok := req.Activation[it.Key]; ok {
			switch {
			case active == e.WasActive:
				e.Activation = Unchanged
			case active:
				e.Activation = Activate
			default:
				e.Activation = Deactivate
			}
			if active && live == "" {
				e.Issues = append(e.Issues, workflow.Issue{Severity: workflow.SeverityError, Code: workflow.CodeInvalidValue,
					Message: "cannot activate a workflow without a published version; deploy with publish"})
				plan.Valid = false
			}
		}
	}
	return plan, nil
}

// sameDraft compares a stored draft with a new definition as canonical
// JSON (name and ui included: they are part of the draft).
func sameDraft(cur, next *workflow.Definition) (bool, error) {
	if cur == nil {
		return false, nil
	}
	a, err := cur.Canonical()
	if err != nil {
		return false, err
	}
	b, err := next.Canonical()
	if err != nil {
		return false, err
	}
	return bytes.Equal(a, b), nil
}
