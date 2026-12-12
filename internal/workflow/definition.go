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
)

// SchemaVersion is the only definition schema version this build understands.
const SchemaVersion = 1

// Definition is a workflow graph as stored in a version.
type Definition struct {
	SchemaVersion int            `json:"schemaVersion"`
	Name          string         `json:"name"`
	Nodes         []Node         `json:"nodes"`
	Connections   []Connection   `json:"connections"`
	Settings      Settings       `json:"settings"`
	UI            map[string]any `json:"ui,omitempty"`
}

// Node is one step of a workflow: an instance of a node type with parameters.
type Node struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"` // "<namespace>.<name>@<version>", e.g. "http.request@1"
	Name        string            `json:"name"`
	Params      map[string]any    `json:"params,omitempty"`
	Credentials map[string]string `json:"credentials,omitempty"` // slot -> credential id
	Settings    NodeSettings      `json:"settings"`
}

// Connection is a directed edge from an output port to an input port.
type Connection struct {
	From     string `json:"from"`
	FromPort string `json:"fromPort"`
	To       string `json:"to"`
	ToPort   string `json:"toPort"`
}

// Settings apply to the whole workflow.
type Settings struct {
	Timezone string `json:"timezone,omitempty"` // IANA name; default UTC
	SaveData string `json:"saveData,omitempty"` // all | errorsOnly | none; default all
	Timeout  string `json:"timeout,omitempty"`  // execution deadline, Go duration; default 1h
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

// Parse decodes a definition strictly: unknown fields are rejected and numbers
// in params are kept exact (json.Number), so large integer IDs survive.
func Parse(data []byte) (*Definition, error) {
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

// Canonical returns the canonical JSON encoding: struct fields in declaration
// order, map keys sorted, no insignificant whitespace. Two definitions with
// the same content always produce identical bytes.
func (d *Definition) Canonical() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, fmt.Errorf("workflow: encode definition: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// VersionID returns the content address of the definition: "sha256:<hex>" of
// its canonical encoding (ADR 0009).
func (d *Definition) VersionID() (string, error) {
	b, err := d.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
