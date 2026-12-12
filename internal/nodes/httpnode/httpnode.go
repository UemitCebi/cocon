// Package httpnode implements the HTTP Request node and the HTTP credential
// types (ENGINE.md §8). All requests go through the netguard client.
package httpnode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/UemitCebi/cocon/internal/netguard"
	"github.com/UemitCebi/cocon/pkg/sdk"
)

// MaxResponseBytes caps a response body (same as the per-port output cap).
const MaxResponseBytes = 16 << 20

const (
	defaultTimeout = 30 * time.Second
	maxTimeout     = 5 * time.Minute
	errorBodyLen   = 512
)

// CredentialTypes returns the HTTP authentication credential types.
func CredentialTypes() []sdk.CredentialType {
	return []sdk.CredentialType{
		{Type: "httpBasic", DisplayName: "Basic Auth", Fields: []sdk.CredentialField{
			{Name: "user", DisplayName: "User", Required: true},
			{Name: "password", DisplayName: "Password", Secret: true, Required: true}}},
		{Type: "httpBearer", DisplayName: "Bearer Token", Fields: []sdk.CredentialField{
			{Name: "token", DisplayName: "Token", Secret: true, Required: true}}},
		{Type: "httpHeader", DisplayName: "Header Auth", Fields: []sdk.CredentialField{
			{Name: "name", DisplayName: "Header name", Required: true},
			{Name: "value", DisplayName: "Header value", Secret: true, Required: true}}},
		{Type: "httpQuery", DisplayName: "Query Auth", Fields: []sdk.CredentialField{
			{Name: "name", DisplayName: "Parameter name", Required: true},
			{Name: "value", DisplayName: "Parameter value", Secret: true, Required: true}}},
	}
}

var authTypes = []string{"httpBasic", "httpBearer", "httpHeader", "httpQuery"}

// Request is the http.request@1 node.
type Request struct {
	client *http.Client
}

// New returns the node using client (a netguard client in production).
func New(client *http.Client) *Request { return &Request{client: client} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Request) Describe() sdk.Description {
	return sdk.Description{Type: "http.request", Version: 1, DisplayName: "HTTP Request", Category: "action",
		Description: "Sends an HTTP request per item and returns status, headers and body.",
		Inputs:      mainPort, Outputs: mainPort,
		// Not idempotent in general (POST): after a crash the run is marked
		// interrupted instead of being sent twice.
		Idempotent:  false,
		Credentials: []sdk.CredentialSlot{{Name: "auth", Types: authTypes}},
		Params: json.RawMessage(`{"type":"object","required":["url"],"properties":{
			"method":{"enum":["GET","POST","PUT","PATCH","DELETE","HEAD","OPTIONS"],"default":"GET"},
			"url":{"type":"string"},
			"query":{"type":"object"},
			"headers":{"type":"object"},
			"bodyType":{"enum":["none","json","form","text"]},
			"body":{},
			"contentType":{"type":"string"},
			"responseFormat":{"enum":["auto","json","text"],"default":"auto"},
			"timeout":{"type":"string","default":"30s"},
			"neverError":{"type":"boolean","default":false},
			"idempotencyKey":{"type":"boolean","default":false}}}`),
	}
}

type params struct {
	Method         string         `json:"method"`
	URL            string         `json:"url"`
	Query          map[string]any `json:"query"`
	Headers        map[string]any `json:"headers"`
	BodyType       string         `json:"bodyType"`
	Body           any            `json:"body"`
	ContentType    string         `json:"contentType"`
	ResponseFormat string         `json:"responseFormat"`
	Timeout        string         `json:"timeout"`
	NeverError     bool           `json:"neverError"`
	IdempotencyKey bool           `json:"idempotencyKey"`
}

// paramNames are read per item (all may contain expressions).
var paramNames = []string{"method", "url", "query", "headers", "bodyType", "body", "contentType", "responseFormat", "timeout", "neverError", "idempotencyKey"}

