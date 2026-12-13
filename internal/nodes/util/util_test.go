package util

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func run(t *testing.T, n sdk.Node, in *sdktest.Input) []sdk.Item {
	t.Helper()
	out, err := sdktest.Run(context.Background(), n, in)
	if err != nil {
		t.Fatal(err)
	}
	return out.Ports["main"]
}

func runErr(t *testing.T, n sdk.Node, in *sdktest.Input) error {
	t.Helper()
	_, err := sdktest.Run(context.Background(), n, in)
	if err == nil {
		t.Fatal("want an error")
	}
	return err
}

// file returns an input holding one item with binary data "data".
func file(t *testing.T, content, name string, params map[string]any) *sdktest.Input {
	t.Helper()
	in := &sdktest.Input{Params: params}
	ref, err := in.PutBlob(context.Background(), strings.NewReader(content), sdk.BlobMeta{FileName: name})
	if err != nil {
		t.Fatal(err)
	}
	in.Ports = map[string][]sdk.Item{"main": {{JSON: map[string]any{"keep": "me"}, Binary: map[string]sdk.BlobRef{"data": ref}}}}
	return in
}

func blob(t *testing.T, in *sdktest.Input, it sdk.Item, name string) string {
	t.Helper()
	ref, ok := it.Binary[name]
	if !ok {
		t.Fatalf("no binary %q in %v", name, it.Binary)
	}
	return string(in.Blobs[ref.ID])
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDateTime(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		want   any
	}{
		{"iso to pattern", map[string]any{"operation": "format", "value": "2026-03-29T01:30:00Z", "format": "EEE, dd.MM.yyyy HH:mm z", "timezone": "Europe/Berlin"}, "Sun, 29.03.2026 03:30 CEST"},
		{"unix", map[string]any{"operation": "format", "value": "2026-01-02T03:04:05Z", "format": "unix"}, json.Number("1767323045")},
		{"parse pattern", map[string]any{"operation": "format", "value": "02/01/2026 3:04 PM", "inputFormat": "dd/MM/yyyy h:mm a"}, "2026-01-02T15:04:00Z"},
		{"add month clamps nothing", map[string]any{"operation": "add", "value": "2026-01-31T00:00:00Z", "amount": 1, "unit": "months"}, "2026-03-03T00:00:00Z"},
		{"subtract hours", map[string]any{"operation": "subtract", "value": "2026-01-01T00:00:00Z", "amount": 2, "unit": "hours"}, "2025-12-31T22:00:00Z"},
		{"start of iso week", map[string]any{"operation": "startOf", "value": "2026-12-13T15:00:00Z", "unit": "weeks"}, "2026-12-07T00:00:00Z"},
		{"diff days", map[string]any{"operation": "diff", "value": "2026-01-01T00:00:00Z", "to": "2026-01-11T12:00:00Z", "unit": "days"}, json.Number("10.5")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			items := run(t, DateTime{}, &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{"a": 1})}, Params: c.params})
			if len(items) != 1 {
				t.Fatalf("items = %v", items)
			}
			got := items[0].JSON["date"]
			if f, ok := got.(float64); ok {
				got = json.Number(jsonOf(t, f))
			}
			if n, ok := got.(int64); ok {
				got = json.Number(jsonOf(t, n))
			}
			if jsonOf(t, got) != jsonOf(t, c.want) {
				t.Errorf("date = %#v, want %#v", got, c.want)
			}
			if items[0].JSON["a"] == nil {
				t.Error("input fields dropped")
			}
		})
	}
}

func TestExtractCSV(t *testing.T) {
	in := file(t, "\xef\xbb\xbfname;city\nAda;\"Lon;don\"\nBob;Paris\n", "people.csv", map[string]any{"format": "csv", "delimiter": ";"})
	items := run(t, ExtractFromFile{}, in)
	if got := jsonOf(t, []any{items[0].JSON, items[1].JSON}); got != `[{"city":"Lon;don","name":"Ada"},{"city":"Paris","name":"Bob"}]` {
		t.Errorf("rows = %s", got)
	}
	if len(items[0].Lineage) != 1 {
		t.Errorf("lineage = %v", items[0].Lineage)
	}
	in = file(t, "a,b,c\n", "x.csv", map[string]any{"format": "csv", "header": false})
	if got := jsonOf(t, run(t, ExtractFromFile{}, in)[0].JSON); got != `{"col1":"a","col2":"b","col3":"c"}` {
		t.Errorf("headerless = %s", got)
	}
}

