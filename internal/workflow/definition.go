// Package workflow defines the workflow definition format (docs/SPEC.md §5.2):
// parsing, canonical encoding, content-addressed version IDs and structural
// validation. It has no dependencies on the engine or the database.
package workflow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// SchemaVersion is the definition schema version this build writes. Older
// versions are upgraded on parse (see upgrades).
//
// History:
//   - 1: initial format.
//   - 2: credential references are objects ({"id": …}) instead of bare ids (ADR 0022).
const SchemaVersion = 2

// Definition is a workflow graph as stored in a version.
type Definition struct {
	SchemaVersion int            `json:"schemaVersion"`
	Name          string         `json:"name"`
	Nodes         []Node         `json:"nodes"`
	Connections   []Connection   `json:"connections"`
	Settings      Settings       `json:"settings"`
	UI            map[string]any `json:"ui,omitempty"`
	// CrystallizedFrom names the agent work the workflow was made from (ADR
	// 0045 step 3). Like the name it is not part of the version ID.
	CrystallizedFrom *CrystallizedFrom `json:"crystallizedFrom,omitempty"`
}

// CrystallizedFrom is the evidence behind a workflow: the task agents did
// step by step, and the succeeded traces of it. Trace IDs are local to a
// server; elsewhere they are simply unknown.
type CrystallizedFrom struct {
	Task   string   `json:"task"`
	Traces []string `json:"traces,omitempty"`
}

// MaxCrystallizedTraces bounds CrystallizedFrom.Traces.
const MaxCrystallizedTraces = 20

var taskPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._/-]{0,98}[a-z0-9])?$`)

// ValidTask reports whether s is a task name: like a workflow key segment,
// plus "/", "." and "_", at most 100 characters.
func ValidTask(s string) bool { return taskPattern.MatchString(s) }

// Node is one step of a workflow: an instance of a node type with parameters.
type Node struct {
	ID          string                   `json:"id"`
	Type        string                   `json:"type"` // "<namespace>.<name>@<version>", e.g. "http.request@1"
	Name        string                   `json:"name"`
	Params      map[string]any           `json:"params,omitempty"`
	Credentials map[string]CredentialRef `json:"credentials,omitempty"` // slot -> credential
	Settings    NodeSettings             `json:"settings"`
}

// CredentialRef points a node's credential slot at a stored credential. It is
// an object so that fields can be added without changing the format (ADR
// 0022). Stored definitions use ID. Source files may use Name instead (a
// credential of the project); deploy resolves it to the ID (ADR 0027).
type CredentialRef struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// Connection is a directed edge from an output port to an input port.
type Connection struct {
	From     string `json:"from"`
	FromPort string `json:"fromPort"`
	To       string `json:"to"`
	ToPort   string `json:"toPort"`
}

// MaxRegressedAfter bounds Settings.RegressedAfter.
const MaxRegressedAfter = 20

// Settings apply to the whole workflow.
type Settings struct {
	Timezone string `json:"timezone,omitempty"` // IANA name; default UTC
	SaveData string `json:"saveData,omitempty"` // all | errorsOnly | none; default all
	Timeout  string `json:"timeout,omitempty"`  // execution deadline, Go duration; default 1h
	// ErrorWorkflow is the ID of a workflow in the same project that is
	// started when an execution fails (ADR 0024).
	ErrorWorkflow string `json:"errorWorkflow,omitempty"`
	// RegressedAfter is how many failed runs in a row flag a workflow that
	// does an agent task as regressed (ADR 0045); default 1.
	RegressedAfter int `json:"regressedAfter,omitempty"`
	// Vars are execution variables, available as `vars` in expressions and
	// immutable during an execution (ENGINE.md §6.3). Static values for now.
	Vars map[string]any `json:"vars,omitempty"`
}

// NodeSettings control error handling and execution of a single node.
type NodeSettings struct {
	OnError   string `json:"onError,omitempty"`   // stop | continue | errorOutput; default stop
	Retry     *Retry `json:"retry,omitempty"`     // nil: no retries
	Timeout   string `json:"timeout,omitempty"`   // Go duration; default 5m
	AlwaysRun bool   `json:"alwaysRun,omitempty"` // run even with zero input items (RunPolicy Always)
}

// Retry is the retry policy for retryable node errors.
type Retry struct {
	MaxAttempts  int    `json:"maxAttempts"`            // total attempts incl. the first, 1..10
	Backoff      string `json:"backoff,omitempty"`      // fixed | exponential; default exponential
	InitialDelay string `json:"initialDelay,omitempty"` // Go duration; default 1s
	MaxDelay     string `json:"maxDelay,omitempty"`     // Go duration; default 1m
}

// upgrades holds the definition upgrade chain: upgrades[v] turns a raw
// schemaVersion v document into a v+1 document. Stored versions are never
// rewritten; they are upgraded in memory on load (ADR 0022). Defaults are
// frozen per schemaVersion: changing one needs a new schemaVersion whose
// upgrade writes the old value in explicitly.
var upgrades = map[int]func(json.RawMessage) (json.RawMessage, error){
	1: upgradeV1,
}

// upgradeV1 turns credential references from "slot": "<id>" into
// "slot": {"id": "<id>"}.
func upgradeV1(data json.RawMessage) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	nodes, _ := doc["nodes"].([]any)
	for _, n := range nodes {
		node, _ := n.(map[string]any)
		creds, _ := node["credentials"].(map[string]any)
		for slot, ref := range creds {
			if id, ok := ref.(string); ok {
				creds[slot] = map[string]any{"id": id}
			}
		}
	}
	doc["schemaVersion"] = 2
	return json.Marshal(doc)
}

// Parse decodes a definition strictly: unknown fields are rejected and numbers
// in params are kept exact (json.Number), so large integer IDs survive.
// Documents of an older schemaVersion are upgraded first.
func Parse(data []byte) (*Definition, error) {
	var head struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("workflow: parse definition: %w", err)
	}
	for v := head.SchemaVersion; v < SchemaVersion; v++ {
		up, ok := upgrades[v]
		if v < 1 {
			ok = false
		}
		if !ok {
			return nil, fmt.Errorf("workflow: unsupported schemaVersion %d (want %d)", head.SchemaVersion, SchemaVersion)
		}
		next, err := up(data)
		if err != nil {
			return nil, fmt.Errorf("workflow: upgrade schemaVersion %d: %w", v, err)
		}
		data = next
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var def Definition
	if err := dec.Decode(&def); err != nil {
		return nil, fmt.Errorf("workflow: parse definition: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("workflow: parse definition: trailing data after JSON object")
	}
	if def.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("workflow: unsupported schemaVersion %d (want %d)", def.SchemaVersion, SchemaVersion)
	}
	return &def, nil
}

// Canonical returns the whole definition in canonical JSON (CanonicalJSON):
// two definitions with the same content produce identical bytes.
func (d *Definition) Canonical() ([]byte, error) {
	return CanonicalJSON(d)
}

// Content returns the executable content of the definition in canonical JSON:
// schemaVersion, nodes (sorted by id), connections (in order, which is
// meaningful: fan-in concatenation follows it) and settings. The workflow name,
// the ui layout and crystallizedFrom are not part of it, so renaming a workflow
// or moving nodes does not make a new version (ADR 0022). Content parses as a
// definition without them.
func (d *Definition) Content() ([]byte, error) {
	nodes := slices.Clone(d.Nodes)
	slices.SortStableFunc(nodes, func(a, b Node) int { return strings.Compare(a.ID, b.ID) })
	return CanonicalJSON(struct {
		SchemaVersion int          `json:"schemaVersion"`
		Nodes         []Node       `json:"nodes"`
		Connections   []Connection `json:"connections"`
		Settings      Settings     `json:"settings"`
	}{d.SchemaVersion, nodes, d.Connections, d.Settings})
}

// VersionID returns the content address of the definition: "sha256:<hex>" of
// Content (ADR 0009, ADR 0022). It is computed when a version is written and
// stored with it; loading a version never recomputes it.
func (d *Definition) VersionID() (string, error) {
	b, err := d.Content()
	if err != nil {
		return "", err
	}
	return ContentID(b), nil
}

// ContentID is the version ID of canonical content bytes.
func ContentID(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}
