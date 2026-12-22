package declarative

import (
	"net/http"
	"os"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

// TestCatalogTemplate runs the contribution example outside the embedded catalog.
func TestCatalogTemplate(t *testing.T) {
	raw, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	def, err := Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	server, _ := fakeAPI(t, func(r *http.Request) (int, any) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fake-token" {
			t.Error("wrong request method or credential")
		}
		switch r.URL.EscapedPath() {
		case "/v1/products/A%2FB":
			return http.StatusOK, map[string]any{"sku": "A/B", "name": "Pen", "cost": 9}
		case "/v1/products/missing":
			return http.StatusNotFound, nil
		default:
			t.Errorf("unexpected path %s", r.URL.EscapedPath())
			return http.StatusBadRequest, nil
		}
	})
	node := New(def, server.Client()).WithBaseURL(server.URL + "/v1")
	if err := node.ValidateParams(map[string]any{"operation": "getProduct"}); err == nil {
		t.Fatal("missing SKU accepted")
	}
	in := &sdktest.Input{
		Ports:       map[string][]sdk.Item{"main": {{JSON: map[string]any{}}}},
		Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("test", "catalogApi", map[string]any{"token": "fake-token"})},
		Params:      map[string]any{"operation": "getProduct", "sku": "A/B"},
	}
	out, err := sdktest.Run(t.Context(), node, in)
	if err != nil {
		t.Fatal(err)
	}
	if items := out.Ports["main"]; len(items) != 1 || items[0].JSON["name"] != "Pen" || len(items[0].JSON) != 2 {
		t.Fatal(items)
	}
	in.Params["sku"] = "missing"
	if _, err := sdktest.Run(t.Context(), node, in); err == nil || sdk.IsRetryable(err) {
		t.Fatalf("expected permanent error, got %v", err)
	}
}
