package declarative

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func serviceRun(t *testing.T, server *httptest.Server, service, base string, params map[string]any) ([]sdk.Item, error) {
	t.Helper()
	defs, err := BuiltinDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.Type != service+".api" {
			continue
		}
		if d.BaseURL != base || !d.CredentialRequired || !d.OmitErrorBody {
			t.Fatal("wrong API base, auth or error policy")
		}
		n := New(d, server.Client()).WithBaseURL(server.URL)
		if err := n.ValidateParams(params); err != nil {
			t.Fatal(err)
		}
		in := &sdktest.Input{
			Ports:       map[string][]sdk.Item{"main": {{JSON: map[string]any{}}}},
			Params:      params,
			Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("g", service+"Api", map[string]any{"token": "test-key"})},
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

func TestStripe(t *testing.T) {
	intent := func(id string) any {
		return map[string]any{"id": id, "amount": 123, "currency": "usd", "status": "succeeded", "created": 42, "client_secret": "private"}
	}
	srv, _ := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("wrong request")
		}
		switch r.URL.Path {
		case "/payment_intents":
			q := r.URL.Query()
			if q.Get("created[gte]") != "10" || q.Get("customer") != "cus_1" {
				t.Error(q)
			}
			if q.Get("starting_after") == "" {
				return 200, map[string]any{"data": []any{intent("a"), intent("b")}, "has_more": true}
			}
			if q.Get("starting_after") != "b" {
				t.Error(q)
			}
			return 200, map[string]any{"data": []any{intent("c")}, "has_more": false}
		case "/payment_intents/a":
			return 200, intent("a")
		}
		return 403, intent("private")
	})
	run := func(p map[string]any) ([]sdk.Item, error) {
		return serviceRun(t, srv, "stripe", "https://api.stripe.com/v1", p)
	}
	for count, p := range map[int]map[string]any{
		3: {"operation": "listPaymentIntents", "createdSince": 10, "customerId": "cus_1"},
		1: {"operation": "getPaymentIntent", "paymentIntentId": "a"},
	} {
		got, err := run(p)
		b, _ := json.Marshal(got)
		if err != nil || len(got) != count || got[0].JSON["amount"] != 123 || strings.Contains(string(b), "private") {
			t.Fatal(got, err)
		}
	}
	if _, err := run(map[string]any{"operation": "getPaymentIntent", "paymentIntentId": "bad"}); err == nil || strings.Contains(err.Error(), "private") || sdk.IsRetryable(err) {
		t.Fatal(err)
	}
}

func TestNotion(t *testing.T) {
	type obj = map[string]any
	srv, _ := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("Notion-Version") != "2026-12-01" {
			t.Error("wrong request")
		}
		switch r.URL.Path {
		case "/pages/p":
			return 200, obj{"id": "p", "in_trash": false, "cover": "private"}
		case "/blocks/p/children":
			if r.URL.Query().Get("start_cursor") == "" {
				return 200, obj{"results": []any{obj{"id": "a", "type": "paragraph", "has_children": true, "paragraph": obj{"rich_text": []any{obj{"plain_text": "One "}, obj{"plain_text": "two", "href": "private"}}}}}, "next_cursor": "opaque+"}
			}
			if r.URL.Query().Get("start_cursor") != "opaque+" {
				t.Error(r.URL)
			}
			return 200, obj{"results": []any{obj{"id": "b", "type": "file", "has_children": false, "file": obj{"url": "private"}}}, "next_cursor": nil}
		}
		return 404, nil
	})
	run := func(p obj) ([]sdk.Item, error) { return serviceRun(t, srv, "notion", "https://api.notion.com/v1", p) }
	page, err := run(obj{"operation": "getPage", "pageId": "p"})
	if err != nil || len(page) != 1 || page[0].JSON["inTrash"] != false || page[0].JSON["cover"] != nil {
		t.Fatal(page, err)
	}
	blocks, err := run(obj{"operation": "listBlocks", "blockId": "p"})
	b, _ := json.Marshal(blocks)
	if err != nil || len(blocks) != 2 || blocks[0].JSON["text"] != "One two" || blocks[1].JSON["text"] != "" || strings.Contains(string(b), "private") {
		t.Fatal(blocks, err)
	}
	if _, err := run(obj{"operation": "getPage", "pageId": "missing"}); err == nil || sdk.IsRetryable(err) {
		t.Fatal(err)
	}
}

