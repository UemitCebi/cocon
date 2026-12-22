package declarative

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type call struct {
	Method, Path, Query, Auth, ContentType string
	Body                                   map[string]any
}

// fakeAPI records calls and answers with the handler's JSON.
func fakeAPI(t *testing.T, answer func(r *http.Request) (int, any)) (*httptest.Server, *[]call) {
	t.Helper()
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), ContentType: r.Header.Get("Content-Type")}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &c.Body); err != nil {
				t.Errorf("body %s: %v", b, err)
			}
		}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		status, v := answer(r)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func slack(t *testing.T, srv *httptest.Server) *Node {
	t.Helper()
	defs, err := BuiltinDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.Type == "slack.api" {
			return New(d, srv.Client()).WithBaseURL(srv.URL)
		}
	}
	t.Fatal("no slack definition")
	return nil
}

func slackInput(params map[string]any, items ...map[string]any) *sdktest.Input {
	if len(items) == 0 {
		items = []map[string]any{{}}
	}
	return &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(items...)}, Params: params,
		Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("c1", "slackApi", map[string]any{"token": "xoxb-test"})}}
}

func TestSlackPostMessage(t *testing.T) {
	srv, calls := fakeAPI(t, func(*http.Request) (int, any) {
		return 200, map[string]any{"ok": true, "channel": "C1", "ts": "1700000000.000100", "message": map[string]any{"text": "hi"}}
	})
	out, err := sdktest.Run(context.Background(), slack(t, srv), slackInput(map[string]any{"operation": "postMessage", "channel": "C1", "text": "hi"}))
	if err != nil {
		t.Fatal(err)
	}
	c := (*calls)[0]
	if c.Method != "POST" || c.Path != "/chat.postMessage" || c.Auth != "Bearer xoxb-test" || !strings.HasPrefix(c.ContentType, "application/json") {
		t.Errorf("call = %+v", c)
	}
	// Optional parameters that were not set are left out of the body.
	if got, _ := json.Marshal(c.Body); string(got) != `{"channel":"C1","text":"hi"}` {
		t.Errorf("body = %s", got)
	}
	items := out.Ports["main"]
	if len(items) != 1 || items[0].JSON["ts"] != "1700000000.000100" || items[0].JSON["channel"] != "C1" || len(items[0].Lineage) != 1 {
		t.Errorf("items = %+v", items)
	}
}

func TestSlackErrors(t *testing.T) {
	answer := map[string]any{"ok": false, "error": "channel_not_found"}
	status := 200
	srv, _ := fakeAPI(t, func(*http.Request) (int, any) { return status, answer })
	n := slack(t, srv)
	in := slackInput(map[string]any{"operation": "postMessage", "channel": "C9", "text": "x"})
	_, err := sdktest.Run(context.Background(), n, in)
	if err == nil || !strings.Contains(err.Error(), "Slack: channel_not_found") || sdk.IsRetryable(err) {
		t.Errorf("api error = %v (retryable %v)", err, sdk.IsRetryable(err))
	}
	answer = map[string]any{"ok": false, "error": "ratelimited"}
	if _, err = sdktest.Run(context.Background(), n, in); !sdk.IsRetryable(err) {
		t.Errorf("ratelimited must be retryable: %v", err)
	}
	status, answer = 429, map[string]any{"ok": false}
	if _, err = sdktest.Run(context.Background(), n, in); !sdk.IsRetryable(err) {
		t.Errorf("429 must be retryable: %v", err)
	}
	status = 200
	in.Credentials = nil
	if _, err = sdktest.Run(context.Background(), n, in); err == nil {
		t.Error("missing credential must fail")
	}
	in = slackInput(map[string]any{"operation": "postMessage", "text": "no channel"})
	if _, err = sdktest.Run(context.Background(), n, in); err == nil || !strings.Contains(err.Error(), "needs channel") {
		t.Errorf("missing required = %v", err)
	}
}

func TestSlackListChannelsPaginates(t *testing.T) {
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
		switch r.URL.Query().Get("cursor") {
		case "":
			return 200, map[string]any{"ok": true, "channels": []any{map[string]any{"id": "C1"}, map[string]any{"id": "C2"}},
				"response_metadata": map[string]any{"next_cursor": "page2"}}
		default:
			return 200, map[string]any{"ok": true, "channels": []any{map[string]any{"id": "C3", "num_members": 12345678901234}},
				"response_metadata": map[string]any{"next_cursor": ""}}
		}
	})
	out, err := sdktest.Run(context.Background(), slack(t, srv), slackInput(map[string]any{"operation": "listChannels", "types": "public_channel,private_channel"}))
	if err != nil {
		t.Fatal(err)
	}
	items := out.Ports["main"]
	if len(items) != 3 || items[2].JSON["id"] != "C3" {
		t.Fatalf("items = %+v", items)
	}
	if len(*calls) != 2 || (*calls)[0].Query != "exclude_archived=true&limit=200&types=public_channel%2Cprivate_channel" ||
		!strings.Contains((*calls)[1].Query, "cursor=page2") {
		t.Errorf("calls = %+v", *calls)
	}
	for _, it := range items {
		if len(it.Lineage) != 1 || it.Lineage[0].Index != 0 {
			t.Errorf("lineage = %+v", it.Lineage)
		}
	}
}

