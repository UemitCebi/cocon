package workflow

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/expression"
)

// Severity of a validation issue. Errors block publishing and running;
// warnings are shown to the user but do not block.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue is one validation finding, addressed by a JSON-path-like location so
// a UI can highlight the offending field.
type Issue struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Path     string   `json:"path"` // e.g. "nodes[2].settings.retry.maxAttempts"
	Message  string   `json:"message"`
}

func (i Issue) String() string {
	return fmt.Sprintf("%s %s at %s: %s", i.Severity, i.Code, i.Path, i.Message)
}

// Issues is a list of findings.
type Issues []Issue

// HasErrors reports whether any issue has error severity.
func (is Issues) HasErrors() bool {
	return slices.ContainsFunc(is, func(i Issue) bool { return i.Severity == SeverityError })
}

// Err returns nil without errors, otherwise an error listing all error-severity issues.
func (is Issues) Err() error {
	var msgs []string
	for _, i := range is {
		if i.Severity == SeverityError {
			msgs = append(msgs, i.String())
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return &ValidationError{Issues: is, msg: strings.Join(msgs, "; ")}
}

// ValidationError carries all issues of a failed validation.
type ValidationError struct {
	Issues Issues
	msg    string
}

func (e *ValidationError) Error() string { return "workflow: invalid definition: " + e.msg }

// Issue codes.
const (
	CodeRequired          = "required"
	CodeInvalidFormat     = "invalid_format"
	CodeDuplicate         = "duplicate"
	CodeUnknownType       = "unknown_type"
	CodeUnknownNode       = "unknown_node"
	CodeUnknownPort       = "unknown_port"
	CodeSelfLoop          = "self_loop"
	CodeNoTrigger         = "no_trigger"
	CodeInvalidValue      = "invalid_value"
	CodeCycle             = "cycle"
	CodeLoopBody          = "loop_body"
	CodeUnreachable       = "unreachable"
	CodeUnusedErrorOutput = "unused_error_output"
	CodeExpression        = "expression"
	CodeExpressionPrefix  = "expression_prefix"
)

var nodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	maxRetryAttempts = 10
	maxNodeTimeout   = 24 * time.Hour
	maxNameLength    = 200
)

// Validate performs structural validation: fields, references, ports and
// settings. Graph-level rules (cycles, loop bodies, reachability) are checked
// by the engine's graph compiler, which calls Validate first.
func Validate(def *Definition, types TypeResolver) Issues {
	v := &validator{types: types}
	v.definition(def)
	return v.issues
}

type validator struct {
	types  TypeResolver
	issues Issues
}

func (v *validator) add(sev Severity, code, path, format string, args ...any) {
	v.issues = append(v.issues, Issue{Severity: sev, Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) definition(def *Definition) {
	if def.SchemaVersion != SchemaVersion {
		v.add(SeverityError, CodeInvalidValue, "schemaVersion", "unsupported schema version %d", def.SchemaVersion)
	}
	if strings.TrimSpace(def.Name) == "" {
		v.add(SeverityError, CodeRequired, "name", "workflow name is required")
	} else if len(def.Name) > maxNameLength {
		v.add(SeverityError, CodeInvalidValue, "name", "workflow name exceeds %d characters", maxNameLength)
	}
	v.workflowSettings(def.Settings)
	if c := def.CrystallizedFrom; c != nil {
		if !ValidTask(c.Task) {
			v.add(SeverityError, CodeInvalidValue, "crystallizedFrom.task", "must be a task name such as refund-order")
		}
		if len(c.Traces) > MaxCrystallizedTraces {
			v.add(SeverityError, CodeInvalidValue, "crystallizedFrom.traces", "at most %d traces", MaxCrystallizedTraces)
		}
		for i, id := range c.Traces {
			if _, err := uuid.Parse(id); err != nil || len(id) != 36 {
				v.add(SeverityError, CodeInvalidValue, fmt.Sprintf("crystallizedFrom.traces[%d]", i), "must be a trace ID")
			}
		}
	}

	infos := v.nodes(def.Nodes)
	v.connections(def, infos)
}

func (v *validator) workflowSettings(s Settings) {
	if s.Timezone != "" {
		if _, err := time.LoadLocation(s.Timezone); err != nil {
			v.add(SeverityError, CodeInvalidValue, "settings.timezone", "unknown time zone %q", s.Timezone)
		}
	}
	if s.SaveData != "" && !slices.Contains([]string{"all", "errorsOnly", "none"}, s.SaveData) {
		v.add(SeverityError, CodeInvalidValue, "settings.saveData", "must be all, errorsOnly or none")
	}
	v.duration("settings.timeout", s.Timeout, maxNodeTimeout)
	if s.ErrorWorkflow != "" {
		if _, err := uuid.Parse(s.ErrorWorkflow); err != nil || len(s.ErrorWorkflow) != 36 {
			v.add(SeverityError, CodeInvalidValue, "settings.errorWorkflow", "must be a workflow ID")
		}
	}
	if s.RegressedAfter < 0 || s.RegressedAfter > MaxRegressedAfter {
		v.add(SeverityError, CodeInvalidValue, "settings.regressedAfter", "must be 1 to %d failed runs in a row", MaxRegressedAfter)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Vars)) {
		if containsExpression(s.Vars[k]) {
			v.add(SeverityError, CodeInvalidValue, "settings.vars."+k, "variables are static values; expressions are not supported here yet")
		}
	}
}

// containsExpression reports whether a parameter value contains {{ … }}.
func containsExpression(val any) bool {
	switch t := val.(type) {
	case string:
		return expression.HasExpression(t)
	case map[string]any:
		for _, x := range t {
			if containsExpression(x) {
				return true
			}
		}
	case []any:
		for _, x := range t {
			if containsExpression(x) {
				return true
			}
		}
	}
	return false
}

// nodes validates every node and returns the resolved type info per node ID
// (only for nodes with a unique ID and a known type).
func (v *validator) nodes(nodes []Node) map[string]TypeInfo {
	infos := make(map[string]TypeInfo, len(nodes))
	ids := make(map[string]int, len(nodes))
	names := make(map[string]int, len(nodes))
	triggers := 0

	for i, n := range nodes {
		p := fmt.Sprintf("nodes[%d]", i)
		uniqueID := true
		switch {
		case n.ID == "":
			v.add(SeverityError, CodeRequired, p+".id", "node id is required")
			uniqueID = false
		case !nodeIDPattern.MatchString(n.ID):
			v.add(SeverityError, CodeInvalidFormat, p+".id", "node id %q must match %s", n.ID, nodeIDPattern)
			uniqueID = false
		default:
			if j, dup := ids[n.ID]; dup {
				v.add(SeverityError, CodeDuplicate, p+".id", "node id %q already used by nodes[%d]", n.ID, j)
				uniqueID = false
			} else {
				ids[n.ID] = i
			}
		}

		switch name := strings.TrimSpace(n.Name); {
		case name == "":
			v.add(SeverityError, CodeRequired, p+".name", "node name is required")
		case len(n.Name) > maxNameLength:
			v.add(SeverityError, CodeInvalidValue, p+".name", "node name exceeds %d characters", maxNameLength)
		default:
			// Names identify nodes for people (execution views, errors), so
			// they must be unique; expressions reference nodes by id (ADR 0022).
			if j, dup := names[n.Name]; dup {
				v.add(SeverityError, CodeDuplicate, p+".name", "node name %q already used by nodes[%d]", n.Name, j)
			} else {
				names[n.Name] = i
			}
		}

		for _, slot := range slices.Sorted(maps.Keys(n.Credentials)) {
			switch ref := n.Credentials[slot]; {
			case ref.Name != "":
				v.add(SeverityError, CodeInvalidValue, fmt.Sprintf("%s.credentials.%s.name", p, slot),
					"credential %q is referenced by name; deploy resolves names to ids (ADR 0027)", ref.Name)
			case strings.TrimSpace(ref.ID) == "":
				v.add(SeverityError, CodeRequired, fmt.Sprintf("%s.credentials.%s.id", p, slot), "credential id is required")
			}
		}

		ref, err := ParseTypeRef(n.Type)
		if err != nil {
			v.add(SeverityError, CodeInvalidFormat, p+".type", "%v", err)
			continue
		}
		info, ok := v.types.Lookup(ref)
		if !ok {
			v.add(SeverityError, CodeUnknownType, p+".type", "node type %s is not installed", ref)
			continue
		}
		if info.Kind == KindTrigger {
			triggers++
		}
		v.credentialSlots(p, n, info)
		for _, name := range slices.Sorted(maps.Keys(n.Params)) {
			if err := expression.Check(n.Params[name]); err != nil {
				v.add(SeverityError, CodeExpression, fmt.Sprintf("%s.params.%s", p, name), "%v", err)
			}
			v.equalsPrefix(fmt.Sprintf("%s.params.%s", p, name), n.Params[name])
		}
		if info.CheckParams != nil {
			for _, pr := range info.CheckParams(n.Params) {
				path := p + ".params"
				if pr.Path != "" {
					path += "." + pr.Path
				}
				v.add(SeverityError, CodeInvalidValue, path, "%s", pr.Message)
			}
		}
		if info.ValidateParams != nil {
			if err := info.ValidateParams(n.Params); err != nil {
				v.add(SeverityError, CodeInvalidValue, p+".params", "%v", err)
			}
		}
		if info.OutputsFor != nil {
			outs, err := info.OutputsFor(n.Params)
			if err != nil {
				v.add(SeverityError, CodeInvalidValue, p+".params", "%v", err)
			}
			info.Outputs = outs
		}
		v.nodeSettings(p+".settings", n.Settings, info)
		if uniqueID {
			infos[n.ID] = info
		}
	}
	if triggers == 0 && len(nodes) > 0 {
		v.add(SeverityError, CodeNoTrigger, "nodes", "a workflow needs at least one trigger node")
	}
	return infos
}

// credentialSlots checks that credentials use the type's slots and that
// required slots are filled. Whether the IDs exist is checked at run time.
func (v *validator) credentialSlots(p string, n Node, info TypeInfo) {
	slots := make(map[string]bool, len(info.CredentialSlots))
	for _, s := range info.CredentialSlots {
		slots[s.Name] = true
		if _, ok := n.Credentials[s.Name]; s.Required && !ok {
			v.add(SeverityError, CodeRequired, fmt.Sprintf("%s.credentials.%s", p, s.Name), "node type %s needs a credential in slot %q", info.Ref, s.Name)
		}
	}
	for _, slot := range slices.Sorted(maps.Keys(n.Credentials)) {
		if !slots[slot] {
			v.add(SeverityError, CodeInvalidValue, fmt.Sprintf("%s.credentials.%s", p, slot), "node type %s has no credential slot %q", info.Ref, slot)
		}
	}
}

func (v *validator) nodeSettings(p string, s NodeSettings, info TypeInfo) {
	if s.OnError != "" && !slices.Contains([]string{"stop", "continue", "errorOutput"}, s.OnError) {
		v.add(SeverityError, CodeInvalidValue, p+".onError", "must be stop, continue or errorOutput")
	}
	if s.OnError == "errorOutput" && info.Kind == KindTrigger {
		v.add(SeverityError, CodeInvalidValue, p+".onError", "trigger nodes cannot use errorOutput")
	}
	v.duration(p+".timeout", s.Timeout, maxNodeTimeout)
	if r := s.Retry; r != nil {
		if r.MaxAttempts < 1 || r.MaxAttempts > maxRetryAttempts {
			v.add(SeverityError, CodeInvalidValue, p+".retry.maxAttempts", "must be between 1 and %d", maxRetryAttempts)
		}
		if r.Backoff != "" && r.Backoff != "fixed" && r.Backoff != "exponential" {
			v.add(SeverityError, CodeInvalidValue, p+".retry.backoff", "must be fixed or exponential")
		}
		v.duration(p+".retry.initialDelay", r.InitialDelay, time.Hour)
		v.duration(p+".retry.maxDelay", r.MaxDelay, maxNodeTimeout)
	}
}

func (v *validator) duration(path, s string, maxDur time.Duration) {
	if s == "" {
		return
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > maxDur {
		v.add(SeverityError, CodeInvalidValue, path, "must be a positive duration up to %s (e.g. \"30s\"), got %q", maxDur, s)
	}
}

func (v *validator) connections(def *Definition, infos map[string]TypeInfo) {
	onError := make(map[string]string, len(def.Nodes))
	for _, n := range def.Nodes {
		onError[n.ID] = n.Settings.OnError
	}
	seen := make(map[Connection]int, len(def.Connections))
	errorPortUsed := make(map[string]bool)

	for i, c := range def.Connections {
		p := fmt.Sprintf("connections[%d]", i)
		if j, dup := seen[c]; dup {
			v.add(SeverityError, CodeDuplicate, p, "same connection as connections[%d]", j)
			continue
		}
		seen[c] = i
		if c.From == c.To && c.From != "" {
			v.add(SeverityError, CodeSelfLoop, p, "node %q cannot connect to itself", c.From)
			continue
		}
		if from, ok := v.endpoint(p+".from", c.From, infos, def); ok {
			outs := from.Outputs
			if onError[c.From] == "errorOutput" {
				outs = append(slices.Clone(outs), PortError)
			}
			if !slices.Contains(outs, c.FromPort) {
				v.add(SeverityError, CodeUnknownPort, p+".fromPort", "node type %s has no output port %q (has %v)", from.Ref, c.FromPort, outs)
			} else if c.FromPort == PortError {
				errorPortUsed[c.From] = true
			}
		}
		if to, ok := v.endpoint(p+".to", c.To, infos, def); ok {
			if !slices.Contains(to.Inputs, c.ToPort) {
				v.add(SeverityError, CodeUnknownPort, p+".toPort", "node type %s has no input port %q (has %v)", to.Ref, c.ToPort, to.Inputs)
			}
		}
	}

	for i, n := range def.Nodes {
		if n.Settings.OnError == "errorOutput" && !errorPortUsed[n.ID] {
			v.add(SeverityWarning, CodeUnusedErrorOutput, fmt.Sprintf("nodes[%d].settings.onError", i),
				"errorOutput is set but the %q port is not connected; failed items will be dropped", PortError)
		}
	}
}

// endpoint resolves a connection endpoint. It reports false (without adding an
// issue) if the node exists but its type could not be resolved, because that
// was already reported on the node.
func (v *validator) endpoint(path, id string, infos map[string]TypeInfo, def *Definition) (TypeInfo, bool) {
	if info, ok := infos[id]; ok {
		return info, true
	}
	if !slices.ContainsFunc(def.Nodes, func(n Node) bool { return n.ID == id }) {
		v.add(SeverityError, CodeUnknownNode, path, "no node with id %q", id)
	}
	return TypeInfo{}, false
}

// equalsPrefix warns about n8n's "=" expression prefix: cocon expressions
// are {{ }} only, so "={{ x }}" renders as the string "=…".
func (v *validator) equalsPrefix(path string, val any) {
	switch t := val.(type) {
	case string:
		if rest, ok := strings.CutPrefix(strings.TrimSpace(t), "="); ok && strings.HasPrefix(strings.TrimSpace(rest), "{{") {
			v.add(SeverityWarning, CodeExpressionPrefix, path,
				`starts with "=": cocon expressions are {{ … }} without a prefix, so the "=" stays as text and the value becomes a string; remove the "="`)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			v.equalsPrefix(path+"."+k, t[k])
		}
	case []any:
		for i, e := range t {
			v.equalsPrefix(fmt.Sprintf("%s[%d]", path, i), e)
		}
	}
}
