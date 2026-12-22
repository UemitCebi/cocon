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
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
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
		oauth2CredentialType(), credential.OAuthType(),
	}
}

var authTypes = []string{"httpBasic", "httpBearer", "httpHeader", "httpQuery", oauth2Type, credential.OAuthCode}

// Request is the http.request@1 node.
type Request struct {
	client *http.Client
	tokens *tokens
}

// New returns the node using client (a netguard client in production); OAuth2
// tokens are fetched through the same client.
func New(client *http.Client) *Request { return &Request{client: client, tokens: newTokens()} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Request) Describe() sdk.Description {
	return sdk.Description{Type: "http.request", Version: 1, Mode: sdk.ModePerItem, DisplayName: "HTTP Request", Category: "action",
		Description: "Sends an HTTP request per item and returns status, headers and body. With pagination it follows the pages and returns one item per record.",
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
			"bodyType":{"enum":["none","json","form","text","binary"],"description":"binary: send the item's binary data named by binaryField"},
			"body":{},
			"contentType":{"type":"string"},
			"responseFormat":{"enum":["auto","json","text","file"],"default":"auto","description":"file: store the body as binary data named by binaryField; auto does so for non-text bodies"},
			"binaryField":{"type":"string","default":"data","description":"name of the binary data to send or to store the response in"},
			"timeout":{"type":"string","default":"30s"},
			"neverError":{"type":"boolean","default":false},
			"idempotencyKey":{"type":"boolean","default":false},
			"pagination":` + paginationSchema + `}}`),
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
	BinaryField    string         `json:"binaryField"`
	Pagination     *pagination    `json:"pagination"`
}

// paramNames are read per item (all may contain expressions).
var paramNames = []string{"method", "url", "query", "headers", "bodyType", "body", "contentType", "responseFormat", "timeout", "neverError", "idempotencyKey", "binaryField", "pagination"}

func (r *Request) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	cred, err := in.Credential("auth")
	if err != nil && !errors.Is(err, sdk.ErrNoCredential) {
		return err
	}
	var a *authorizer
	if err == nil {
		a = r.authorizer(cred)
	}
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, item sdk.Item) ([]sdk.Item, error) {
		var p params
		for _, name := range paramNames {
			if err := in.ParamInto(name, i, fieldPtr(&p, name)); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		p.BinaryField = cmpOr(p.BinaryField, "data")
		if p.Pagination != nil {
			if p.IdempotencyKey {
				return nil, sdk.Permanent(errors.New("idempotencyKey cannot be used with pagination"))
			}
			return r.paginate(ctx, p, a)
		}
		var bin *binaryBody
		if p.BodyType == "binary" {
			ref, ok := item.Binary[p.BinaryField]
			if !ok {
				return nil, sdk.Permanent(fmt.Errorf("the item has no binary data %q to send", p.BinaryField))
			}
			rc, err := sdk.OpenBlob(ctx, in, ref)
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			bin = &binaryBody{r: rc, mimeType: ref.MimeType, size: ref.Size}
		}
		req, cancel, err := build(ctx, p, bin)
		if err != nil {
			return nil, err
		}
		defer cancel()
		if err := a.apply(req); err != nil {
			return nil, err
		}
		if p.IdempotencyKey {
			req.Header.Set("Idempotency-Key", in.Execution().IdempotencyKey()+"/"+strconv.Itoa(i))
		}
		res, err := r.do(req, p, a)
		if err != nil {
			return nil, err
		}
		if res.raw == nil {
			return []sdk.Item{{JSON: res.json}}, nil
		}
		ref, err := sdk.PutBlob(ctx, in, bytes.NewReader(res.raw), sdk.BlobMeta{MimeType: res.mimeType, FileName: fileName(res.disposition, req.URL)})
		if err != nil {
			return nil, err
		}
		return []sdk.Item{{JSON: res.json, Binary: map[string]sdk.BlobRef{p.BinaryField: ref}}}, nil
	})
}

// binaryBody is binary data sent as request body.
type binaryBody struct {
	r        io.Reader
	mimeType string
	size     int64
}

// result is a response: JSON for the item and, for binary bodies, the raw
// bytes to store.
type result struct {
	json        map[string]any
	raw         []byte
	mimeType    string
	disposition string
}

// fileName takes the file name from Content-Disposition, else from the
// URL's last path segment.
func fileName(disposition string, u *url.URL) string {
	if _, ps, err := mime.ParseMediaType(disposition); err == nil && ps["filename"] != "" {
		return path.Base(ps["filename"])
	}
	if b := path.Base(u.Path); b != "/" && b != "." {
		return b
	}
	return ""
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
	case "binaryField":
		return &p.BinaryField
	case "timeout":
		return &p.Timeout
	case "neverError":
		return &p.NeverError
	case "pagination":
		return &p.Pagination
	default:
		return &p.IdempotencyKey
	}
}

func build(ctx context.Context, p params, bin *binaryBody) (*http.Request, context.CancelFunc, error) {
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
	body, contentType, err := encodeBody(method, p, bin)
	if err != nil {
		return nil, nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(rctx, method, u.String(), body)
	if err != nil {
		cancel()
		return nil, nil, sdk.Permanent(err)
	}
	if bin != nil {
		req.ContentLength = bin.size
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

func encodeBody(method string, p params, bin *binaryBody) (io.Reader, string, error) {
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
	case "binary":
		if bin == nil {
			return nil, "", sdk.Permanent(errors.New("bodyType binary needs binary data"))
		}
		return bin.r, cmpOr(p.ContentType, cmpOr(bin.mimeType, "application/octet-stream")), nil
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

// authorizer adds a credential to requests; for OAuth2 it also forgets a
// token the API rejected.
type authorizer struct {
	r    *Request
	cred sdk.Credential
}

func (r *Request) authorizer(c sdk.Credential) *authorizer { return &authorizer{r: r, cred: c} }

// apply authorizes req; a nil authorizer does nothing.
func (a *authorizer) apply(req *http.Request) error {
	if a == nil {
		return nil
	}
	if a.cred.Type == oauth2Type {
		tok, err := a.r.tokens.get(req.Context(), a.r.client, a.cred)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return nil
	}
	return applyAuth(req, a.cred)
}

// rejected reports a 401: an OAuth2 token is dropped, and the error becomes
// retryable, since a retry fetches a new token.
func (a *authorizer) rejected() bool {
	if a == nil || a.cred.Type != oauth2Type {
		return false
	}
	a.r.tokens.drop(a.cred)
	return true
}

func applyAuth(req *http.Request, c sdk.Credential) error {
	switch c.Type {
	case credential.OAuthCode:
		origin := req.URL.Scheme + "://" + req.URL.Host
		if req.URL.User != nil || !strings.EqualFold(origin, strings.TrimSuffix(c.String("resourceOrigin"), "/")) || req.Host != req.URL.Host {
			return sdk.Permanent(errors.New("OAuth2 resource origin mismatch"))
		}
		req.Header.Set("Authorization", "Bearer "+c.String("accessToken"))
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

func (r *Request) do(req *http.Request, p params, a *authorizer) (result, error) {
	client := r.client
	delegated := a != nil && a.cred.Type == credential.OAuthCode
	if delegated {
		guarded := *client
		guarded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &guarded
	}
	resp, err := client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return result{}, sdk.Permanent(err)
		}
		// Transport failures (refused, reset, DNS, timeouts) are usually transient;
		// retries only happen if the node has a retry policy.
		return result{}, sdk.Retryable(errors.New(redactURL(err.Error(), req.URL)))
	}
	defer func() { _ = resp.Body.Close() }()
	if delegated && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return result{}, sdk.Permanent(errors.New("OAuth2 resource redirect blocked"))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return result{}, sdk.Retryable(fmt.Errorf("read response: %w", err))
	}
	if len(raw) > MaxResponseBytes {
		return result{}, sdk.Permanent(fmt.Errorf("response larger than %d MiB", MaxResponseBytes>>20))
	}
	if delegated {
		token := a.cred.String("accessToken")
		if bytes.Contains(raw, []byte(token)) || strings.Contains(fmt.Sprint(resp.Header), token) || strings.Contains(resp.Status, token) {
			return result{}, sdk.Permanent(errors.New("OAuth2 resource returned a protected token"))
		}
	}
	renewed := resp.StatusCode == http.StatusUnauthorized && a.rejected()
	if resp.StatusCode >= 400 && !p.NeverError {
		err := fmt.Errorf("HTTP %s: %s", resp.Status, snippet(raw))
		if renewed || resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return result{}, sdk.Retryable(err)
		}
		return result{}, sdk.Permanent(err)
	}
	headers := make(map[string]any, len(resp.Header))
	for k, v := range resp.Header {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	format := cmpOr(p.ResponseFormat, "auto")
	contentType := resp.Header.Get("Content-Type")
	if format == "file" || (format == "auto" && isBinary(raw, contentType)) {
		mt, _, _ := mime.ParseMediaType(contentType)
		return result{json: map[string]any{"statusCode": resp.StatusCode, "headers": headers}, raw: raw,
			mimeType: mt, disposition: resp.Header.Get("Content-Disposition")}, nil
	}
	body, err := decodeBody(raw, contentType, format)
	if err != nil {
		return result{}, sdk.Permanent(err)
	}
	return result{json: map[string]any{"statusCode": resp.StatusCode, "headers": headers, "body": body}}, nil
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
			return nil, errors.New("the response is not text; use responseFormat file")
		}
		return string(raw), nil
	default:
		return nil, fmt.Errorf("unknown responseFormat %q", format)
	}
}

// isBinary reports whether mode auto stores a body as a file: clearly
// binary media types, and bodies of other non-text types that are not
// valid UTF-8.
func isBinary(raw []byte, contentType string) bool {
	if len(raw) == 0 {
		return false
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"), strings.HasPrefix(mt, "text/"),
		mt == "application/xml" || strings.HasSuffix(mt, "+xml"), mt == "application/x-www-form-urlencoded":
		return false
	case strings.HasPrefix(mt, "image/"), strings.HasPrefix(mt, "audio/"), strings.HasPrefix(mt, "video/"),
		mt == "application/octet-stream", mt == "application/pdf", mt == "application/zip", mt == "application/gzip":
		return true
	}
	return !utf8.Valid(raw)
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