func TestExtractJSONXMLText(t *testing.T) {
	items := run(t, ExtractFromFile{}, file(t, `[{"id":12345678901234567890},3]`, "a.json", map[string]any{"format": "json"}))
	if got := jsonOf(t, []any{items[0].JSON, items[1].JSON}); got != `[{"id":12345678901234567890},{"data":3}]` {
		t.Errorf("json = %s", got)
	}
	items = run(t, ExtractFromFile{}, file(t, `<?xml version="1.0"?><order id="7"><line>a</line><line sku="x">b</line><note> hi </note></order>`, "o.xml",
		map[string]any{"format": "xml"}))
	if got := jsonOf(t, items[0].JSON); got != `{"data":{"order":{"@id":"7","line":["a",{"#text":"b","@sku":"x"}],"note":"hi"}}}` {
		t.Errorf("xml = %s", got)
	}
	items = run(t, ExtractFromFile{}, file(t, "hello\n", "a.txt", map[string]any{"format": "text", "field": "body"}))
	if items[0].JSON["body"] != "hello\n" {
		t.Errorf("text = %v", items[0].JSON)
	}
	// Entities beyond the predefined ones are rejected, not resolved.
	_ = runErr(t, ExtractFromFile{}, file(t, `<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><a>&x;</a>`, "e.xml", map[string]any{"format": "xml"}))
	deep := strings.Repeat("<a>", maxXMLDepth+1) + strings.Repeat("</a>", maxXMLDepth+1)
	if err := runErr(t, ExtractFromFile{}, file(t, deep, "d.xml", map[string]any{"format": "xml"})); !strings.Contains(err.Error(), "nested") {
		t.Errorf("deep xml: %v", err)
	}
	if err := runErr(t, ExtractFromFile{}, file(t, "x", "a", map[string]any{"format": "csv", "binaryField": "nope"})); !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("missing binary: %v", err)
	}
}

func TestConvertToFile(t *testing.T) {
	items := sdktest.Items(map[string]any{"b": 1, "a": "=cmd()"}, map[string]any{"a": "x", "c": map[string]any{"k": true}, "n": "-5"})
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: map[string]any{"format": "csv"}}
	out := run(t, ConvertToFile{}, in)
	if len(out) != 1 || out[0].JSON["items"] != 2 || out[0].Binary["data"].FileName != "data.csv" || out[0].Binary["data"].MimeType != "text/csv" {
		t.Fatalf("out = %+v", out)
	}
	if got := blob(t, in, out[0], "data"); got != "a,b,c,n\n'=cmd(),1,,\nx,,\"{\"\"k\"\":true}\",-5\n" {
		t.Errorf("csv = %q", got)
	}
	if len(out[0].Lineage) != 2 {
		t.Errorf("lineage = %v", out[0].Lineage)
	}

	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{"id": "1", "@x": "y", "tags": []any{"a", "b"}})},
		Params: map[string]any{"format": "xml", "rootName": "orders", "itemName": "order", "fileName": "o.xml", "binaryField": "file"}}
	out = run(t, ConvertToFile{}, in)
	want := `<?xml version="1.0" encoding="UTF-8"?>` + "\n<orders>\n  <order x=\"y\">\n    <id>1</id>\n    <tags>a</tags>\n    <tags>b</tags>\n  </order>\n</orders>"
	if got := blob(t, in, out[0], "file"); got != want {
		t.Errorf("xml = %q", got)
	}
	// What Convert writes, Extract reads back.
	in.Ports["main"] = out
	in.Params = map[string]any{"format": "xml", "binaryField": "file"}
	if got := jsonOf(t, run(t, ExtractFromFile{}, in)[0].JSON); got != `{"data":{"orders":{"order":{"@x":"y","id":"1","tags":["a","b"]}}}}` {
		t.Errorf("round trip = %s", got)
	}

	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{"n": 1})}, Params: map[string]any{"format": "json"}}
	out = run(t, ConvertToFile{}, in)
	if got := blob(t, in, out[0], "data"); got != "[\n  {\n    \"n\": 1\n  }\n]\n" {
		t.Errorf("json = %q", got)
	}
	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{"bad name": 1})}, Params: map[string]any{"format": "xml"}}
	_ = runErr(t, ConvertToFile{}, in)
}

func TestCrypto(t *testing.T) {
	items := sdktest.Items(map[string]any{"v": "x"})
	cases := []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"operation": "hash", "value": "abc"}, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{map[string]any{"operation": "hash", "algorithm": "md5", "value": "abc", "encoding": "base64"}, "kAFQmDzST7DWlj99KOF/cg=="},
		{map[string]any{"operation": "hmac", "algorithm": "sha256", "value": "The quick brown fox jumps over the lazy dog"}, "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"},
	}
	for _, c := range cases {
		in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: c.params,
			Credentials: map[string]sdk.Credential{"secret": sdk.NewCredential("c", "hmacSecret", map[string]any{"secret": "key"})}}
		if got := run(t, Crypto{}, in)[0].JSON["hash"]; got != c.want {
			t.Errorf("%v = %v, want %s", c.params, got, c.want)
		}
	}
	in := file(t, "abc", "a.txt", map[string]any{"operation": "hash", "binaryField": "data", "algorithm": "sha1"})
	if got := run(t, Crypto{}, in)[0].JSON["hash"]; got != "a9993e364706816aba3e25717850c26c9cd0d89d" {
		t.Errorf("binary sha1 = %v", got)
	}
	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: map[string]any{"operation": "randomBytes", "length": 16, "field": "r"}}
	if got, _ := run(t, Crypto{}, in)[0].JSON["r"].(string); len(got) != 32 {
		t.Errorf("random = %q", got)
	}
	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: map[string]any{"operation": "uuid", "field": "id"}}
	if got, _ := run(t, Crypto{}, in)[0].JSON["id"].(string); len(got) != 36 {
		t.Errorf("uuid = %q", got)
	}
	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: map[string]any{"operation": "hmac", "value": "x"}}
	_ = runErr(t, Crypto{}, in) // no credential
}

