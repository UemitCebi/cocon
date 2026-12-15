// Package llm holds the LLM node llm.prompt@1 and the llmProvider
// credential (ADR 0012, ADR 0035): one prompt per item, answered as text or
// as JSON matching a schema, by Anthropic's Messages API or any service that
// speaks OpenAI's chat completions.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/schema"
	"cocon.xebi.io/pkg/sdk"
)

const (
	credType         = "llmProvider"
	defaultMaxTokens = 4096
	maxMaxTokens     = 16000 // non-streaming requests; longer answers need streaming
	maxPromptBytes   = 1 << 20
	maxResponseBytes = 8 << 20
	requestTimeout   = 10 * time.Minute
)

// CredentialType is the llmProvider credential: the tenant's own key.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: credType, DisplayName: "LLM provider", Fields: []sdk.CredentialField{
		{Name: "provider", DisplayName: "Provider: anthropic, or openai for any OpenAI-compatible API", Required: true},
		{Name: "apiKey", DisplayName: "API key", Secret: true},
		{Name: "baseUrl", DisplayName: "Base URL (optional; for openai include /v1, e.g. http://ollama:11434/v1)"},
		{Name: "models", DisplayName: "Allowed models (optional, comma-separated)"},
	}}
}

// Node is llm.prompt@1.
type Node struct {
	client *http.Client
}

// New returns the node; requests go through client (a netguard client in
// production).
func New(client *http.Client) *Node { return &Node{client: client} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "llm.prompt", Version: 1, Mode: sdk.ModePerItem, DisplayName: "LLM", Category: "action",
		Description: "Sends one prompt per item to an LLM and adds the answer to the item: text, or JSON matching a schema.",
		Inputs:      mainPort, Outputs: mainPort,
		Idempotent:  true, // no side effects; a repeat only costs tokens
		Credentials: []sdk.CredentialSlot{{Name: "llm", Types: []string{credType}, Required: true}},
		Params: json.RawMessage(`{"type":"object","required":["model","prompt"],"properties":{
			"model":{"type":"string","description":"the provider's model ID, e.g. claude-haiku-5-5"},
			"prompt":{"type":"string","description":"the user message; use expressions for item data"},
			"system":{"type":"string","description":"instructions that apply to every item"},
			"schema":{"type":"object","description":"JSON Schema of the answer; the answer is then parsed JSON, checked against it"},
			"maxTokens":{"type":"integer","minimum":1,"maximum":16000,"default":4096,"description":"upper bound of the answer; an answer cut off there fails the item"},
			"effort":{"enum":["low","medium","high","xhigh","max"],"description":"Anthropic only: how much the model thinks; low suits classification"},
			"outputField":{"type":"string","default":"response","description":"field that receives the answer; the item's other fields are kept"}}}`),
	}
}

// ValidateParams implements sdk.ParamValidator: a literal schema must be one
// cocon can check answers against.
func (*Node) ValidateParams(p map[string]any) error {
	if s, ok := p["schema"].(map[string]any); ok {
		raw, _ := json.Marshal(s)
		if _, err := schema.CompileValidator(raw); err != nil {
			return fmt.Errorf("schema: %w", err)
		}
	}
	return nil
}

type params struct {
	Model       string         `json:"model"`
	Prompt      string         `json:"prompt"`
	System      string         `json:"system"`
	Schema      map[string]any `json:"schema"`
	MaxTokens   int            `json:"maxTokens"`
	Effort      string         `json:"effort"`
	OutputField string         `json:"outputField"`
}

// request is what a provider adapter sends.
type request struct {
	params
	schemaJSON json.RawMessage
}

// answer is what a provider adapter returns.
type answer struct {
	text  string
	usage sdk.Usage
}

