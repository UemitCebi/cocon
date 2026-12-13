package webhook_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // test vector for the sha1 option
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/nodes/webhook"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func mac(secret, body string, sha1Alg bool) []byte {
	newHash := sha256.New
	if sha1Alg {
		newHash = sha1.New
	}
	m := hmac.New(newHash, []byte(secret))
	m.Write([]byte(body))
	return m.Sum(nil)
}

func TestAuthenticate(t *testing.T) {
	body := `{"a":1}`
	now := time.Unix(1_700_000_000, 0)
	stripeSig := func(ts int64, secret string) string {
		return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac(secret, fmt.Sprintf("%d.%s", ts, body), false)))
	}
	tests := []struct {
		name    string
		cred    sdk.Credential
		headers map[string]string
		ok      bool
		drop    string
	}{
		{"header ok", sdk.NewCredential("1", "httpHeader", map[string]any{"name": "X-Token", "value": "s3cret"}), map[string]string{"X-Token": "s3cret"}, true, "X-Token"},
		{"header wrong", sdk.NewCredential("1", "httpHeader", map[string]any{"name": "X-Token", "value": "s3cret"}), map[string]string{"X-Token": "nope"}, false, "X-Token"},
		{"header missing", sdk.NewCredential("1", "httpHeader", map[string]any{"name": "X-Token", "value": "s3cret"}), nil, false, "X-Token"},
		{"basic ok", sdk.NewCredential("1", "httpBasic", map[string]any{"user": "u", "password": "p"}),
			map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))}, true, "Authorization"},
		{"basic wrong", sdk.NewCredential("1", "httpBasic", map[string]any{"user": "u", "password": "p"}),
			map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("u:x"))}, false, "Authorization"},
		{"hmac github", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "k", "prefix": "sha256="}),
			map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac("k", body, false))}, true, "X-Hub-Signature-256"},
		{"hmac wrong secret", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "k", "prefix": "sha256="}),
			map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac("other", body, false))}, false, "X-Hub-Signature-256"},
		{"hmac missing prefix", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "k", "prefix": "sha256="}),
			map[string]string{"X-Hub-Signature-256": hex.EncodeToString(mac("k", body, false))}, false, "X-Hub-Signature-256"},
		{"hmac sha1 base64", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "k", "header": "X-Sig", "algorithm": "sha1", "encoding": "base64"}),
			map[string]string{"X-Sig": base64.StdEncoding.EncodeToString(mac("k", body, true))}, true, "X-Sig"},
		{"stripe ok", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "whsec", "format": "stripe"}),
			map[string]string{"Stripe-Signature": stripeSig(now.Unix()-10, "whsec")}, true, "Stripe-Signature"},
		{"stripe too old", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "whsec", "format": "stripe"}),
			map[string]string{"Stripe-Signature": stripeSig(now.Unix()-301, "whsec")}, false, "Stripe-Signature"},
		{"stripe wrong", sdk.NewCredential("1", "webhookHmac", map[string]any{"secret": "whsec", "format": "stripe"}),
			map[string]string{"Stripe-Signature": stripeSig(now.Unix(), "other")}, false, "Stripe-Signature"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tt.headers {
				h.Set(k, v)
			}
			drop, err := webhook.Authenticate(tt.cred, h, []byte(body), now)
			if tt.ok != (err == nil) || (!tt.ok && !errors.Is(err, webhook.ErrUnauthorized)) {
				t.Errorf("err = %v, want ok=%v", err, tt.ok)
			}
			if drop != tt.drop {
				t.Errorf("drop = %q, want %q", drop, tt.drop)
			}
		})
	}
	if _, err := webhook.Authenticate(sdk.NewCredential("1", "httpBearer", nil), http.Header{}, nil, now); err == nil || errors.Is(err, webhook.ErrUnauthorized) {
		t.Errorf("unsupported type: err = %v", err)
	}
}

