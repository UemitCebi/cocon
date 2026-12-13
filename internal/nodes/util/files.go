package util

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// maxExtractBytes bounds how much of a file Extract from File reads; the
// items it produces must fit the per-port output limit anyway.
const maxExtractBytes = 16 << 20

// ExtractFromFile reads a CSV, JSON, XML or text file (binary data) into items.
type ExtractFromFile struct{}

func (ExtractFromFile) Describe() sdk.Description {
	return sdk.Description{Type: "util.extractFromFile", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Extract from File", Category: "transform",
		Description: "Reads binary data as CSV (one item per row), JSON (an array becomes items), XML or text.",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Params: schema(`{"type":"object","required":["format"],"properties":{
			"format":{"enum":["csv","json","xml","text"]},
			"binaryField":{"type":"string","default":"data"},
			"delimiter":{"type":"string","default":",","description":"csv: one character; \\t for tab"},
			"header":{"type":"boolean","default":true,"description":"csv: the first row names the columns (else col1, col2, …)"},
			"field":{"type":"string","default":"data","description":"json values that are not objects, xml and text are written to this field"}},
			"additionalProperties":false}`)}
}

type fileParams struct {
	Format      string `json:"format"`
	BinaryField string `json:"binaryField"`
	Delimiter   string `json:"delimiter"`
	Header      *bool  `json:"header"`
	Field       string `json:"field"`
	FileName    string `json:"fileName"`
	RootName    string `json:"rootName"`
	ItemName    string `json:"itemName"`
}

func readParams(in sdk.Input, i int, names ...string) (fileParams, error) {
	var p fileParams
	for _, n := range names {
		var err error
		if i < 0 {
			err = in.NodeParamInto(n, fileParamPtr(&p, n))
		} else {
			err = in.ParamInto(n, i, fileParamPtr(&p, n))
		}
		if err != nil {
			return p, sdk.Permanent(err)
		}
	}
	p.BinaryField = orDefault(p.BinaryField, "data")
	p.Field = orDefault(p.Field, "data")
	return p, nil
}

func fileParamPtr(p *fileParams, name string) any {
	return map[string]any{"format": &p.Format, "binaryField": &p.BinaryField, "delimiter": &p.Delimiter, "header": &p.Header,
		"field": &p.Field, "fileName": &p.FileName, "rootName": &p.RootName, "itemName": &p.ItemName}[name]
}

func (p fileParams) delimiter() (rune, error) {
	d := p.Delimiter
	if d == "" {
		return ',', nil
	}
	if d == `\t` {
		return '\t', nil
	}
	r := []rune(d)
	if len(r) != 1 || r[0] == '"' || r[0] == '\n' || r[0] == '\r' {
		return 0, sdk.Permanent(fmt.Errorf("delimiter must be one character, got %q", d))
	}
	return r[0], nil
}

func (ExtractFromFile) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		p, err := readParams(in, i, "format", "binaryField", "delimiter", "header", "field")
		if err != nil {
			return nil, err
		}
		ref, err := binary(it, p.BinaryField)
		if err != nil {
			return nil, err
		}
		rc, err := sdk.OpenBlob(ctx, in, ref)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rc.Close() }()
		data, err := io.ReadAll(io.LimitReader(rc, maxExtractBytes+1))
		if err != nil {
			return nil, sdk.Retryable(err)
		}
		if len(data) > maxExtractBytes {
			return nil, sdk.Permanent(fmt.Errorf("file larger than %d MiB", maxExtractBytes>>20))
		}
		data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // UTF-8 byte order mark
		items, err := extract(p, data)
		if err != nil {
			return nil, sdk.Permanent(fmt.Errorf("%s: %w", p.Format, err))
		}
		return items, nil
	})
}