func TestLinear(t *testing.T) {
	type obj = map[string]any
	srv, calls := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Method != "POST" || r.URL.RequestURI() != "/graphql" || r.Header.Get("Authorization") != "test-key" {
			t.Error("wrong GraphQL request")
		}
		return 200, obj{"data": obj{"issues": obj{"nodes": []any{obj{"id": "a"}}, "pageInfo": obj{"hasNextPage": true, "endCursor": "cursor"}}}}
	})
	run := func(s *httptest.Server, p obj) ([]sdk.Item, error) {
		return serviceRun(t, s, "linear", "https://api.linear.app", p)
	}
	if _, err := run(srv, obj{"operation": "listIssues"}); err == nil || len(*calls) != 2 {
		t.Fatal(err)
	}
	for i, c := range *calls {
		vars, ok := c.Body["variables"].(map[string]any)
		if !ok || (i == 0 && len(vars) != 0) || (i == 1 && vars["after"] != "cursor") {
			t.Fatal(c)
		}
	}
	for _, errors := range []bool{false, true} {
		server, requests := fakeAPI(t, func(*http.Request) (int, any) {
			data := obj{"data": obj{"issue": obj{"id": "x"}, "issues": obj{"nodes": []any{obj{"id": "x"}}, "pageInfo": obj{"hasNextPage": false}}}}
			if errors {
				data["errors"] = []any{obj{"message": "private"}}
			}
			return 200, data
		})
		for _, p := range []obj{{"operation": "getIssue", "issueId": "ENG-7"}, {"operation": "listIssues"}} {
			items, err := run(server, p)
			if errors {
				if err == nil || strings.Contains(err.Error(), "private") {
					t.Fatal(err)
				}
			} else if err != nil || len(items) != 1 || items[0].JSON["id"] != "x" {
				t.Fatal(items, err)
			}
		}
		c := (*requests)[0]
		if c.Body["variables"].(map[string]any)["id"] != "ENG-7" || strings.Contains(c.Body["query"].(string), "ENG-7") {
			t.Fatal(c)
		}
	}
}

func TestGraphQLPaginationValidation(t *testing.T) {
	const def = `{"format":1,"type":"example.api","version":1,"displayName":"Example","baseUrl":"https://example.invalid",
 "operations":{"list":{"displayName":"List","idempotent":true,"request":{"method":"POST","path":"/graphql","body":{"variables":{}}},
 "pagination":{"next":"{{ response.body.next }}","graphqlVariable":"after"}}}}`
	if _, err := Load([]byte(def)); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{
		`"idempotent":true`:         `"idempotent":false`,
		`"variables":{}`:            `"variables":{"after":"unsafe"}`,
		`"graphqlVariable":"after"`: `"graphqlVariable":"after","param":"after"`,
		`"variables"`:               `"other"`,
	} {
		if _, err := Load([]byte(strings.Replace(def, from, to, 1))); err == nil {
			t.Errorf("accepted %s", to)
		}
	}
}

func TestGitHubIssues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
			t.Error("wrong request")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/org/repo/issues":
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("per_page") != "100" {
				t.Error(r.URL)
			}
			w.Header().Set("Link", `<http://`+r.Host+`/page?cursor=a%2Bb>; rel="next", <http://`+r.Host+`/end>; rel="last"`)
			fmt.Fprint(w, `[{"number":1,"title":"Bug"}]`)
		case "/page":
			if r.URL.RawQuery != "cursor=a%2Bb" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `[{"number":2,"pull_request":{}}]`)
		case "/repos/org/repo/issues/1":
			fmt.Fprint(w, `{"number":1,"title":"Bug"}`)
		case "/repos/org/foreign/issues":
			w.Header().Set("Link", `<https://elsewhere.invalid/>; rel="next"`)
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	run := func(p map[string]any) ([]sdk.Item, error) {
		p["owner"] = "org"
		return serviceRun(t, srv, "github", "https://api.github.com", p)
	}
	got, err := run(map[string]any{"operation": "listIssues", "repo": "repo"})
	if err != nil || len(got) != 2 || got[0].JSON["isPullRequest"] != false || got[1].JSON["isPullRequest"] != true {
		t.Fatal(got, err)
	}
	got, err = run(map[string]any{"operation": "getIssue", "repo": "repo", "number": 1})
	if err != nil || len(got) != 1 || got[0].JSON["title"] != "Bug" {
		t.Fatal(got, err)
	}
	if _, err := run(map[string]any{"operation": "listIssues", "repo": "foreign"}); err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatal(err)
	}
}
