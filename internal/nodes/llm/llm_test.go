package llm_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/llm"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

// fakeLLM answers with a fixed status and body and keeps the last request.
type fakeLLM struct {
	status  int
	reply   string
	path    string
	headers http.Header
	body    obj
	srv     *httptest.Server
}

func newFake(t *testing.T) *fakeLLM {
	f := &fakeLLM{status: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.path, f.headers = r.URL.Path, r.Header.Clone()
		f.body = obj{}
		_ = json.NewDecoder(r.Body).Decode(&f.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.reply))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func run(t *testing.T, cred sdk.Credential, params obj, items ...obj) (*sdktest.Output, error) {
	t.Helper()
	if len(items) == 0 {
		items = []obj{{"id": 7, "text": "My invoice is wrong"}}
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(items...)}, Params: params,
		Info: sdk.ExecutionInfo{ExecutionID: "e1", NodeID: "llm"}, Credentials: map[string]sdk.Credential{"llm": cred}}
	client := netguard.NewClient(netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, netguard.Options{})
	return sdktest.Run(context.Background(), llm.New(client), in)
}

func cred(provider, base string, extra obj) sdk.Credential {
	d := obj{"provider": provider, "apiKey": "sk-test-secret", "baseUrl": base}
	for k, v := range extra {
		d[k] = v
	}
	return sdk.NewCredential("c1", "llmProvider", d)
}

func TestAnthropic(t *testing.T) {
	f := newFake(t)
	c := cred("anthropic", f.srv.URL, nil)

	t.Run("text answer", func(t *testing.T) {
		f.status, f.reply = 200, `{"content":[{"type":"thinking","thinking":""},{"type":"text","text":"billing"}],"stop_reason":"end_turn",
			"usage":{"input_tokens":20,"cache_read_input_tokens":5,"output_tokens":3}}`
		out, err := run(t, c, obj{"model": "claude-haiku-5-5", "system": "Classify.", "prompt": "My invoice is wrong", "maxTokens": json.Number("64")})
		if err != nil {
			t.Fatal(err)
		}
		if f.path != "/v1/messages" || f.headers.Get("x-api-key") != "sk-test-secret" || f.headers.Get("anthropic-version") != "2026-10-21" {
			t.Errorf("request %s %v", f.path, f.headers)
		}
		if f.body["model"] != "claude-haiku-5-5" || f.body["system"] != "Classify." || f.body["max_tokens"] != 64.0 || f.body["output_config"] != nil {
			t.Errorf("body %v", f.body)
		}
		if _, ok := f.body["temperature"]; ok {
			t.Error("temperature sent")
		}
		if m := f.body["messages"].([]any)[0].(obj); m["role"] != "user" || m["content"] != "My invoice is wrong" {
			t.Errorf("message %v", m)
		}
		got := out.Ports["main"][0].JSON
		if got["response"] != "billing" || got["id"] != json.Number("7") {
			t.Errorf("item %v", got)
		}
		if out.Usage != (sdk.Usage{InputTokens: 25, OutputTokens: 3}) {
			t.Errorf("usage %+v", out.Usage)
		}
	})

	schema := obj{"type": "object", "required": []any{"label"}, "properties": obj{"label": obj{"enum": []any{"billing", "bug"}}}}
	t.Run("structured answer", func(t *testing.T) {
		f.reply = `{"content":[{"type":"text","text":"{\"label\":\"billing\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":30,"output_tokens":6}}`
		out, err := run(t, c, obj{"model": "claude-haiku-5-5", "prompt": "x", "schema": schema, "effort": "low", "outputField": "class"})
		if err != nil {
			t.Fatal(err)
		}
		cfg, _ := f.body["output_config"].(obj)
		format, _ := cfg["format"].(obj)
		if cfg["effort"] != "low" || format["type"] != "json_schema" || format["schema"] == nil {
			t.Errorf("output_config %v", cfg)
		}
		if got := out.Ports["main"][0].JSON["class"]; got.(obj)["label"] != "billing" {
			t.Errorf("class %v", got)
		}
	})

	t.Run("an answer that misses the schema is retryable and its tokens count", func(t *testing.T) {
		f.reply = `{"content":[{"type":"text","text":"{\"label\":\"other\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":30,"output_tokens":6}}`
		out, err := run(t, c, obj{"model": "m", "prompt": "x", "schema": schema})
		if err == nil || !sdk.IsRetryable(err) || !strings.Contains(err.Error(), "does not match the schema") {
			t.Fatalf("err %v", err)
		}
		if out.Usage.OutputTokens != 6 {
			t.Errorf("usage %+v", out.Usage)
		}
	})

	t.Run("stop reasons", func(t *testing.T) {
		f.reply = `{"content":[{"type":"text","text":"partial"}],"stop_reason":"max_tokens","usage":{}}`
		if _, err := run(t, c, obj{"model": "m", "prompt": "x"}); err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "raise maxTokens") {
			t.Errorf("max_tokens: %v", err)
		}
		f.reply = `{"content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"usage":{}}`
		if _, err := run(t, c, obj{"model": "m", "prompt": "x"}); err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "declined the request (cyber)") {
			t.Errorf("refusal: %v", err)
		}
	})

	t.Run("API errors", func(t *testing.T) {
		for _, tc := range []struct {
			status    int
			retryable bool
		}{{429, true}, {529, true}, {500, true}, {400, false}, {401, false}, {404, false}} {
			f.status, f.reply = tc.status, `{"type":"error","error":{"type":"some_error","message":"details here"}}`
			_, err := run(t, c, obj{"model": "m", "prompt": "x"})
			if err == nil || sdk.IsRetryable(err) != tc.retryable || !strings.Contains(err.Error(), "some_error: details here") || strings.Contains(err.Error(), "sk-test") {
				t.Errorf("%d: %v", tc.status, err)
			}
		}
		f.status = 200
	})
}

