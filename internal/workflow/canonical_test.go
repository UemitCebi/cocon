package workflow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"cocon.xebi.io/internal/workflow"
)

func TestCanonicalNumbers(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0", "-0": "0", "0.0": "0", "1": "1", "1.0": "1", "1e0": "1", "10e-1": "1", "1E2": "100", "100": "100",
		"-1.50": "-1.5", "0.001": "0.001", "0.000001": "0.000001", "0.0000001": "1e-7", "1e21": "1e+21",
		"123456789012345678901": "123456789012345678901", "1234567890123456789012": "1.234567890123456789012e+21",
		"9007199254740993": "9007199254740993", "12345678901234567890.5": "12345678901234567890.5",
		"0.1234567890123456789": "0.1234567890123456789", "5e-324": "5e-324", "1.7976931348623157e308": "1.7976931348623157e+308",
		"-12.340e3": "-12340", "00.5": "0.5",
	} {
		got, err := workflow.CanonicalJSON(json.Number(in))
		if err != nil || string(got) != want {
			t.Errorf("%s: got %s (%v), want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-", "1.", ".5x", "1e", "1e999999", "0x10", "1.2.3"} {
		if _, err := workflow.CanonicalJSON(json.Number(bad)); err == nil && bad != "1." {
			t.Errorf("%q: expected error", bad)
		}
	}
}

// RFC 8785 §3.2.2/§3.2.3 examples.
func TestCanonicalJCS(t *testing.T) {
	in := map[string]any{
		"\u20ac": "Euro Sign", "\r": "Carriage Return", "\ufb33": "Hebrew Letter Dalet With Dagesh",
		"1": "One", "\U0001f600": "Emoji: Grinning Face", "\u0080": "Control", "\u00f6": "Latin Small Letter O With Diaeresis",
	}
	got, err := workflow.CanonicalJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	// Sorted by UTF-16 code units: the emoji (surrogates D83D…) sorts before U+FB33.
	want := "{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"\u00f6\":\"Latin Small Letter O With Diaeresis\"," +
		"\"\u20ac\":\"Euro Sign\",\"\U0001f600\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}"
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	s, _ := workflow.CanonicalJSON(map[string]any{"s": "€$\u000f\nA'B\"\\\\\"/ <>&", "n": []any{json.Number("56"), nil, true}})
	if want := `{"n":[56,null,true],"s":"€$\u000f\nA'B\"\\\\\"/` + " " + `<>&"}`; string(s) != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

func TestVersionIDScope(t *testing.T) {
	base, err := workflow.Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	id := func(src string) string {
		t.Helper()
		d, err := workflow.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		v, err := d.VersionID()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	baseID, _ := base.VersionID()

	// Golden vector: the canonical form is a stored format; this id must not
	// change unless the format changes on purpose (with a new schemaVersion).
	if want := "sha256:eb04d73166bc149d74c5648746377e6fb2a4567930c0c1a731c471dd6d4ca595"; baseID != want {
		t.Errorf("id %s, want %s", baseID, want)
	}
	content, _ := base.Content()
	if want := `{"connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"}],"nodes":[{"id":"h","name":"Fetch","params":{"id":9007199254740993,"url":"https://example.com"},"settings":{"retry":{"maxAttempts":3}},"type":"http.request@1"},{"id":"t","name":"Start","settings":{},"type":"core.manualTrigger@1"}],"schemaVersion":2,"settings":{"timezone":"Europe/Berlin"}}`; string(content) != want {
		t.Errorf("content\n got %s\nwant %s", content, want)
	}
	if workflow.ContentID(content) != baseID {
		t.Error("ContentID(Content()) != VersionID()")
	}

	same := map[string]string{
		"workflow name":    strings.Replace(sample, `"Sync leads"`, `"Renamed"`, 1),
		"ui layout":        strings.Replace(sample, `"settings": {"timezone"`, `"ui": {"positions": {"t": [0, 0]}}, "settings": {"timezone"`, 1),
		"crystallizedFrom": strings.Replace(sample, `"settings": {"timezone"`, `"crystallizedFrom": {"task": "refund-check", "traces": ["0193c1a0-0000-7000-8000-000000000001"]}, "settings": {"timezone"`, 1),
		"nodes order":      strings.Replace(strings.Replace(sample, `{"id": "t", "type": "core.manualTrigger@1", "name": "Start", "settings": {}},`, ``, 1), `"settings": {"retry": {"maxAttempts": 3}}}`, `"settings": {"retry": {"maxAttempts": 3}}}, {"id": "t", "type": "core.manualTrigger@1", "name": "Start", "settings": {}}`, 1),
		"param number":     strings.Replace(sample, `"id": 9007199254740993`, `"id": 9.007199254740993e15`, 1),
		"schemaVersion 1":  strings.Replace(sample, `"schemaVersion": 2`, `"schemaVersion": 1`, 1),
	}
	for name, src := range same {
		if got := id(src); got != baseID {
			t.Errorf("%s changed the version id", name)
		}
	}
	if id(strings.Replace(sample, `"name": "Fetch"`, `"name": "Fetch all"`, 1)) == baseID {
		t.Error("a node rename must change the version id")
	}
}

func TestConnectionOrderIsContent(t *testing.T) {
	a := `{"schemaVersion":2,"name":"x","settings":{},"nodes":[{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},{"id":"a","name":"a","type":"core.noop@1","settings":{}},{"id":"b","name":"b","type":"core.noop@1","settings":{}},{"id":"m","name":"m","type":"core.noop@1","settings":{}}],
"connections":[{"from":"t","fromPort":"main","to":"a","toPort":"main"},{"from":"t","fromPort":"main","to":"b","toPort":"main"},{"from":"a","fromPort":"main","to":"m","toPort":"main"},{"from":"b","fromPort":"main","to":"m","toPort":"main"}]}`
	b := strings.Replace(strings.Replace(a, `{"from":"a","fromPort":"main","to":"m","toPort":"main"},{"from":"b"`, `{"from":"b"`, 1), `"to":"m","toPort":"main"}]}`, `"to":"m","toPort":"main"},{"from":"a","fromPort":"main","to":"m","toPort":"main"}]}`, 1)
	da, _ := workflow.Parse([]byte(a))
	db, err := workflow.Parse([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	ia, _ := da.VersionID()
	ib, _ := db.VersionID()
	if ia == ib {
		t.Error("fan-in order (connections order) must be part of the version id")
	}
}

func TestUpgradeV1Credentials(t *testing.T) {
	v1 := `{"schemaVersion":1,"name":"x","settings":{},"nodes":[{"id":"h","name":"h","type":"http.request@1","credentials":{"auth":"c-1"},"settings":{}}],"connections":[]}`
	d, err := workflow.Parse([]byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if d.SchemaVersion != workflow.SchemaVersion || d.Nodes[0].Credentials["auth"].ID != "c-1" {
		t.Errorf("upgraded %+v", d.Nodes[0])
	}
	v2 := strings.Replace(strings.Replace(v1, `"auth":"c-1"`, `"auth":{"id":"c-1"}`, 1), `"schemaVersion":1`, `"schemaVersion":2`, 1)
	d2, _ := workflow.Parse([]byte(v2))
	i1, _ := d.VersionID()
	i2, _ := d2.VersionID()
	if i1 != i2 {
		t.Error("v1 and its v2 upgrade must have the same version id")
	}
	if _, err := workflow.Parse([]byte(strings.Replace(v2, `{"id":"c-1"}`, `"c-1"`, 1))); err == nil {
		t.Error("v2 must reject bare credential ids")
	}
}
