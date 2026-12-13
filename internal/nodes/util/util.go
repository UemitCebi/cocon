// Package util holds utility nodes: Date & Time, Extract from File, Convert
// to File, Crypto and Compression (slice 2c).
package util

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"time"

	"cocon.xebi.io/pkg/sdk"
)

// All returns the utility node types.
func All() []sdk.Node {
	return []sdk.Node{DateTime{}, ExtractFromFile{}, ConvertToFile{}, Crypto{}, Compression{}}
}

// CredentialTypes returns the credential types the utility nodes use.
func CredentialTypes() []sdk.CredentialType {
	return []sdk.CredentialType{
		{Type: "hmacSecret", DisplayName: "HMAC Secret", Fields: []sdk.CredentialField{
			{Name: "secret", DisplayName: "Secret", Secret: true, Required: true},
		}},
	}
}

var mainPort = []sdk.Port{{Name: "main"}}

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// with returns a copy of the item with field set; binary data is kept.
func with(it sdk.Item, field string, v any) sdk.Item {
	j := make(map[string]any, len(it.JSON)+1)
	maps.Copy(j, it.JSON)
	j[field] = v
	return sdk.Item{JSON: j, Binary: it.Binary}
}

// text renders a value as text: strings as they are, numbers in JSON form,
// times in RFC 3339, everything else as JSON.
func text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case time.Time:
		return t.Format(time.RFC3339Nano)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int, int64:
		return fmt.Sprint(t)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// binary returns the item's binary data of a name.
func binary(it sdk.Item, name string) (sdk.BlobRef, error) {
	ref, ok := it.Binary[name]
	if !ok {
		return sdk.BlobRef{}, sdk.Permanent(fmt.Errorf("the item has no binary data %q", name))
	}
	return ref, nil
}

// orDefault returns s, or def if s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
