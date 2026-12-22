package declarative

import (
	"encoding/json"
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
