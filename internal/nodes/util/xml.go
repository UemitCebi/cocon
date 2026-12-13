package util

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// maxXMLDepth bounds nesting when reading XML.
const maxXMLDepth = 100

// parseXML maps XML to JSON values: an element becomes an object with
// attributes as "@name", child elements by name (repeated ones as arrays)
// and text as "#text"; an element with only text becomes a string. The
// result is an object with the root element's name as its only key.
// encoding/xml resolves no external entities.
func parseXML(r io.Reader) (map[string]any, error) {
	dec := xml.NewDecoder(r)
	dec.Strict = true
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("no root element")
		}
		if err != nil {
			return nil, err
		}
		if start, ok := tok.(xml.StartElement); ok {
			v, err := parseElement(dec, start, 1)
			if err != nil {
				return nil, err
			}
			return map[string]any{start.Name.Local: v}, nil
		}
	}
}

func parseElement(dec *xml.Decoder, start xml.StartElement, depth int) (any, error) {
	if depth > maxXMLDepth {
		return nil, fmt.Errorf("nested deeper than %d elements", maxXMLDepth)
	}
	obj := map[string]any{}
	for _, a := range start.Attr {
		obj["@"+a.Name.Local] = a.Value
	}
	var txt strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			v, err := parseElement(dec, t, depth+1)
			if err != nil {
				return nil, err
			}
			// parseElement never returns an array, so an array here means
			// the element repeats.
			switch prev := obj[t.Name.Local].(type) {
			case nil:
				obj[t.Name.Local] = v
			case []any:
				obj[t.Name.Local] = append(prev, v)
			default:
				obj[t.Name.Local] = []any{prev, v}
			}
		case xml.CharData:
			txt.Write(t)
		case xml.EndElement:
			s := strings.TrimSpace(txt.String())
			if len(obj) == 0 {
				return s, nil
			}
			if s != "" {
				obj["#text"] = s
			}
			return obj, nil
		}
	}
}

var validName = func(s string) bool {
	if s == "" || strings.HasPrefix(strings.ToLower(s), "xml") {
		return false
	}
	for i, r := range s {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && (r == '-' || r == '.' || (r >= '0' && r <= '9')))
		if !ok {
			return false
		}
	}
	return true
}

// writeXML is the inverse of parseXML for a list of items.
func writeXML(w io.Writer, root, item string, objs []map[string]any) error {
	if !validName(root) || !validName(item) {
		return fmt.Errorf("invalid element names %q, %q", root, item)
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.EncodeToken(xml.StartElement{Name: xml.Name{Local: root}}); err != nil {
		return err
	}
	for _, o := range objs {
		if err := writeElement(enc, item, o); err != nil {
			return err
		}
	}
	if err := enc.EncodeToken(xml.EndElement{Name: xml.Name{Local: root}}); err != nil {
		return err
	}
	return enc.Flush()
}

func writeElement(enc *xml.Encoder, name string, v any) error {
	if !validName(name) {
		return fmt.Errorf("field %q is not a valid XML element name", name)
	}
	if arr, ok := v.([]any); ok {
		for _, e := range arr {
			if err := writeElement(enc, name, e); err != nil {
				return err
			}
		}
		return nil
	}
	start := xml.StartElement{Name: xml.Name{Local: name}}
	obj, isObj := v.(map[string]any)
	if !isObj {
		if err := enc.EncodeToken(start); err != nil {
			return err
		}
		if err := enc.EncodeToken(xml.CharData(text(v))); err != nil {
			return err
		}
		return enc.EncodeToken(start.End())
	}
	keys := slices.Sorted(maps.Keys(obj))
	for _, k := range keys {
		if a, ok := strings.CutPrefix(k, "@"); ok {
			if !validName(a) {
				return fmt.Errorf("attribute %q is not a valid XML name", a)
			}
			start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: a}, Value: text(obj[k])})
		}
	}
	if err := enc.EncodeToken(start); err != nil {
		return err
	}
	if t, ok := obj["#text"]; ok {
		if err := enc.EncodeToken(xml.CharData(text(t))); err != nil {
			return err
		}
	}
	for _, k := range keys {
		if strings.HasPrefix(k, "@") || k == "#text" {
			continue
		}
		if err := writeElement(enc, k, obj[k]); err != nil {
			return err
		}
	}
	return enc.EncodeToken(start.End())
}
