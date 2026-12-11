package sdk

import (
	"bytes"
	"encoding/json"
)

// DecodeJSON decodes data into v and keeps numbers exact: inside
// interface values (such as Item.JSON) they become json.Number instead of
// float64, so integer IDs above 2^53 survive a round trip. Nodes should use it
// for anything they read back from persisted JSON, most notably In.State().
func DecodeJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}
