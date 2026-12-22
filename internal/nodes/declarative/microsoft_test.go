package declarative

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func graphNode(t *testing.T, service string, server *httptest.Server, params map[string]any) (*Node, *sdktest.Input) {
	t.Helper()
	defs, err := BuiltinDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.Type != "microsoft."+service {
			continue
		}
		if d.BaseURL != "https://graph.microsoft.com/v1.0" || !d.CredentialRequired {
			t.Fatal("expected Graph v1.0 with required credential")
		}
		n := New(d, server.Client()).WithBaseURL(server.URL + "/v1.0")
		if err := n.ValidateParams(params); err != nil {
			t.Fatal(err)
		}
		return n, &sdktest.Input{
			Ports:       map[string][]sdk.Item{"main": {{JSON: map[string]any{}}}},
			Params:      params,
			Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("grant", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": server.URL, "accessToken": "graph-grant"})},
		}
	}
	t.Fatal("missing Microsoft definition", service)
	return nil, nil
}

func TestTeamsPost(t *testing.T) {
	for _, status := range []int{201, 403, 429, 503} {
		srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
			if r.URL.EscapedPath() != "/v1.0/teams/t%2F1/channels/19:news@thread.tacv2/messages" {
				t.Error(r.URL)
			}
			return status, map[string]any{"id": "123", "webUrl": "https://example.com/message", "from": "private"}
		})
		n, in := graphNode(t, "teams", srv, map[string]any{"operation": "postMessage", "teamId": "t/1", "channelId": "19:news@thread.tacv2", "text": "Hello <team>!"})
		if n.Describe().Idempotent {
			t.Error("posts can duplicate")
		}
		out, err := sdktest.Run(t.Context(), n, in)
		if len(*calls) != 1 {
			t.Fatalf("calls=%d, err=%v", len(*calls), err)
		}
		c := (*calls)[0]
		body, _ := c.Body["body"].(map[string]any)
		if c.Method != "POST" || c.Auth != "Bearer graph-grant" || body["contentType"] != "text" || body["content"] != "Hello <team>!" {
			t.Fatalf("%+v", c)
		}
		if status != 201 {
			if err == nil || sdk.IsRetryable(err) != (status != 403) {
				t.Fatalf("HTTP %d: %v", status, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := out.Ports["main"]; len(got) != 1 || len(got[0].JSON) != 2 || got[0].JSON["id"] != "123" || got[0].JSON["webUrl"] != "https://example.com/message" {
			t.Fatal(got)
		}
	}
}

func TestOutlook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer graph-grant" {
			t.Error("grant missing")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1.0/me/sendMail":
			var data any
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
			}
			raw, _ := json.Marshal(data)
			if r.Method != "POST" || string(raw) != `{"message":{"body":{"content":"Hello","contentType":"Text"},"subject":"Update","toRecipients":[{"emailAddress":{"address":"to@example.com"}}]}}` {
				t.Error(string(raw))
			}
			w.WriteHeader(http.StatusAccepted)
		case "/v1.0/me/mailFolders/inbox/messages":
			if r.URL.Query().Get("$filter") != "receivedDateTime ge 2026-01-01T00:00:00Z" || r.Header.Get("Prefer") != `IdType="ImmutableId"` {
				t.Error(r.URL)
			}
			fmt.Fprintf(w, `{"value":[{"id":"a"}],"@odata.nextLink":"http://%s/next"}`, r.Host)
		case "/next":
			if r.Header.Get("Prefer") != `IdType="ImmutableId"` {
				t.Error("lost preference")
			}
			fmt.Fprint(w, `{"value":[{"id":"b"}]}`)
		case "/v1.0/me/messages/b":
			fmt.Fprint(w, `{"id":"b","body":{"content":"Hello"}}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	for op, params := range map[string]map[string]any{
		"listMessages": {"folderId": "inbox", "since": "2026-01-01T00:00:00Z"},
		"getMessage":   {"messageId": "b"},
		"sendMail":     {"to": "to@example.com", "subject": "Update", "text": "Hello"},
	} {
		params["operation"] = op
		n, in := graphNode(t, "outlook", srv, params)
		out, err := sdktest.Run(t.Context(), n, in)
		if err != nil {
			t.Fatal(err)
		}
		items := out.Ports["main"]
		switch op {
		case "listMessages":
			if len(items) != 2 || items[1].JSON["id"] != "b" {
				t.Fatal(items)
			}
		case "getMessage":
			if len(items) != 1 || items[0].JSON["body"] == nil {
				t.Fatal(items)
			}
		case "sendMail":
			if len(items) != 1 || items[0].JSON["accepted"] != true || n.Describe().Idempotent {
				t.Fatal(items)
			}
		}
	}
}

func TestExcel(t *testing.T) {
	const base = "/v1.0/me/drive/items/book/workbook/tables"
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Header.Get("Authorization") != "Bearer graph-grant" {
			t.Error("grant missing")
		}
		switch r.URL.Path {
		case base:
			return 200, map[string]any{"value": []any{map[string]any{"name": "Sales"}}}
		case base + "/Sales/rows":
			if r.URL.Query().Get("$skip") != "1" || r.URL.Query().Get("$top") != "2" {
				t.Error(r.URL)
			}
			return 200, map[string]any{"value": []any{map[string]any{"index": 1, "values": [][]any{{"A", 2}}}}}
		case base + "/Sales/rows/add":
			return 200, map[string]any{"index": 2, "values": [][]any{{"B", 3}}}
		}
		t.Error(r.URL)
		return 404, nil
	})
	for _, tc := range []struct {
		op, key string
		params  map[string]any
	}{
		{"listTables", "name", map[string]any{}},
		{"readRows", "values", map[string]any{"tableId": "Sales", "skip": 1, "top": 2}},
		{"appendRows", "index", map[string]any{"tableId": "Sales", "values": []any{[]any{"B", 3}, []any{"C", 4}}}},
	} {
		tc.params["itemId"] = "book"
		tc.params["operation"] = tc.op
		n, in := graphNode(t, "excel", srv, tc.params)
		out, err := sdktest.Run(t.Context(), n, in)
		if err != nil {
			t.Fatal(err)
		}
		if got := out.Ports["main"]; len(got) != 1 || got[0].JSON[tc.key] == nil || n.Describe().Idempotent {
			t.Fatal(got)
		}
	}
	b, _ := json.Marshal((*calls)[2].Body)
	if (*calls)[2].Method != "POST" || string(b) != `{"values":[["B",3],["C",4]]}` {
		t.Error(string(b))
	}
}