func (r *Request) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	cred, err := in.Credential("auth")
	if err != nil && !errors.Is(err, sdk.ErrNoCredential) {
		return err
	}
	hasCred := err == nil
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, _ sdk.Item) ([]sdk.Item, error) {
		var p params
		for _, name := range paramNames {
			if err := in.ParamInto(name, i, fieldPtr(&p, name)); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		req, cancel, err := build(ctx, p)
		if err != nil {
			return nil, err
		}
		defer cancel()
		if hasCred {
			if err := applyAuth(req, cred); err != nil {
				return nil, err
			}
		}
		if p.IdempotencyKey {
			req.Header.Set("Idempotency-Key", in.Execution().IdempotencyKey()+"/"+strconv.Itoa(i))
		}
		res, err := r.do(req, p)
		if err != nil {
			return nil, err
		}
		return []sdk.Item{{JSON: res}}, nil
	})
}

func fieldPtr(p *params, name string) any {
	switch name {
	case "method":
		return &p.Method
	case "url":
		return &p.URL
	case "query":
		return &p.Query
	case "headers":
		return &p.Headers
	case "bodyType":
		return &p.BodyType
	case "body":
		return &p.Body
	case "contentType":
		return &p.ContentType
	case "responseFormat":
		return &p.ResponseFormat
	case "timeout":
		return &p.Timeout
	case "neverError":
		return &p.NeverError
	default:
		return &p.IdempotencyKey
	}
}

func build(ctx context.Context, p params) (*http.Request, context.CancelFunc, error) {
	method := strings.ToUpper(cmpOr(p.Method, http.MethodGet))
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}, method) {
		return nil, nil, sdk.Permanent(fmt.Errorf("unsupported method %q", p.Method))
	}
	u, err := url.Parse(strings.TrimSpace(p.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, nil, sdk.Permanent(fmt.Errorf("url must be an absolute http(s) URL, got %q", p.URL))
	}
	if len(p.Query) > 0 {
		q := u.Query()
		for k, v := range p.Query {
			for _, s := range values(v) {
				q.Add(k, s)
			}
		}
		u.RawQuery = q.Encode()
	}
	timeout := defaultTimeout
	if p.Timeout != "" {
		d, err := time.ParseDuration(p.Timeout)
		if err != nil || d <= 0 || d > maxTimeout {
			return nil, nil, sdk.Permanent(fmt.Errorf("timeout must be a duration up to %s, got %q", maxTimeout, p.Timeout))
		}
		timeout = d
	}
	body, contentType, err := encodeBody(method, p)
	if err != nil {
		return nil, nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(rctx, method, u.String(), body)
	if err != nil {
		cancel()
		return nil, nil, sdk.Permanent(err)
	}
	req.Header.Set("User-Agent", "cocon")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range p.Headers {
		s := values(v)
		if len(s) == 0 {
			continue
		}
		req.Header.Del(k)
		for _, x := range s {
			req.Header.Add(k, x)
		}
	}
	return req, cancel, nil
}

func encodeBody(method string, p params) (io.Reader, string, error) {
	bodyType := p.BodyType
	if bodyType == "" {
		bodyType = "none"
		if p.Body != nil && method != http.MethodGet && method != http.MethodHead {
			bodyType = "json"
		}
	}
	switch bodyType {
	case "none":
		return nil, "", nil
	case "json":
		b, err := json.Marshal(p.Body)
		if err != nil {
			return nil, "", sdk.Permanent(fmt.Errorf("body: %w", err))
		}
		return bytes.NewReader(b), "application/json", nil
	case "form":
		m, ok := p.Body.(map[string]any)
		if !ok {
			return nil, "", sdk.Permanent(errors.New("body must be an object for bodyType form"))
		}
		form := url.Values{}
		for k, v := range m {
			for _, s := range values(v) {
				form.Add(k, s)
			}
		}
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", nil
	case "text":
		s, ok := p.Body.(string)
		if !ok {
			return nil, "", sdk.Permanent(errors.New("body must be a string for bodyType text"))
		}
		return strings.NewReader(s), cmpOr(p.ContentType, "text/plain; charset=utf-8"), nil
	default:
		return nil, "", sdk.Permanent(fmt.Errorf("unknown bodyType %q", bodyType))
	}
}

// values renders a query/header/form value: scalars as text, arrays as
// repeated values; nil is skipped.
func values(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		var out []string
		for _, x := range t {
			out = append(out, values(x)...)
		}
		return out
	case string:
		return []string{t}
	case map[string]any:
		b, _ := json.Marshal(t)
		return []string{string(b)}
	default:
		return []string{fmt.Sprint(t)}
	}
}

