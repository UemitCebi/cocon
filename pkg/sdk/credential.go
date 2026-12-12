package sdk

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
)

// ErrNoCredential is returned by Input.Credential when no credential is
// assigned to the slot.
var ErrNoCredential = errors.New("no credential assigned")

// CredentialSlot is a named place for a credential on a node, e.g. "auth".
type CredentialSlot struct {
	Name     string   `json:"name"`
	Types    []string `json:"types"` // accepted credential types
	Required bool     `json:"required,omitempty"`
}

// CredentialField describes one field of a credential type.
type CredentialField struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	// Secret fields are write-only through the API and redacted from errors.
	Secret   bool `json:"secret,omitempty"`
	Required bool `json:"required,omitempty"`
}

// CredentialType describes a kind of credential (ENGINE.md §7.1).
type CredentialType struct {
	Type        string            `json:"type"` // "httpBearer"
	DisplayName string            `json:"displayName"`
	Fields      []CredentialField `json:"fields"`
}

// Validate checks data against the type: required fields set, no unknown
// fields, scalar values only.
func (t CredentialType) Validate(data map[string]any) error {
	known := make(map[string]bool, len(t.Fields))
	var errs []error
	for _, f := range t.Fields {
		known[f.Name] = true
		v, ok := data[f.Name]
		if f.Required && (!ok || v == nil || v == "") {
			errs = append(errs, fmt.Errorf("field %s is required", f.Name))
		}
	}
	for k, v := range data {
		if !known[k] {
			errs = append(errs, fmt.Errorf("unknown field %s", k))
			continue
		}
		switch v.(type) {
		case nil, string, bool, float64, json.Number, int, int64:
		default:
			errs = append(errs, fmt.Errorf("field %s must be a string, number or boolean", k))
		}
	}
	return errors.Join(errs...)
}

// SecretValues returns the non-empty string values of secret fields, for
// redaction.
func (t CredentialType) SecretValues(data map[string]any) []string {
	var out []string
	for _, f := range t.Fields {
		if s, ok := data[f.Name].(string); ok && f.Secret && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Credential is a decrypted credential handed to a node. Never put its
// values into items or errors.
type Credential struct {
	ID   string
	Type string
	data map[string]any
}

// NewCredential builds a credential (used by the engine and tests).
func NewCredential(id, typ string, data map[string]any) Credential {
	return Credential{ID: id, Type: typ, data: maps.Clone(data)}
}

// String returns a field as a string ("" if missing).
func (c Credential) String(field string) string {
	switch v := c.data[field].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// Decode decodes the credential's fields into dst (via JSON, exact numbers).
func (c Credential) Decode(dst any) error {
	b, err := json.Marshal(c.data)
	if err != nil {
		return err
	}
	return DecodeJSON(b, dst)
}

// GoString hides the data from %#v; String-like printing of a Credential
// must never reveal secrets.
func (c Credential) GoString() string {
	return fmt.Sprintf("sdk.Credential{ID:%q, Type:%q}", c.ID, c.Type)
}

// Format makes %v and %+v print only ID and type.
func (c Credential) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "credential %s (%s)", c.ID, c.Type)
}
