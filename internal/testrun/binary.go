package testrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// BinaryKey is the reserved item field that carries binary data in
// fixtures: in pinned items it gives the content, in expected items what
// the binary data must look like, and in observed items it describes the
// node's binary data (ADR 0042).
const BinaryKey = "$binary"

// MaxPinnedBinary bounds the decoded size of all binary data pinned by one
// fixture: the bytes travel inside the test copy of the workflow.
const MaxPinnedBinary = 1 << 20

// BinarySpec is one named binary data entry of a fixture item. Pinned
// entries need content (text or base64); expected entries assert only the
// fields they set.
type BinarySpec struct {
	// Text is UTF-8 content; Base64 is content in standard base64.
	Text     *string `json:"text,omitempty"`
	Base64   *string `json:"base64,omitempty"`
	FileName string  `json:"fileName,omitempty"`
	MimeType string  `json:"mimeType,omitempty"`
	// Size is only used in expectations.
	Size *int64 `json:"size,omitempty"`
}

func (b BinarySpec) hasContent() bool { return b.Text != nil || b.Base64 != nil }

// content returns the decoded bytes.
func (b BinarySpec) content() ([]byte, error) {
	switch {
	case b.Text != nil && b.Base64 != nil:
		return nil, errors.New("give text or base64, not both")
	case b.Text != nil:
		return []byte(*b.Text), nil
	case b.Base64 != nil:
		c, err := base64.StdEncoding.DecodeString(*b.Base64)
		if err != nil {
			return nil, fmt.Errorf("base64: %w", err)
		}
		return c, nil
	}
	return nil, nil
}

// parseBinary reads the $binary field of an item: binary data name → spec.
func parseBinary(v any) (map[string]BinarySpec, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var specs map[string]BinarySpec
	if err := strictDecode(b, &specs); err != nil {
		return nil, fmt.Errorf("%s must map names to {text|base64, fileName, mimeType}: %w", BinaryKey, err)
	}
	if specs == nil {
		return nil, fmt.Errorf("%s must be an object", BinaryKey)
	}
	for name, s := range specs {
		if name == "" {
			return nil, fmt.Errorf("%s: empty name", BinaryKey)
		}
		if _, err := s.content(); err != nil {
			return nil, fmt.Errorf("%s.%s: %w", BinaryKey, name, err)
		}
	}
	return specs, nil
}

// splitBinary returns the item without its $binary field, and that field.
func splitBinary(it map[string]any) (map[string]any, any, bool) {
	v, ok := it[BinaryKey]
	if !ok {
		return it, nil, false
	}
	rest := maps.Clone(it)
	delete(rest, BinaryKey)
	return rest, v, true
}

// checkPinnedBinary validates the binary data of pinned items and bounds
// its decoded total.
func checkPinnedBinary(pin map[string]map[string][]map[string]any) error {
	total := 0
	for _, node := range slices.Sorted(maps.Keys(pin)) {
		for _, port := range slices.Sorted(maps.Keys(pin[node])) {
			for i, it := range pin[node][port] {
				v, ok := it[BinaryKey]
				if !ok {
					continue
				}
				where := fmt.Sprintf("pin.%s.%s[%d]", node, port, i)
				specs, err := parseBinary(v)
				if err != nil {
					return fmt.Errorf("%s: %w", where, err)
				}
				for name, s := range specs {
					if !s.hasContent() {
						return fmt.Errorf("%s: %s.%s needs text or base64", where, BinaryKey, name)
					}
					if s.Size != nil {
						return fmt.Errorf("%s: %s.%s: size is only used in expectations", where, BinaryKey, name)
					}
					c, _ := s.content()
					total += len(c)
				}
			}
		}
	}
	if total > MaxPinnedBinary {
		return fmt.Errorf("pin: binary data is %d bytes, at most %d", total, MaxPinnedBinary)
	}
	return nil
}

// checkExpectedBinary validates $binary in expected items.
func checkExpectedBinary(e Expect) error {
	for _, node := range slices.Sorted(maps.Keys(e.Nodes)) {
		ports := e.Nodes[node].Ports
		for _, port := range slices.Sorted(maps.Keys(ports)) {
			for i, it := range ports[port].Items {
				if v, ok := it[BinaryKey]; ok {
					if _, err := parseBinary(v); err != nil {
						return fmt.Errorf("expect.nodes.%s.%s.items[%d]: %w", node, port, i, err)
					}
				}
			}
		}
	}
	return nil
}

// inputHasBinary reports whether trigger input items use $binary, which is
// not supported: triggers cannot be pinned.
func inputHasBinary(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var one map[string]json.RawMessage
	if json.Unmarshal(raw, &one) == nil {
		_, ok := one[BinaryKey]
		return ok
	}
	var many []map[string]json.RawMessage
	if json.Unmarshal(raw, &many) == nil {
		for _, it := range many {
			if _, ok := it[BinaryKey]; ok {
				return true
			}
		}
	}
	return false
}

// observedBinary is the $binary field of an observed item: name →
// {id, size, fileName, mimeType}.
func observedBinary(refs map[string]blobRef) map[string]any {
	out := make(map[string]any, len(refs))
	for name, r := range refs {
		m := map[string]any{"id": r.ID, "size": json.Number(fmt.Sprint(r.Size))}
		if r.FileName != "" {
			m["fileName"] = r.FileName
		}
		if r.MimeType != "" {
			m["mimeType"] = r.MimeType
		}
		out[name] = m
	}
	return out
}

type blobRef struct {
	ID       string `json:"id"`
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
	FileName string `json:"fileName"`
}

// matchBinary compares expected binary data with an observed item's
// $binary field; exact also requires the same names. It returns a reason
// or "".
func matchBinary(want any, got any, exact bool) string {
	specs, err := parseBinary(want)
	if err != nil {
		return err.Error()
	}
	gotMap, _ := got.(map[string]any)
	if exact && len(gotMap) != len(specs) {
		return fmt.Sprintf("binary data %s, want %s", names(gotMap), names(specs))
	}
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		s := specs[name]
		g, ok := gotMap[name].(map[string]any)
		if !ok {
			return fmt.Sprintf("no binary data %q (has %s)", name, names(gotMap))
		}
		if s.FileName != "" && g["fileName"] != s.FileName {
			return fmt.Sprintf("binary data %q: fileName %v, want %q", name, g["fileName"], s.FileName)
		}
		if s.MimeType != "" && g["mimeType"] != s.MimeType {
			return fmt.Sprintf("binary data %q: mimeType %v, want %q", name, g["mimeType"], s.MimeType)
		}
		if s.Size != nil && g["size"] != json.Number(fmt.Sprint(*s.Size)) {
			return fmt.Sprintf("binary data %q: size %v, want %d", name, g["size"], *s.Size)
		}
		if s.hasContent() {
			c, _ := s.content()
			sum := sha256.Sum256(c)
			if g["id"] != "sha256:"+hex.EncodeToString(sum[:]) {
				return fmt.Sprintf("binary data %q: content differs (size %v, want %d)", name, g["size"], len(c))
			}
		}
	}
	return ""
}

func names[V any](m map[string]V) string {
	if len(m) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(maps.Keys(m)), ", ")
}