func TestSlackGetUserPerItem(t *testing.T) {
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
		return 200, map[string]any{"ok": true, "user": map[string]any{"id": r.URL.Query().Get("user")}}
	})
	in := slackInput(map[string]any{"operation": "getUser"}, map[string]any{"u": "U1"}, map[string]any{"u": "U2"})
	in.ParamFunc = func(name string, i int) (any, bool, error) {
		if name == "user" {
			return []string{"U1", "U2"}[i], true, nil
		}
		return nil, false, nil
	}
	out, err := sdktest.Run(context.Background(), slack(t, srv), in)
	if err != nil {
		t.Fatal(err)
	}
	if items := out.Ports["main"]; len(items) != 2 || items[1].JSON["id"] != "U2" || items[1].Lineage[0].Index != 1 {
		t.Errorf("items = %+v", items)
	}
	if (*calls)[0].Method != "GET" || (*calls)[0].Query != "user=U1" {
		t.Errorf("call = %+v", (*calls)[0])
	}
}

const testDef = `{
  "format": 1, "type": "test.api", "version": 1, "displayName": "Test", "baseUrl": "https://api.example.com/v1",
  "credentialTypes": [{"type": "testKey", "displayName": "Key", "fields": [{"name": "key", "displayName": "Key", "secret": true}],
    "auth": {"scheme": "header", "name": "X-Api-Key", "field": "key"}}],
  "operations": {
    "get": {"displayName": "Get", "idempotent": true, "params": {"id": {"type": "string"}}, "required": ["id"],
      "request": {"method": "GET", "path": "/things/{{ params.id }}/x", "headers": {"X-Trace": "{{ execution.id }}"}}},
    "create": {"displayName": "Create", "params": {"name": {"type": "string"}, "tags": {"type": "array"}},
      "request": {"method": "POST", "path": "/things", "bodyType": "form", "body": {"name": "{{ params.name }}", "tag": "{{ params.tags }}", "from": "{{ json.src }}"}}}
  }
}`

func TestGenericFeatures(t *testing.T) {
	d, err := Load([]byte(testDef))
	if err != nil {
		t.Fatal(err)
	}
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) { return 200, []any{1, map[string]any{"a": true}} })
	n := New(d, srv.Client()).WithBaseURL(srv.URL)
	if desc := n.Describe(); desc.Idempotent || desc.Credentials[0].Required || desc.Credentials[0].Types[0] != "testKey" {
		t.Errorf("describe = %+v", desc)
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{"src": "w"})},
		Params: map[string]any{"operation": "get", "id": "a/b c"}, Info: sdk.ExecutionInfo{ExecutionID: "e1"},
		Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("c", "testKey", map[string]any{"key": "k1"})}}
	out, err := sdktest.Run(context.Background(), n, in)
	if err != nil {
		t.Fatal(err)
	}
	// A dynamic path segment is escaped as a whole; the body array becomes items.
	if (*calls)[0].Path != "/things/a/b c/x" {
		t.Errorf("path = %q", (*calls)[0].Path)
	}
	if items := out.Ports["main"]; len(items) != 2 || items[0].JSON["value"] == nil || items[1].JSON["a"] != true {
		t.Errorf("items = %+v", items)
	}
	// Without a credential (optional) no auth is sent; form bodies repeat arrays.
	in.Credentials = nil
	in.Params = map[string]any{"operation": "create", "name": "n", "tags": []any{"x", "y"}}
	var form string
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form = string(b) + "|" + r.Header.Get("X-Api-Key")
		w.WriteHeader(204)
	})
	out, err = sdktest.Run(context.Background(), n, in)
	if err != nil {
		t.Fatal(err)
	}
	if form != "from=w&name=n&tag=x&tag=y|" || len(out.Ports["main"]) != 0 {
		t.Errorf("form = %q, items = %v", form, out.Ports["main"])
	}
}