func TestOpenAICompatible(t *testing.T) {
	f := newFake(t)
	f.reply = `{"choices":[{"message":{"content":"{\"label\":\"bug\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":4}}`
	schema := obj{"type": "object", "properties": obj{"label": obj{"type": "string"}}}
	out, err := run(t, cred("openai", f.srv.URL+"/v1", nil), obj{"model": "llama3", "system": "Classify.", "prompt": "x", "schema": schema})
	if err != nil {
		t.Fatal(err)
	}
	if f.path != "/v1/chat/completions" || f.headers.Get("Authorization") != "Bearer sk-test-secret" {
		t.Errorf("request %s %v", f.path, f.headers)
	}
	msgs := f.body["messages"].([]any)
	rf, _ := f.body["response_format"].(obj)
	if len(msgs) != 2 || msgs[0].(obj)["role"] != "system" || f.body["max_tokens"] != 4096.0 || rf["type"] != "json_schema" {
		t.Errorf("body %v", f.body)
	}
	if got := out.Ports["main"][0].JSON["response"]; got.(obj)["label"] != "bug" || out.Usage != (sdk.Usage{InputTokens: 11, OutputTokens: 4}) {
		t.Errorf("answer %v usage %+v", got, out.Usage)
	}

	// A local server without a key (Ollama) gets no Authorization header.
	f.reply = `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{}}`
	if _, err := run(t, sdk.NewCredential("c2", "llmProvider", obj{"provider": "openai", "baseUrl": f.srv.URL + "/v1"}), obj{"model": "m", "prompt": "x"}); err != nil {
		t.Fatal(err)
	}
	if h := f.headers.Get("Authorization"); h != "" {
		t.Errorf("authorization %q", h)
	}

	f.reply = `{"choices":[{"message":{"content":"par"},"finish_reason":"length"}],"usage":{}}`
	if _, err := run(t, cred("openai", f.srv.URL+"/v1", nil), obj{"model": "m", "prompt": "x"}); err == nil || sdk.IsRetryable(err) {
		t.Errorf("length: %v", err)
	}
	f.status, f.reply = 503, `{"error":"model is loading"}`
	if _, err := run(t, cred("openai", f.srv.URL+"/v1", nil), obj{"model": "m", "prompt": "x"}); err == nil || !sdk.IsRetryable(err) || !strings.Contains(err.Error(), "model is loading") {
		t.Errorf("503: %v", err)
	}
}

func TestCredentialAndParams(t *testing.T) {
	f := newFake(t)
	f.reply = `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{}}`
	for name, tc := range map[string]struct {
		cred   sdk.Credential
		params obj
		want   string
	}{
		"model not allowed": {cred("anthropic", f.srv.URL, obj{"models": "claude-haiku-5-5, claude-sonnet-5-5"}), obj{"model": "claude-opus-5-5", "prompt": "x"}, "not allowed by the credential"},
		"unknown provider":  {cred("mistral", f.srv.URL, nil), obj{"model": "m", "prompt": "x"}, "anthropic or openai"},
		"anthropic key":     {sdk.NewCredential("c", "llmProvider", obj{"provider": "anthropic", "baseUrl": f.srv.URL}), obj{"model": "m", "prompt": "x"}, "apiKey is required"},
		"key over http":     {cred("openai", "http://llm.example.com/v1", nil), obj{"model": "m", "prompt": "x"}, "must be https"},
		"empty prompt":      {cred("anthropic", f.srv.URL, nil), obj{"model": "m", "prompt": " "}, "prompt is empty"},
		"maxTokens":         {cred("anthropic", f.srv.URL, nil), obj{"model": "m", "prompt": "x", "maxTokens": json.Number("20000")}, "maxTokens must be"},
	} {
		if _, err := run(t, tc.cred, tc.params); err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := run(t, cred("anthropic", f.srv.URL, obj{"models": "m"}), obj{"model": "m", "prompt": "x"}); err != nil {
		t.Errorf("allowed model: %v", err)
	}
	n := llm.New(http.DefaultClient)
	if err := n.ValidateParams(obj{"schema": obj{"oneOf": []any{}}}); err == nil {
		t.Error("unsupported schema keyword accepted")
	}
	if err := n.ValidateParams(obj{"schema": obj{"type": "object"}}); err != nil {
		t.Errorf("valid schema: %v", err)
	}
}