func TestItem(t *testing.T) {
	req := func(ct, body string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/hooks/acme/orders?x=1&x=2&y=3", strings.NewReader(body))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		r.Header.Set("X-Token", "secret")
		r.Header.Set("Cookie", "session=1")
		r.Header.Add("X-Multi", "a")
		r.Header.Add("X-Multi", "b")
		return r
	}
	it := webhook.Item(req("application/json; charset=utf-8", `{"n":12345678901234567890}`), "orders", []byte(`{"n":12345678901234567890}`), "x-token")
	headers := it["headers"].(map[string]any)
	if _, ok := headers["x-token"]; ok {
		t.Error("auth header must be dropped")
	}
	if _, ok := headers["cookie"]; ok {
		t.Error("cookies must be dropped")
	}
	if headers["x-multi"] != "a, b" || it["method"] != "POST" || it["path"] != "orders" {
		t.Errorf("item = %v", it)
	}
	if q := it["query"].(map[string]any); q["x"] != "2" || q["y"] != "3" {
		t.Errorf("query = %v", q)
	}
	if n := it["body"].(map[string]any)["n"]; fmt.Sprint(n) != "12345678901234567890" {
		t.Errorf("big number lost: %v", n)
	}
	form := webhook.Item(req("application/x-www-form-urlencoded", "a=1&b=2"), "p", []byte("a=1&b=2"), "")
	if b := form["body"].(map[string]any); b["a"] != "1" || b["b"] != "2" {
		t.Errorf("form = %v", form["body"])
	}
	text := webhook.Item(req("text/plain", "hello"), "p", []byte("hello"), "")
	if text["body"] != "hello" {
		t.Errorf("text = %v", text["body"])
	}
	badJSON := webhook.Item(req("application/json", "{"), "p", []byte("{"), "")
	if badJSON["body"] != "{" {
		t.Errorf("invalid JSON must fall back to text, got %v", badJSON["body"])
	}
	bin := webhook.Item(req("application/octet-stream", ""), "p", []byte{0xff, 0xfe}, "")
	if bin["bodyBase64"] != "//4=" || bin["body"] != nil {
		t.Errorf("binary = %v", bin)
	}
	if empty := webhook.Item(req("", ""), "p", nil, ""); empty["body"] != nil {
		t.Errorf("empty body = %v", empty["body"])
	}
}

func TestRespond(t *testing.T) {
	items := sdktest.Items(map[string]any{"id": 1}, map[string]any{"id": 2})
	tests := []struct {
		name   string
		params map[string]any
		status int
		body   string
		ct     string
	}{
		{"first item", nil, 200, `{"id":1}`, "application/json"},
		{"all items", map[string]any{"respondWith": "allItems", "statusCode": 201}, 201, `[{"id":1},{"id":2}]`, "application/json"},
		{"json", map[string]any{"respondWith": "json", "body": map[string]any{"ok": true}}, 200, `{"ok":true}`, "application/json"},
		{"text", map[string]any{"respondWith": "text", "body": "done", "headers": map[string]any{"X-A": "b"}}, 200, "done", "text/plain; charset=utf-8"},
		{"own content type", map[string]any{"respondWith": "text", "body": "<p/>", "headers": map[string]any{"content-type": "text/html"}}, 200, "<p/>", ""},
		{"no data", map[string]any{"respondWith": "noData", "statusCode": 204}, 204, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := sdktest.Run(context.Background(), webhook.Respond{}, &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: tt.params})
			if err != nil {
				t.Fatal(err)
			}
			r := out.Response
			if r == nil || r.Status != tt.status || string(r.Body) != tt.body || r.Headers["Content-Type"] != tt.ct {
				t.Fatalf("response = %+v (body %q)", r, r.Body)
			}
			if len(out.Ports["main"]) != 2 {
				t.Errorf("items must pass through: %v", out.Ports)
			}
		})
	}
	if _, err := sdktest.Run(context.Background(), webhook.Respond{}, &sdktest.Input{Params: map[string]any{"statusCode": 700}}); err == nil {
		t.Error("status 700 must fail")
	}
	out, err := sdktest.Run(context.Background(), webhook.Respond{}, &sdktest.Input{})
	if err != nil || string(out.Response.Body) != "{}" {
		t.Errorf("no items: %v %+v", err, out.Response)
	}
}