func TestEscapedPathHeaderAndAuth(t *testing.T) {
	d, _ := Load([]byte(testDef))
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(map[string]any{})},
		Params: map[string]any{"operation": "get", "id": "../admin"}, Info: sdk.ExecutionInfo{ExecutionID: "e1"},
		Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("c", "testKey", map[string]any{"key": "k1"})}}
	if _, err := sdktest.Run(context.Background(), New(d, srv.Client()).WithBaseURL(srv.URL), in); err != nil {
		t.Fatal(err)
	}
	if got.URL.RawPath != "/things/..%2Fadmin/x" || got.Header.Get("X-Api-Key") != "k1" || got.Header.Get("X-Trace") != "e1" {
		t.Errorf("raw path %q, key %q, trace %q", got.URL.RawPath, got.Header.Get("X-Api-Key"), got.Header.Get("X-Trace"))
	}
}

func TestLoadRejects(t *testing.T) {
	base := func(mut string) string { return strings.Replace(testDef, `"version": 1,`, `"version": 1,`+mut, 1) }
	cases := map[string]string{
		"http base":           strings.Replace(testDef, "https://api.example.com", "http://api.example.com", 1),
		"unknown field":       base(`"extra": 1,`),
		"bad format":          strings.Replace(testDef, `"format": 1`, `"format": 2`, 1),
		"bad method":          strings.Replace(testDef, `"method": "GET"`, `"method": "TRACE"`, 1),
		"query in path":       strings.Replace(testDef, `"/things"`, `"/things?x=1"`, 1),
		"bad expression":      strings.Replace(testDef, `{{ params.name }}`, `{{ params.name. }}`, 1),
		"unknown name":        strings.Replace(testDef, `{{ params.name }}`, `{{ secrets.key }}`, 1),
		"auth field":          strings.Replace(testDef, `"field": "key"`, `"field": "nope"`, 1),
		"required undeclared": strings.Replace(testDef, `"required": ["id"]`, `"required": ["nope"]`, 1),
		"param conflict":      strings.Replace(testDef, `"name": {"type": "string"}`, `"name": {"type": "string"}, "id": {"type": "integer"}`, 1),
		"GET body":            strings.Replace(testDef, `"headers": {"X-Trace": "{{ execution.id }}"}`, `"body": {"a": 1}`, 1),
	}
	for name, def := range cases {
		if _, err := Load([]byte(def)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestRegistryAndValidateParams(t *testing.T) {
	nodes, creds := Builtin(http.DefaultClient)
	reg := registry.New().Register(nodes...).RegisterCredentialTypes(creds...)
	ref, _ := workflow.ParseTypeRef("slack.api@1")
	info, ok := reg.Lookup(ref)
	if !ok {
		t.Fatal("slack.api@1 not registered")
	}
	if p := info.CheckParams(map[string]any{"operation": "postMessage", "channel": "C1", "text": "{{ $json.msg }}", "blocks": []any{}}); len(p) > 0 {
		t.Errorf("valid params: %v", p)
	}
	if p := info.CheckParams(map[string]any{"operation": "sendFax"}); len(p) == 0 {
		t.Error("unknown operation accepted by the schema")
	}
	if _, ok := reg.CredentialType("slackApi"); !ok {
		t.Error("slackApi not registered")
	}
	impl, _ := reg.Node(ref)
	n := impl.(*Node)
	for params, ok := range map[string]bool{
		`{"operation":"postMessage","channel":"C1"}`:           true,
		`{"operation":"postMessage"}`:                          false,
		`{"operation":"getUser","user":"U1","channel":"C1"}`:   false,
		`{"operation":"{{ $json.op }}"}`:                       true,
		`{"operation":"updateMessage","channel":"C1","ts":""}`: false,
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(params), &m)
		if err := n.ValidateParams(m); (err == nil) != ok {
			t.Errorf("%s: err = %v", params, err)
		}
	}
}

func TestCursorLimitOptIn(t *testing.T) {
	srv, _ := fakeAPI(t, func(*http.Request) (int, any) { return 200, map[string]any{"next": "more"} })
	for _, strict := range []bool{false, true} {
		d, err := Load([]byte(`{"format":1,"type":"example.list","version":1,"displayName":"Example","baseUrl":"https://example.invalid",
 "operations":{"list":{"displayName":"List","request":{"method":"GET","path":"/items"},
 "pagination":{"next":"{{ response.body.next }}","param":"cursor","maxPages":1}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		d.Operations["list"].Pagination.FailOnLimit = strict
		n := New(d, srv.Client()).WithBaseURL(srv.URL)
		_, err = sdktest.Run(t.Context(), n, slackInput(map[string]any{"operation": "list"}))
		if (err != nil) != strict {
			t.Fatalf("strict %v: %v", strict, err)
		}
	}
}