func TestCompression(t *testing.T) {
	ctx := context.Background()
	in := file(t, strings.Repeat("hello ", 100), "a.txt", map[string]any{"operation": "compress", "format": "gzip"})
	gz := run(t, Compression{}, in)[0]
	if gz.Binary["data"].FileName != "a.txt.gz" || gz.JSON["keep"] != "me" {
		t.Fatalf("gzip item = %+v", gz)
	}
	in.Ports["main"] = []sdk.Item{gz}
	in.Params = map[string]any{"operation": "decompress", "format": "gzip"}
	plain := run(t, Compression{}, in)[0]
	if got := blob(t, in, plain, "data"); got != strings.Repeat("hello ", 100) || plain.Binary["data"].FileName != "a.txt" {
		t.Errorf("gunzip = %q %+v", got, plain.Binary["data"])
	}

	// zip two binary fields, then unzip.
	in = &sdktest.Input{}
	a, _ := in.PutBlob(ctx, strings.NewReader("A"), sdk.BlobMeta{FileName: "x.txt"})
	b, _ := in.PutBlob(ctx, strings.NewReader("B"), sdk.BlobMeta{FileName: "x.txt"})
	in.Ports = map[string][]sdk.Item{"main": {{JSON: map[string]any{}, Binary: map[string]sdk.BlobRef{"a": a, "b": b}}}}
	in.Params = map[string]any{"operation": "compress", "format": "zip", "fileName": "both.zip"}
	z := run(t, Compression{}, in)[0]
	if z.Binary["data"].MimeType != "application/zip" {
		t.Errorf("zip = %+v", z.Binary)
	}
	in.Ports["main"] = []sdk.Item{z}
	in.Params = map[string]any{"operation": "decompress", "format": "zip"}
	files := run(t, Compression{}, in)[0]
	if blob(t, in, files, "file_0") != "A" || blob(t, in, files, "file_1") != "B" || files.Binary["file_1"].FileName != "x_1.txt" {
		t.Errorf("unzip = %+v", files.Binary)
	}

	// A zip entry with a path keeps only its base name.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("../../etc/evil.sh")
	_, _ = io.WriteString(w, "x")
	_ = zw.Close()
	in = file(t, buf.String(), "e.zip", map[string]any{"operation": "decompress", "format": "zip", "outputField": "f"})
	if got := run(t, Compression{}, in)[0].Binary["f_0"].FileName; got != "evil.sh" {
		t.Errorf("entry name = %q", got)
	}

	// Too many entries.
	buf.Reset()
	zw = zip.NewWriter(&buf)
	for range maxZipEntries + 1 {
		_, _ = zw.Create("f")
	}
	_ = zw.Close()
	if err := runErr(t, Compression{}, file(t, buf.String(), "m.zip", map[string]any{"operation": "decompress", "format": "zip"})); !strings.Contains(err.Error(), "entries") {
		t.Errorf("entries: %v", err)
	}

	// Corrupt gzip is permanent.
	err := runErr(t, Compression{}, file(t, "not gzip", "a.gz", map[string]any{"operation": "decompress", "format": "gzip"}))
	if sdk.IsRetryable(err) {
		t.Errorf("corrupt gzip retryable: %v", err)
	}
}

func TestCapped(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(make([]byte, 1000))
	_ = zw.Close()
	zr, _ := gzip.NewReader(&buf)
	left := int64(999)
	if _, err := io.ReadAll(capped{zr, &left}); !errors.Is(err, errTooLarge) {
		t.Errorf("err = %v", err)
	}
}

func TestRegistry(t *testing.T) {
	reg := registry.New().Register(All()...).RegisterCredentialTypes(CredentialTypes()...)
	valid := map[string]map[string]any{
		"util.dateTime@1":        {"operation": "add", "value": "{{ $json.at }}", "amount": 3, "unit": "days", "format": "yyyy-MM-dd"},
		"util.extractFromFile@1": {"format": "csv", "delimiter": ";", "header": false},
		"util.convertToFile@1":   {"format": "xml", "rootName": "orders", "fileName": "o.xml"},
		"util.crypto@1":          {"operation": "hmac", "algorithm": "sha512", "value": "{{ $json.body }}", "encoding": "base64"},
		"util.compression@1":     {"operation": "decompress", "format": "zip", "outputField": "f"},
	}
	for ref, params := range valid {
		tr, err := workflow.ParseTypeRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		info, ok := reg.Lookup(tr)
		if !ok {
			t.Fatalf("%s not registered", ref)
		}
		if p := info.CheckParams(params); len(p) > 0 {
			t.Errorf("%s: %v", ref, p)
		}
		if p := info.CheckParams(map[string]any{"bogus": 1}); len(p) == 0 {
			t.Errorf("%s accepts unknown params", ref)
		}
	}
}