// provider is one API shape.
type provider interface {
	call(ctx context.Context, client *http.Client, c sdk.Credential, r request, record func(sdk.Usage)) (answer, error)
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	cred, err := in.Credential("llm")
	if err != nil {
		return err
	}
	prov, err := providerOf(cred)
	if err != nil {
		return err
	}
	allowed := allowedModels(cred)
	record := func(u sdk.Usage) { _ = sdk.RecordUsage(out, u) }
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, item sdk.Item) ([]sdk.Item, error) {
		var p params
		for _, name := range []string{"model", "prompt", "system", "schema", "maxTokens", "effort", "outputField"} {
			if err := in.ParamInto(name, i, fieldPtr(&p, name)); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		p.Model = strings.TrimSpace(p.Model)
		p.MaxTokens = cmpOr(p.MaxTokens, defaultMaxTokens)
		p.OutputField = cmpOr(p.OutputField, "response")
		switch {
		case p.Model == "":
			return nil, sdk.Permanent(errors.New("model is required"))
		case allowed != nil && !slices.Contains(allowed, p.Model):
			return nil, sdk.Permanent(fmt.Errorf("model %q is not allowed by the credential (allowed: %s)", p.Model, strings.Join(allowed, ", ")))
		case strings.TrimSpace(p.Prompt) == "":
			return nil, sdk.Permanent(errors.New("prompt is empty"))
		case len(p.Prompt)+len(p.System) > maxPromptBytes:
			return nil, sdk.Permanent(fmt.Errorf("prompt and system are larger than %d KiB", maxPromptBytes>>10))
		case p.MaxTokens < 1 || p.MaxTokens > maxMaxTokens:
			return nil, sdk.Permanent(fmt.Errorf("maxTokens must be between 1 and %d", maxMaxTokens))
		}
		r := request{params: p}
		var check *schema.Validator
		if p.Schema != nil {
			r.schemaJSON, _ = json.Marshal(p.Schema)
			if check, err = schema.CompileValidator(r.schemaJSON); err != nil {
				return nil, sdk.Permanent(fmt.Errorf("schema: %w", err))
			}
		}
		ctx, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		a, err := prov.call(ctx, n.client, cred, r, record)
		if err != nil {
			return nil, err
		}
		var value any = a.text
		if check != nil {
			var v any
			if err := sdk.DecodeJSON([]byte(strings.TrimSpace(a.text)), &v); err != nil {
				// Another attempt usually produces valid JSON.
				return nil, sdk.Retryable(errors.New("the model's answer is not valid JSON"))
			}
			if probs := check.Validate(v, false); len(probs) > 0 {
				return nil, sdk.Retryable(fmt.Errorf("the model's answer does not match the schema: %s", probs[0].Error()))
			}
			value = v
		}
		j := maps.Clone(item.JSON)
		if j == nil {
			j = map[string]any{}
		}
		j[p.OutputField] = value
		return []sdk.Item{{JSON: j, Binary: item.Binary}}, nil
	})
}

func providerOf(c sdk.Credential) (provider, error) {
	key := c.String("apiKey")
	base := strings.TrimRight(strings.TrimSpace(c.String("baseUrl")), "/")
	var p provider
	switch strings.ToLower(strings.TrimSpace(c.String("provider"))) {
	case "anthropic":
		if key == "" {
			return nil, sdk.Permanent(errors.New("llmProvider: apiKey is required for anthropic"))
		}
		p = anthropic{base: cmpOr(base, "https://api.anthropic.com")}
	case "openai":
		p = openAI{base: cmpOr(base, "https://api.openai.com/v1"), official: base == ""}
		base = cmpOr(base, "https://api.openai.com/v1")
	default:
		return nil, sdk.Permanent(fmt.Errorf("llmProvider: provider must be anthropic or openai, got %q", c.String("provider")))
	}
	if base != "" {
		u, err := url.Parse(base)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, sdk.Permanent(errors.New("llmProvider: baseUrl must be an absolute http(s) URL"))
		}
		// A key never travels unencrypted, except to this machine.
		if u.Scheme == "http" && key != "" && !isLoopback(u.Hostname()) {
			return nil, sdk.Permanent(errors.New("llmProvider: baseUrl must be https when an apiKey is set"))
		}
	}
	return p, nil
}

func allowedModels(c sdk.Credential) []string {
	var out []string
	for m := range strings.SplitSeq(c.String("models"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// post sends a JSON request and returns the body of a 2xx answer; other
// statuses become errors from describe, classified by status.
func post(ctx context.Context, client *http.Client, u string, headers map[string]string, body any, describe func([]byte) string) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, sdk.Permanent(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(string(b)))
	if err != nil {
		return nil, sdk.Permanent(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, sdk.Permanent(err)
		}
		return nil, sdk.Retryable(fmt.Errorf("LLM request: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readLimited(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		err := fmt.Errorf("LLM API: HTTP %s: %s", resp.Status, describe(raw))
		switch {
		case resp.StatusCode == 408 || resp.StatusCode == 409 || resp.StatusCode == 429 || resp.StatusCode >= 500:
			return nil, sdk.Retryable(err)
		default:
			return nil, sdk.Permanent(err)
		}
	}
	return raw, nil
}

func readLimited(resp *http.Response) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, sdk.Retryable(fmt.Errorf("read LLM response: %w", err))
	}
	if len(raw) > maxResponseBytes {
		return nil, sdk.Permanent(fmt.Errorf("LLM response larger than %d MiB", maxResponseBytes>>20))
	}
	return raw, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func fieldPtr(p *params, name string) any {
	switch name {
	case "model":
		return &p.Model
	case "prompt":
		return &p.Prompt
	case "system":
		return &p.System
	case "schema":
		return &p.Schema
	case "maxTokens":
		return &p.MaxTokens
	case "effort":
		return &p.Effort
	default:
		return &p.OutputField
	}
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