func extract(p fileParams, data []byte) ([]sdk.Item, error) {
	switch p.Format {
	case "csv":
		return extractCSV(p, data)
	case "json":
		var v any
		if err := sdk.DecodeJSON(data, &v); err != nil {
			return nil, err
		}
		if arr, ok := v.([]any); ok {
			items := make([]sdk.Item, len(arr))
			for k, e := range arr {
				if obj, isObj := e.(map[string]any); isObj {
					items[k] = sdk.NewItem(obj)
				} else {
					items[k] = sdk.NewItem(map[string]any{p.Field: e})
				}
			}
			return items, nil
		}
		if obj, ok := v.(map[string]any); ok {
			return []sdk.Item{sdk.NewItem(obj)}, nil
		}
		return []sdk.Item{sdk.NewItem(map[string]any{p.Field: v})}, nil
	case "xml":
		v, err := parseXML(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		return []sdk.Item{sdk.NewItem(map[string]any{p.Field: v})}, nil
	case "text":
		return []sdk.Item{sdk.NewItem(map[string]any{p.Field: string(data)})}, nil
	}
	return nil, fmt.Errorf("unknown format %q", p.Format)
}

func extractCSV(p fileParams, data []byte) ([]sdk.Item, error) {
	delim, err := p.delimiter()
	if err != nil {
		return nil, err
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = delim
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	header := p.Header == nil || *p.Header
	var names []string
	if header && len(rows) > 0 {
		names, rows = rows[0], rows[1:]
	}
	items := make([]sdk.Item, 0, len(rows))
	for _, row := range rows {
		obj := make(map[string]any, len(row))
		for c, v := range row {
			name := "col" + strconv.Itoa(c+1)
			if c < len(names) && names[c] != "" {
				name = names[c]
			}
			obj[name] = v
		}
		items = append(items, sdk.NewItem(obj))
	}
	return items, nil
}

// ConvertToFile writes all input items into one CSV, JSON, XML or text file.
type ConvertToFile struct{}

func (ConvertToFile) Describe() sdk.Description {
	return sdk.Description{Type: "util.convertToFile", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Convert to File", Category: "transform",
		Description: "Writes all items into one file (binary data): CSV (one row per item), a JSON array, XML or text lines.",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Params: schema(`{"type":"object","required":["format"],"properties":{
			"format":{"enum":["csv","json","xml","text"]},
			"binaryField":{"type":"string","default":"data"},
			"fileName":{"type":"string","description":"default data.<format>"},
			"delimiter":{"type":"string","default":","},
			"header":{"type":"boolean","default":true},
			"field":{"type":"string","default":"data","description":"text: the field written as one line per item"},
			"rootName":{"type":"string","default":"items","description":"xml root element"},
			"itemName":{"type":"string","default":"item","description":"xml element per item"}},
			"additionalProperties":false}`)}
}

var mimeTypes = map[string]string{"csv": "text/csv", "json": "application/json", "xml": "application/xml", "text": "text/plain"}

func (ConvertToFile) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	p, err := readParams(in, -1, "format", "binaryField", "fileName", "delimiter", "header", "field", "rootName", "itemName")
	if err != nil {
		return err
	}
	var objs []map[string]any
	var lineage []sdk.ItemRef
	for i, it := range in.Items("main") {
		objs = append(objs, it.JSON)
		lineage = append(lineage, sdk.ItemRef{Port: "main", Index: i})
	}
	if len(objs) == 0 {
		return nil
	}
	var buf bytes.Buffer
	switch p.Format {
	case "csv":
		err = writeCSV(&buf, p, objs)
	case "json":
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		err = enc.Encode(objs)
	case "xml":
		err = writeXML(&buf, orDefault(p.RootName, "items"), orDefault(p.ItemName, "item"), objs)
	case "text":
		for _, o := range objs {
			buf.WriteString(text(o[p.Field]))
			buf.WriteByte('\n')
		}
	default:
		err = fmt.Errorf("unknown format %q", p.Format)
	}
	if err != nil {
		return sdk.Permanent(fmt.Errorf("%s: %w", p.Format, err))
	}
	name := p.FileName
	if name == "" {
		ext := p.Format
		if ext == "text" {
			ext = "txt"
		}
		name = "data." + ext
	}
	ref, err := sdk.PutBlob(ctx, in, &buf, sdk.BlobMeta{MimeType: mimeTypes[p.Format], FileName: name})
	if err != nil {
		return err
	}
	out.Emit("main", sdk.Item{JSON: map[string]any{"fileName": name, "items": len(objs)},
		Binary: map[string]sdk.BlobRef{p.BinaryField: ref}, Lineage: lineage})
	return nil
}

// writeCSV: columns are the union of the items' fields in order of first
// appearance; objects and arrays are written as JSON.
func writeCSV(w io.Writer, p fileParams, objs []map[string]any) error {
	delim, err := p.delimiter()
	if err != nil {
		return err
	}
	var cols []string
	seen := map[string]bool{}
	for _, o := range objs {
		keys := make([]string, 0, len(o))
		for k := range o {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys) // map order is random; new keys of one item are sorted
		for _, k := range keys {
			seen[k] = true
			cols = append(cols, k)
		}
	}
	cw := csv.NewWriter(w)
	cw.Comma = delim
	if p.Header == nil || *p.Header {
		if err := cw.Write(cols); err != nil {
			return err
		}
	}
	for _, o := range objs {
		row := make([]string, len(cols))
		for c, k := range cols {
			row[c] = csvSafe(text(o[k]))
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// csvSafe defuses spreadsheet formulas (CSV injection): a cell starting
// with = + - @ or a control character gets a leading apostrophe, unless it
// is a number.
func csvSafe(s string) string {
	if s == "" || !strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return s
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return s
	}
	return "'" + s
}
