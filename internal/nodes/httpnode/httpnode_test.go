package httpnode_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

// echo returns the request it received as JSON.
func echo() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status/429":
			w.WriteHeader(429)
			_, _ = w.Write([]byte("slow down"))
			return
		case "/status/404":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"nope"}`))
			return
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("hello"))
			return
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("x", httpnode.MaxResponseBytes+1)))
			return
		}
		body, _ := io.ReadAll(r.Body)
		user, pass, _ := r.BasicAuth()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(obj{
			"method": r.Method, "path": r.URL.Path, "query": r.URL.Query(), "body": string(body),
			"contentType": r.Header.Get("Content-Type"), "auth": r.Header.Get("Authorization"),
			"x": r.Header.Get("X-Api-Key"), "user": user, "pass": pass, "idem": r.Header.Get("Idempotency-Key"),
			"big": json.Number("9007199254740993"),
		})
	}))
}

func loopbackClient() *http.Client {
	return netguard.NewClient(netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, netguard.Options{})
}

func run(t *testing.T, params obj, cred *sdk.Credential) (*sdktest.Output, error) {
	t.Helper()
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: params,
		Info: sdk.ExecutionInfo{ExecutionID: "e1", NodeID: "h", Scope: ""}}
	if cred != nil {
		in.Credentials = map[string]sdk.Credential{"auth": *cred}
	}
	return sdktest.Run(context.Background(), httpnode.New(loopbackClient()), in)
}

func response(t *testing.T, out *sdktest.Output) obj {
	t.Helper()
	items := out.Ports["main"]
	if len(items) != 1 {
		t.Fatalf("got %d items", len(items))
	}
	return items[0].JSON
}

func TestRequests(t *testing.T) {
	srv := echo()
	defer srv.Close()

	t.Run("GET with query, exact numbers", func(t *testing.T) {
		out, err := run(t, obj{"url": srv.URL + "/a?x=1", "query": obj{"y": "2", "z": []any{"a", "b"}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		res := response(t, out)
		body := res["body"].(map[string]any)
		q := body["query"].(map[string]any)
		if res["statusCode"] != 200 || body["method"] != "GET" || len(q["z"].([]any)) != 2 || q["x"].([]any)[0] != "1" {
			t.Errorf("got %v", res)
		}
		if body["big"].(json.Number).String() != "9007199254740993" {
			t.Errorf("big = %v", body["big"])
		}
		if res["headers"].(map[string]any)["content-type"] != "application/json" {
			t.Errorf("headers %v", res["headers"])
		}
	})

	t.Run("POST JSON body by default", func(t *testing.T) {
		out, err := run(t, obj{"method": "POST", "url": srv.URL, "body": obj{"a": json.Number("1")}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b := response(t, out)["body"].(map[string]any)
		if b["body"] != `{"a":1}` || b["contentType"] != "application/json" {
			t.Errorf("got %v", b)
		}
	})

	t.Run("form body and custom header", func(t *testing.T) {
		out, err := run(t, obj{"method": "POST", "url": srv.URL, "bodyType": "form", "body": obj{"q": "a b"}, "headers": obj{"X-Api-Key": "k1"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b := response(t, out)["body"].(map[string]any)
		if b["body"] != "q=a+b" || b["contentType"] != "application/x-www-form-urlencoded" || b["x"] != "k1" {
			t.Errorf("got %v", b)
		}
	})

	t.Run("text response", func(t *testing.T) {
		out, err := run(t, obj{"url": srv.URL + "/text"}, nil)
		if err != nil || response(t, out)["body"] != "hello" {
			t.Fatalf("got %v %v", out, err)
		}
	})

	t.Run("auth types", func(t *testing.T) {
		cases := []struct {
			cred  sdk.Credential
			field string
			want  string
		}{
			{sdk.NewCredential("c", "httpBearer", obj{"token": "t0k"}), "auth", "Bearer t0k"},
			{sdk.NewCredential("c", "httpBasic", obj{"user": "u", "password": "p"}), "pass", "p"},
			{sdk.NewCredential("c", "httpHeader", obj{"name": "X-Api-Key", "value": "v"}), "x", "v"},
		}
		for _, c := range cases {
			out, err := run(t, obj{"url": srv.URL, "headers": obj{"X-Api-Key": "overridden"}}, &c.cred)
			if err != nil {
				t.Fatal(err)
			}
			if got := response(t, out)["body"].(map[string]any)[c.field]; got != c.want {
				t.Errorf("%s: %s = %v", c.cred.Type, c.field, got)
			}
		}
		q := sdk.NewCredential("c", "httpQuery", obj{"name": "api_key", "value": "qv"})
		out, err := run(t, obj{"url": srv.URL}, &q)
		if err != nil || response(t, out)["body"].(map[string]any)["query"].(map[string]any)["api_key"].([]any)[0] != "qv" {
			t.Fatalf("query auth: %v %v", out, err)
		}
	})

	t.Run("idempotency key per item", func(t *testing.T) {
		out, err := run(t, obj{"method": "POST", "url": srv.URL, "idempotencyKey": true}, nil)
		if err != nil || response(t, out)["body"].(map[string]any)["idem"] != "e1:h:/0" {
			t.Fatalf("got %v %v", out, err)
		}
	})

	t.Run("status errors", func(t *testing.T) {
		_, err := run(t, obj{"url": srv.URL + "/status/429"}, nil)
		if err == nil || !sdk.IsRetryable(err) || !strings.Contains(err.Error(), "slow down") {
			t.Errorf("429: %v", err)
		}
		_, err = run(t, obj{"url": srv.URL + "/status/404"}, nil)
		if err == nil || sdk.IsRetryable(err) {
			t.Errorf("404: %v", err)
		}
		out, err := run(t, obj{"url": srv.URL + "/status/404", "neverError": true}, nil)
		if err != nil || response(t, out)["statusCode"] != 404 {
			t.Errorf("neverError: %v %v", out, err)
		}
	})

	t.Run("limits and validation", func(t *testing.T) {
		if _, err := run(t, obj{"url": srv.URL + "/big"}, nil); err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Errorf("big: %v", err)
		}
		for _, p := range []obj{{"url": "ftp://x"}, {"url": "/relative"}, {"url": srv.URL, "method": "TRACE"}, {"url": srv.URL, "timeout": "1h"}} {
			if _, err := run(t, p, nil); err == nil || sdk.IsRetryable(err) {
				t.Errorf("%v: %v", p, err)
			}
		}
	})
}

func TestBlockedDestinationIsPermanent(t *testing.T) {
	srv := echo()
	defer srv.Close()
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: obj{"url": srv.URL}}
	_, err := sdktest.Run(context.Background(), httpnode.New(netguard.NewClient(netguard.Policy{}, netguard.Options{})), in)
	if !netguard.IsBlocked(err) || sdk.IsRetryable(err) {
		t.Fatalf("got %v", err)
	}
}

func TestCredentialTypes(t *testing.T) {
	for _, ct := range httpnode.CredentialTypes() {
		if err := ct.Validate(obj{}); err == nil {
			t.Errorf("%s accepts empty data", ct.Type)
		}
	}
	bearer := httpnode.CredentialTypes()[1]
	if got := bearer.SecretValues(obj{"token": "abc"}); len(got) != 1 || got[0] != "abc" {
		t.Errorf("secrets %v", got)
	}
	if err := bearer.Validate(obj{"token": "x", "extra": 1}); err == nil {
		t.Error("unknown field accepted")
	}
}

// TestBinary: binary responses become binary data (file mode, or auto for
// non-text bodies) and binary data can be sent as the request body.
func TestBinary(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0, 0xff}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		case "/report":
			w.Header().Set("Content-Type", "text/csv")
			w.Header().Set("Content-Disposition", `attachment; filename="../q1.csv"`)
			_, _ = w.Write([]byte("a,b\n1,2\n"))
		case "/upload":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(obj{"len": len(body), "type": r.Header.Get("Content-Type"), "same": string(body) == string(png)})
		}
	}))
	defer srv.Close()
	node := httpnode.New(loopbackClient())
	ctx := context.Background()

	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: obj{"url": srv.URL + "/logo.png"}}
	out, err := sdktest.Run(ctx, node, in)
	if err != nil {
		t.Fatal(err)
	}
	it := out.Ports["main"][0]
	ref, ok := it.Binary["data"]
	if !ok || ref.MimeType != "image/png" || ref.FileName != "logo.png" || ref.Size != int64(len(png)) || string(in.Blobs[ref.ID]) != string(png) {
		t.Fatalf("auto binary: %+v %v", it.Binary, it.JSON)
	}
	if _, has := it.JSON["body"]; has || it.JSON["statusCode"] != 200 {
		t.Errorf("json %v", it.JSON)
	}

	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})},
		Params: obj{"url": srv.URL + "/report", "responseFormat": "file", "binaryField": "report"}}
	out, err = sdktest.Run(ctx, node, in)
	if err != nil {
		t.Fatal(err)
	}
	if ref := out.Ports["main"][0].Binary["report"]; ref.FileName != "q1.csv" || ref.MimeType != "text/csv" {
		t.Errorf("file mode: %+v", ref)
	}

	// Send the PNG back as the body of an upload.
	item := sdk.Item{JSON: obj{}, Binary: map[string]sdk.BlobRef{"data": ref}}
	in = &sdktest.Input{Ports: map[string][]sdk.Item{"main": {item}}, Blobs: in.Blobs,
		Params: obj{"method": "POST", "url": srv.URL + "/upload", "bodyType": "binary"}}
	in.Blobs[ref.ID] = png
	out, err = sdktest.Run(ctx, node, in)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := out.Ports["main"][0].JSON["body"].(obj); body["same"] != true || body["type"] != "image/png" {
		t.Errorf("upload: %v", out.Ports["main"][0].JSON)
	}
	in.Ports["main"] = sdktest.Items(obj{})
	if _, err := sdktest.Run(ctx, node, in); err == nil || !strings.Contains(err.Error(), `no binary data "data"`) {
		t.Errorf("missing binary: %v", err)
	}
}
