package declarative

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func googleRun(t *testing.T, server *httptest.Server, service, origin, prefix string, params map[string]any) ([]sdk.Item, error) {
	t.Helper()
	defs, err := BuiltinDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.Type != "google."+service {
			continue
		}
		if d.BaseURL != origin+prefix || !d.CredentialRequired {
			t.Fatal("wrong API base or auth requirement")
		}
		n := New(d, server.Client()).WithBaseURL(server.URL + prefix)
		if err := n.ValidateParams(params); err != nil {
			t.Fatal(err)
		}
		if n.Describe().Idempotent != (service != "sheets") {
			t.Fatal("unexpected idempotency for", service)
		}
		in := &sdktest.Input{
			Ports:       map[string][]sdk.Item{"main": {{JSON: map[string]any{}}}},
			Params:      params,
			Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("g", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": server.URL, "accessToken": "google-grant"})},
		}
		out, err := sdktest.Run(t.Context(), n, in)
		if err != nil {
			return nil, err
		}
		return out.Ports["main"], nil
	}
	t.Fatal("missing service", service)
	return nil, nil
}

func TestGoogleSheets(t *testing.T) {
	const path = "/v4/spreadsheets/book/values/Jan Sales!A2:B5"
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Header.Get("Authorization") != "Bearer google-grant" {
			t.Error("grant missing")
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case path:
			if r.Method != "GET" || q.Get("valueRenderOption") != "UNFORMATTED_VALUE" || q.Get("majorDimension") != "ROWS" {
				t.Error(r.URL)
			}
			return 200, map[string]any{"values": [][]any{{"A", 12}, {"B"}}}
		case path + ":append":
			if r.Method != "POST" || q.Get("valueInputOption") != "RAW" || q.Get("insertDataOption") != "INSERT_ROWS" {
				t.Error(r.URL)
			}
			return 200, map[string]any{"updates": map[string]any{"updatedRows": 2}}
		case path + "empty":
			return 200, map[string]any{}
		default:
			return 429, nil
		}
	})
	run := func(op, suffix string) ([]sdk.Item, error) {
		p := map[string]any{"operation": op, "spreadsheetId": "book", "range": "Jan Sales!A2:B5" + suffix}
		if op == "appendRows" {
			p["values"] = []any{[]any{"=1+1", 2}, []any{"B", 3}}
		}
		return googleRun(t, srv, "sheets", "https://sheets.googleapis.com", "/v4", p)
	}
	rows, err := run("readRows", "")
	b, _ := json.Marshal(rowsJSON(rows))
	if err != nil || string(b) != `[{"values":["A",12]},{"values":["B"]}]` {
		t.Fatalf("%s %v", b, err)
	}
	if got, err := run("readRows", "empty"); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if got, err := run("appendRows", ""); err != nil || len(got) != 1 || got[0].JSON["updatedRows"] != 2 {
		t.Fatal(got, err)
	}
	b, _ = json.Marshal((*calls)[2].Body)
	if string(b) != `{"majorDimension":"ROWS","values":[["=1+1",2],["B",3]]}` {
		t.Error(string(b))
	}
	if _, err := run("appendRows", "busy"); err == nil || !sdk.IsRetryable(err) || len(*calls) != 4 {
		t.Fatal(err)
	}
}

func rowsJSON(items []sdk.Item) []map[string]any {
	var out []map[string]any
	for _, item := range items {
		out = append(out, item.JSON)
	}
	return out
}

func TestGoogleDrive(t *testing.T) {
	srv, _ := fakeAPI(t, func(r *http.Request) (int, any) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Bearer google-grant" || r.Method != "GET" || q.Get("fields") == "" {
			t.Error("wrong request")
		}
		if r.URL.EscapedPath() == "/drive/v3/files/a%2Fb" {
			return 200, map[string]any{"id": "a/b"}
		}
		if r.URL.Path != "/drive/v3/files" {
			t.Error(r.URL)
		}
		switch q.Get("q") {
		case "trashed = false":
			if q.Get("pageToken") == "" {
				return 200, map[string]any{"nextPageToken": "a+b="}
			}
			if q.Get("pageToken") != "a+b=" {
				t.Error("corrupted token")
			}
			return 200, map[string]any{"files": []any{map[string]any{"id": "file"}}}
		case "incomplete":
			return 200, map[string]any{"incompleteSearch": true}
		case "cycle":
			return 200, map[string]any{"nextPageToken": "same"}
		}
		return 403, nil
	})
	run := func(params map[string]any) ([]sdk.Item, error) {
		return googleRun(t, srv, "drive", "https://www.googleapis.com", "/drive/v3", params)
	}
	for op, id := range map[string]string{"listFiles": "file", "getMetadata": "a/b"} {
		p := map[string]any{"operation": op}
		if op == "getMetadata" {
			p["fileId"] = id
		}
		items, err := run(p)
		if err != nil || len(items) != 1 || items[0].JSON["id"] != id {
			t.Fatal(items, err)
		}
	}
	for _, query := range []string{"incomplete", "cycle", "forbidden"} {
		if _, err := run(map[string]any{"operation": "listFiles", "query": query}); err == nil || sdk.IsRetryable(err) {
			t.Fatal(query, err)
		}
	}
}

func TestGmail(t *testing.T) {
	srv, _ := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer google-grant" {
			t.Error("wrong request")
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			if q.Get("q") == "empty" {
				return 200, map[string]any{}
			}
			if q.Get("q") != "newer_than:1d" || len(q["labelIds"]) != 2 {
				t.Error(q)
			}
			if q.Get("pageToken") == "" {
				return 200, map[string]any{"messages": []any{map[string]any{"id": "a"}}, "nextPageToken": "a+b"}
			}
			if q.Get("pageToken") != "a+b" {
				t.Error(q)
			}
			return 200, map[string]any{"messages": []any{map[string]any{"id": "b"}}}
		case "/gmail/v1/users/me/messages/a":
			if q.Get("format") != "metadata" || len(q["metadataHeaders"]) != 3 || q.Get("fields") != "id,threadId,labelIds,internalDate,payload(headers)" {
				t.Error(q)
			}
			return 200, map[string]any{"id": "a"}
		case "/gmail/v1/users/me/messages/b":
			if q.Get("format") != "full" || q.Has("metadataHeaders") {
				t.Error(q)
			}
			return 200, map[string]any{"id": "b"}
		}
		return 404, nil
	})
	run := func(p map[string]any) ([]sdk.Item, error) {
		return googleRun(t, srv, "gmail", "https://gmail.googleapis.com", "/gmail/v1", p)
	}
	items, err := run(map[string]any{"operation": "listMessages", "query": "newer_than:1d", "labelIds": []any{"INBOX", "UNREAD"}})
	if err != nil || len(items) != 2 || items[1].JSON["id"] != "b" {
		t.Fatal(items, err)
	}
	if got, err := run(map[string]any{"operation": "listMessages", "query": "empty"}); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	for _, id := range []string{"a", "b"} {
		p := map[string]any{"operation": "getMessage", "messageId": id}
		if id == "b" {
			p["includeBody"] = true
		}
		got, err := run(p)
		if err != nil || len(got) != 1 || got[0].JSON["id"] != id {
			t.Fatal(got, err)
		}
	}
	if _, err := run(map[string]any{"operation": "getMessage", "messageId": "missing"}); err == nil || sdk.IsRetryable(err) {
		t.Fatal(err)
	}
}
