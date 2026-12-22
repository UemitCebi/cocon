package declarative

import (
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