func applyAuth(req *http.Request, c sdk.Credential) error {
	switch c.Type {
	case "httpBasic":
		req.SetBasicAuth(c.String("user"), c.String("password"))
	case "httpBearer":
		req.Header.Set("Authorization", "Bearer "+c.String("token"))
	case "httpHeader":
		req.Header.Set(c.String("name"), c.String("value"))
	case "httpQuery":
		q := req.URL.Query()
		q.Set(c.String("name"), c.String("value"))
		req.URL.RawQuery = q.Encode()
	default:
		return sdk.Permanent(fmt.Errorf("credential type %s is not supported by the HTTP node", c.Type))
	}
	return nil
}

func (r *Request) do(req *http.Request, p params) (map[string]any, error) {
	resp, err := r.client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, sdk.Permanent(err)
		}
		// Transport failures (refused, reset, DNS, timeouts) are usually transient;
		// retries only happen if the node has a retry policy.
		return nil, sdk.Retryable(errors.New(redactURL(err.Error(), req.URL)))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, sdk.Retryable(fmt.Errorf("read response: %w", err))
	}
	if len(raw) > MaxResponseBytes {
		return nil, sdk.Permanent(fmt.Errorf("response larger than %d MiB", MaxResponseBytes>>20))
	}
	if resp.StatusCode >= 400 && !p.NeverError {
		err := fmt.Errorf("HTTP %s: %s", resp.Status, snippet(raw))
		if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return nil, sdk.Retryable(err)
		}
		return nil, sdk.Permanent(err)
	}
	body, err := decodeBody(raw, resp.Header.Get("Content-Type"), cmpOr(p.ResponseFormat, "auto"))
	if err != nil {
		return nil, sdk.Permanent(err)
	}
	headers := make(map[string]any, len(resp.Header))
	for k, v := range resp.Header {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return map[string]any{"statusCode": resp.StatusCode, "headers": headers, "body": body}, nil
}

func decodeBody(raw []byte, contentType, format string) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	isJSON := mt == "application/json" || strings.HasSuffix(mt, "+json")
	switch {
	case format == "json" || (format == "auto" && isJSON):
		var v any
		if err := sdk.DecodeJSON(raw, &v); err != nil {
			return nil, fmt.Errorf("response is not valid JSON: %w", err)
		}
		return v, nil
	case format == "text" || format == "auto":
		if !utf8.Valid(raw) {
			return nil, errors.New("binary responses are not supported yet")
		}
		return string(raw), nil
	default:
		return nil, fmt.Errorf("unknown responseFormat %q", format)
	}
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > errorBodyLen {
		s = s[:errorBodyLen] + "…"
	}
	if !utf8.ValidString(s) {
		return "(binary body)"
	}
	return s
}

// redactURL removes the query string from URLs in transport errors: queries
// may carry credentials (httpQuery) or personal data.
func redactURL(msg string, u *url.URL) string {
	if u.RawQuery == "" {
		return msg
	}
	return strings.ReplaceAll(msg, u.String(), u.Scheme+"://"+u.Host+u.Path+"?…")
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
