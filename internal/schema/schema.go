// Package schema infers JSON Schemas (2020-12 subset) from output items
// (ENGINE.md §6.5): the shape the UI and the AI agent use for field pickers,
// autocomplete and design-time checks.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Limits keep inference cheap and the stored schemas small.
const (
	MaxItems      = 100 // items sampled per port (and elements per array)
	MaxDepth      = 8   // deeper values are described as {} (any)
	MaxProperties = 100 // properties per object; more are dropped and the schema marked truncated
)

// Schema is an inferred JSON Schema. Its JSON encoding is deterministic.
type Schema struct {
	Type       Types              `json:"type,omitempty"`
	Format     string             `json:"format,omitempty"`
	Properties map[string]*Schema `json:"properties,omitempty"`
	Required   []string           `json:"required,omitempty"`
	Items      *Schema            `json:"items,omitempty"`
	// Truncated marks objects with more than MaxProperties properties or
	// values deeper than MaxDepth: the schema is incomplete there.
	Truncated bool `json:"x-cocon-truncated,omitempty"`

	noFormat bool // a string did not match Format
}

// Types is a set of JSON Schema type names, encoded as a string when it has
// one element and as a sorted array otherwise.
type Types []string

// MarshalJSON implements json.Marshaler.
func (t Types) MarshalJSON() ([]byte, error) {
	if len(t) == 1 {
		return json.Marshal(t[0])
	}
	return json.Marshal([]string(t))
}

// UnmarshalJSON implements json.Unmarshaler.
func (t *Types) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*t = Types{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*t = many
	return nil
}

func (t Types) has(name string) bool { return slices.Contains(t, name) }

func (t *Types) add(name string) {
	if t.has(name) {
		return
	}
	*t = append(*t, name)
	slices.Sort(*t)
	// integer is a subset of number: keep only number when both occur.
	if t.has("number") && t.has("integer") {
		*t = slices.DeleteFunc(*t, func(s string) bool { return s == "integer" })
	}
}

// InferItems infers the schema of a port from its stored items
// ([{"json": {...}}, …], as written by the engine). Only the first MaxItems
// items are read. It returns nil for an empty port.
func InferItems(items []byte) (*Schema, error) {
	dec := json.NewDecoder(bytes.NewReader(items))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("schema: items: %w", err)
	}
	if tok != json.Delim('[') {
		return nil, errors.New("schema: items must be a JSON array")
	}
	var out *Schema
	for n := 0; n < MaxItems && dec.More(); n++ {
		var it struct {
			JSON any `json:"json"`
		}
		if err := dec.Decode(&it); err != nil {
			return nil, fmt.Errorf("schema: item %d: %w", n, err)
		}
		if it.JSON == nil {
			it.JSON = map[string]any{}
		}
		out = Merge(out, Infer(it.JSON))
	}
	return out, nil
}

// Infer returns the schema of one decoded JSON value (numbers as json.Number
// or Go numeric types).
func Infer(v any) *Schema { return infer(v, 0) }

func infer(v any, depth int) *Schema {
	if depth > MaxDepth {
		return &Schema{Truncated: true}
	}
	s := &Schema{}
	switch x := v.(type) {
	case nil:
		s.Type = Types{"null"}
	case bool:
		s.Type = Types{"boolean"}
	case string:
		s.Type = Types{"string"}
		if isDateTime(x) {
			s.Format = "date-time"
		} else {
			s.noFormat = true
		}
	case json.Number:
		if _, err := x.Int64(); err == nil || isIntegral(string(x)) {
			s.Type = Types{"integer"}
		} else {
			s.Type = Types{"number"}
		}
	case float64:
		s.Type = numberType(x == float64(int64(x)))
	case float32:
		s.Type = numberType(x == float32(int64(x)))
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		s.Type = Types{"integer"}
	case map[string]any:
		s.Type = Types{"object"}
		s.Properties = map[string]*Schema{}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for i, k := range keys {
			if i == MaxProperties {
				s.Truncated = true
				break
			}
			s.Properties[k] = infer(x[k], depth+1)
			s.Required = append(s.Required, k)
		}
	case []any:
		s.Type = Types{"array"}
		for i, e := range x {
			if i == MaxItems {
				break
			}
			s.Items = Merge(s.Items, infer(e, depth+1))
		}
	default:
		// Other Go values (structs, typed slices) through their JSON form.
		b, err := json.Marshal(x)
		if err != nil {
			return &Schema{}
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var generic any
		if err := dec.Decode(&generic); err != nil {
			return &Schema{}
		}
		return infer(generic, depth)
	}
	return s
}

func numberType(integral bool) Types {
	if integral {
		return Types{"integer"}
	}
	return Types{"number"}
}

// isIntegral reports integers beyond int64 written without fraction or exponent.
func isIntegral(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func isDateTime(s string) bool {
	if len(s) < 20 || len(s) > 40 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// Merge returns a schema that accepts the values of both: types are united,
// object properties merged (required only if required in both), array item
// schemas merged. Either side may be nil. The inputs are not modified.
func Merge(a, b *Schema) *Schema {
	if a == nil {
		return b.clone()
	}
	if b == nil {
		return a.clone()
	}
	out := a.clone()
	for _, t := range b.Type {
		out.Type.add(t)
	}
	out.Truncated = a.Truncated || b.Truncated

	// Format survives only if every checked string matched it.
	out.noFormat = a.noFormat || b.noFormat || (a.Format != "" && b.Format != "" && a.Format != b.Format)
	if out.Format == "" {
		out.Format = b.Format
	}
	if out.noFormat {
		out.Format = ""
	}

	switch {
	case a.Properties == nil:
		out.Properties, out.Required = cloneProps(b.Properties), slices.Clone(b.Required)
	case b.Properties != nil:
		for k, bs := range b.Properties {
			if len(out.Properties) >= MaxProperties && out.Properties[k] == nil {
				out.Truncated = true
				continue
			}
			out.Properties[k] = Merge(out.Properties[k], bs)
		}
		out.Required = slices.DeleteFunc(out.Required, func(k string) bool { return !slices.Contains(b.Required, k) })
	}
	switch {
	case a.Items == nil:
		out.Items = b.Items.clone()
	case b.Items != nil:
		out.Items = Merge(a.Items, b.Items)
	}
	return out
}

func (s *Schema) clone() *Schema {
	if s == nil {
		return nil
	}
	c := *s
	c.Type = slices.Clone(s.Type)
	c.Required = slices.Clone(s.Required)
	c.Properties = cloneProps(s.Properties)
	c.Items = s.Items.clone()
	return &c
}

func cloneProps(p map[string]*Schema) map[string]*Schema {
	if p == nil {
		return nil
	}
	out := make(map[string]*Schema, len(p))
	for k, v := range p {
		out[k] = v.clone()
	}
	return out
}

// Marshal encodes a schema (nil for a nil schema).
func Marshal(s *Schema) (json.RawMessage, error) {
	if s == nil {
		return nil, nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, errors.Join(errors.New("schema: encode"), err)
	}
	return b, nil
}
