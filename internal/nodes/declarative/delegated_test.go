package declarative

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

const delegatedDef = `{
 "format":1,"type":"test.cloud","version":1,"displayName":"Cloud","baseUrl":"https://example.com",
 "credentialRequired":true,"credentialTypes":[{"type":"oauth2AuthorizationCode"}],
 "operations":{
 "list":{"displayName":"List","request":{"method":"GET","path":"/list","query":{"size":1}},
 "response":{"items":"{{ response.body.value }}"},
 "pagination":{"nextUrl":"{{ response.body['@odata.nextLink'] }}","maxPages":2}},
 "send":{"displayName":"Send","request":{"method":"POST","path":"/send"},
 "response":{"items":"{{ {accepted: response.statusCode == 202} }}"}}
 }}`

func delegatedNode(t *testing.T, handler http.HandlerFunc) (*Node, *sdktest.Input) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	d, err := Load([]byte(delegatedDef))
	if err != nil {
		t.Fatal(err)
	}
	n := New(d, srv.Client()).WithBaseURL(srv.URL)
	if len(d.SDKCredentialTypes()) != 0 || n.Describe().Credentials[0].Types[0] != "oauth2AuthorizationCode" {
		t.Fatal("expected reference to shared credential")
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": {{JSON: map[string]any{}}}}, Params: map[string]any{"operation": "list"}, Credentials: map[string]sdk.Credential{}}
	in.Credentials["auth"] = sdk.NewCredential("grant", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": srv.URL, "accessToken": "private-token"})
	return n, in
}

func TestDelegatedPagesAndEmptySuccess(t *testing.T) {
	n, in := delegatedNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("missing grant")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.RequestURI {
		case "/list?size=1":
			fmt.Fprintf(w, `{"value":[{"id":"one"}],"@odata.nextLink":"http://%s/next?z=a%%2Bb&x=2"}`, r.Host)
		case "/next?z=a%2Bb&x=2":
			fmt.Fprint(w, `{"value":[{"id":"two"}]}`)
		case "/send":
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unexpected request %s", r.RequestURI)
		}
	})
	out, err := sdktest.Run(t.Context(), n, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Ports["main"]; len(got) != 2 || got[1].JSON["id"] != "two" {
		t.Fatal(got)
	}
	in.Params["operation"] = "send"
	out, err = sdktest.Run(t.Context(), n, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Ports["main"]; len(got) != 1 || got[0].JSON["accepted"] != true {
		t.Fatal(got)
	}
}

func TestDelegatedRefusals(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"origin", "origin mismatch"}, {"redirect", "redirect blocked"}, {"body", "protected token"}, {"header", "protected token"},
		{"cross", "cross-origin"}, {"userinfo", "cross-origin"}, {"cycle", "repeated"}, {"limit", "maxPages"}, {"invalid", "must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, in := delegatedNode(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				next := "http://" + r.Host + "/list?size=1"
				switch tc.name {
				case "origin":
					t.Error("sent to wrong origin")
				case "redirect":
					http.Redirect(w, r, "/other", http.StatusFound)
					return
				case "body":
					http.Error(w, "private-token", 400)
					return
				case "header":
					w.Header().Set("X-Secret", "private-token")
				case "cross":
					next = "https://example.invalid/?secret"
				case "userinfo":
					next = "http://user@" + r.Host + "/other"
				case "limit":
					next = "http://" + r.Host + r.URL.Path + "x"
				case "invalid":
					fmt.Fprint(w, `{"value":[],"@odata.nextLink":42}`)
					return
				}
				fmt.Fprintf(w, `{"value":[],"@odata.nextLink":%q}`, next)
			})
			if tc.name == "origin" {
				in.Credentials["auth"] = sdk.NewCredential("grant", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": "https://other.invalid", "accessToken": "private-token"})
			}
			_, err := sdktest.Run(t.Context(), n, in)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-token") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestInvalidDelegatedDefinition(t *testing.T) {
	for from, to := range map[string]string{
		`"type":"oauth2AuthorizationCode"`: `"type":"oauth2AuthorizationCode","auth":{"scheme":"bearer","field":"accessToken"}`,
		`"method":"GET"`:                   `"method":"POST"`,
		`"maxPages":2`:                     `"param":"cursor","maxPages":2`,
	} {
		if _, err := Load([]byte(strings.Replace(delegatedDef, from, to, 1))); err == nil {
			t.Errorf("accepted %s", to)
		}
	}
}
