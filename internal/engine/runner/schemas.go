package runner

import (
	"encoding/json"

	"cocon.xebi.io/internal/schema"
)

// inferSchema returns the inferred JSON Schema of stored items, or nil for
// an empty port. Inference reads at most schema.MaxItems items and never
// fails a run: a schema that cannot be inferred is simply not stored.
func inferSchema(items json.RawMessage) json.RawMessage {
	s, err := schema.InferItems(items)
	if err != nil || s == nil {
		return nil
	}
	b, err := schema.Marshal(s)
	if err != nil {
		return nil
	}
	return b
}
