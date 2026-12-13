// Package webhook implements the webhook trigger and Respond to Webhook node
// types, the webhookHmac credential type, and the request side of webhooks:
// authentication and turning a request into the trigger item (ADR 0023).
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is still used by webhook senders; HMAC does not rely on collision resistance
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"cocon.xebi.io/pkg/sdk"
)

// CredentialTypes are the credential types only webhooks use. Header and
// basic authentication reuse httpHeader and httpBasic.
func CredentialTypes() []sdk.CredentialType {
	return []sdk.CredentialType{
		{Type: "webhookHmac", DisplayName: "Webhook Signature (HMAC)", Fields: []sdk.CredentialField{
			{Name: "secret", DisplayName: "Signing secret", Secret: true, Required: true},
			{Name: "format", DisplayName: "Format: plain (default) or stripe"},
			{Name: "header", DisplayName: "Signature header (plain; default X-Hub-Signature-256)"},
			{Name: "algorithm", DisplayName: "Algorithm: sha256 (default) or sha1 (plain)"},
			{Name: "encoding", DisplayName: "Encoding: hex (default) or base64 (plain)"},
			{Name: "prefix", DisplayName: "Signature prefix, e.g. sha256= (plain)"},
			{Name: "tolerance", DisplayName: "Timestamp tolerance in seconds (stripe; default 300)"},
		}},
	}
}

// AuthTypes are the credential types the trigger's auth slot accepts.
var AuthTypes = []string{"httpHeader", "httpBasic", "webhookHmac"}

var mainPort = []sdk.Port{{Name: "main"}}

// Trigger is core.webhookTrigger@1. The API starts its executions; it never
// runs on a worker.
type Trigger struct{}

func (Trigger) Describe() sdk.Description {
	return sdk.Description{Type: "core.webhookTrigger", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Webhook", Category: "trigger",
		Description: "Starts the workflow when an HTTP request arrives at /v1/hooks/{tenant}/{path}. The item has method, path, headers, query and body.",
		Kind:        sdk.KindTrigger, Inputs: []sdk.Port{}, Outputs: mainPort, Idempotent: true,
		Credentials: []sdk.CredentialSlot{{Name: "auth", Types: AuthTypes}},
		Params: json.RawMessage(`{"type":"object","properties":{
			"method":{"type":"string","enum":["GET","POST","PUT","PATCH","DELETE"],"default":"POST"},
			"path":{"type":"string","maxLength":200,"description":"Below /v1/hooks/{tenant}/; empty: generated"},
			"responseMode":{"type":"string","enum":["immediately","lastNode","responseNode"],"default":"immediately"},
			"responseData":{"type":"string","enum":["firstItem","allItems"],"default":"firstItem"},
			"dedupHeader":{"type":"string","description":"Request header whose value deduplicates deliveries for 24 h"},
			"rateLimitPerMinute":{"type":"integer","minimum":1,"maximum":1000000}},
			"additionalProperties":false}`)}
}

func (Trigger) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("the webhook trigger is started by the API, not executed"))
}

// Respond is core.respondToWebhook@1: it answers the request that started
// the execution and passes its items through.
type Respond struct{}

func (Respond) Describe() sdk.Description {
	return sdk.Description{Type: "core.respondToWebhook", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Respond to Webhook", Category: "flow",
		Description: "Answers the webhook request that started the execution (once) and passes the items on.",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Params: json.RawMessage(`{"type":"object","properties":{
			"respondWith":{"type":"string","enum":["firstItem","allItems","json","text","noData"],"default":"firstItem"},
			"body":{"description":"Body for respondWith json (any value) or text (string)"},
			"statusCode":{"type":"integer","minimum":100,"maximum":599,"default":200},
			"headers":{"type":"object","additionalProperties":{"type":"string"}}},
			"additionalProperties":false}`)}
}

func (Respond) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	var p struct {
		RespondWith string            `json:"respondWith"`
		StatusCode  int               `json:"statusCode"`
		Headers     map[string]string `json:"headers"`
	}
	p.RespondWith, p.StatusCode = "firstItem", http.StatusOK
	for name, dst := range map[string]any{"respondWith": &p.RespondWith, "statusCode": &p.StatusCode, "headers": &p.Headers} {
		if err := in.NodeParamInto(name, dst); err != nil {
			return sdk.Permanent(err)
		}
	}
	if p.StatusCode < 100 || p.StatusCode > 599 {
		return sdk.Permanent(fmt.Errorf("statusCode must be between 100 and 599, got %d", p.StatusCode))
	}
	headers := maps.Clone(p.Headers)
	if headers == nil {
		headers = map[string]string{}
	}
	var body []byte
	var err error
	contentType := "application/json"
	switch p.RespondWith {
	case "firstItem":
		first := map[string]any{}
		if in.Count("main") > 0 {
			first = firstItem(in)
		}
		body, err = json.Marshal(first)
	case "allItems":
		all := []map[string]any{}
		for _, it := range in.Items("main") {
			all = append(all, it.JSON)
		}
		body, err = json.Marshal(all)
	case "json":
		v, _, perr := in.NodeParam("body")
		if perr != nil {
			return sdk.Permanent(perr)
		}
		body, err = json.Marshal(v)
	case "text":
		var s string
		if err := in.NodeParamInto("body", &s); err != nil {
			return sdk.Permanent(err)
		}
		body, contentType = []byte(s), "text/plain; charset=utf-8"
	case "noData":
		contentType = ""
	default:
		return sdk.Permanent(fmt.Errorf("unknown respondWith %q", p.RespondWith))
	}
	if err != nil {
		return sdk.Permanent(fmt.Errorf("encode response: %w", err))
	}
	if contentType != "" && !hasHeader(headers, "Content-Type") {
		headers["Content-Type"] = contentType
	}
	if err := sdk.Respond(out, sdk.Response{Status: p.StatusCode, Headers: headers, Body: body}); err != nil {
		in.Logger().Warn("respond to webhook: the engine cannot answer requests", "err", err)
	}
	for i, it := range in.Items("main") {
		out.Emit("main", sdk.Item{JSON: it.JSON, Binary: it.Binary, Lineage: []sdk.ItemRef{{Port: "main", Index: i}}})
	}
	return nil
}

func firstItem(in sdk.Input) map[string]any {
	var first map[string]any
	for i, it := range in.Items("main") {
		if i == 0 {
			first = it.JSON
		}
	}
	return first
}

func hasHeader(h map[string]string, name string) bool {
	for k := range h {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// ErrUnauthorized reports a request that failed webhook authentication.
var ErrUnauthorized = errors.New("webhook: unauthorized")

// Authenticate checks a request against the trigger's credential. It returns
// the header that carried the secret or signature, which must not be stored
// with the item. now is used for timestamp tolerance (stripe format).
func Authenticate(c sdk.Credential, h http.Header, body []byte, now time.Time) (string, error) {
	switch c.Type {
	case "httpHeader":
		name := c.String("name")
		if name == "" || !equal(h.Get(name), c.String("value")) {
			return name, ErrUnauthorized
		}
		return name, nil
	case "httpBasic":
		r := http.Request{Header: h}
		user, pass, ok := r.BasicAuth()
		if !ok || !equal(user, c.String("user")) || !equal(pass, c.String("password")) {
			return "Authorization", ErrUnauthorized
		}
		return "Authorization", nil
	case "webhookHmac":
		if c.String("format") == "stripe" {
			return "Stripe-Signature", verifyStripe(c, h.Get("Stripe-Signature"), body, now)
		}
		return verifyPlain(c, h, body)
	default:
		return "", fmt.Errorf("webhook: credential type %s cannot authenticate webhooks", c.Type)
	}
}

func equal(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func verifyPlain(c sdk.Credential, h http.Header, body []byte) (string, error) {
	header := c.String("header")
	if header == "" {
		header = "X-Hub-Signature-256"
	}
	var newHash func() hash.Hash
	switch c.String("algorithm") {
	case "", "sha256":
		newHash = sha256.New
	case "sha1":
		newHash = sha1.New
	default:
		return header, fmt.Errorf("webhook: unknown algorithm %q", c.String("algorithm"))
	}
	mac := hmac.New(newHash, []byte(c.String("secret")))
	mac.Write(body)
	sum := mac.Sum(nil)
	got, ok := strings.CutPrefix(h.Get(header), c.String("prefix"))
	if !ok || got == "" {
		return header, ErrUnauthorized
	}
	var sig []byte
	var err error
	switch c.String("encoding") {
	case "", "hex":
		sig, err = hex.DecodeString(strings.ToLower(got))
	case "base64":
		sig, err = base64.StdEncoding.DecodeString(got)
	default:
		return header, fmt.Errorf("webhook: unknown encoding %q", c.String("encoding"))
	}
	if err != nil || !hmac.Equal(sig, sum) {
		return header, ErrUnauthorized
	}
	return header, nil
}

// verifyStripe checks "t=<unix>,v1=<hex>[,v1=…]": HMAC-SHA256 of "<t>.<body>".
func verifyStripe(c sdk.Credential, header string, body []byte, now time.Time) error {
	tolerance := 300 * time.Second
	if s := c.String("tolerance"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return fmt.Errorf("webhook: invalid tolerance %q", s)
		}
		tolerance = time.Duration(n) * time.Second
	}
	var ts string
	var sigs [][]byte
	for part := range strings.SplitSeq(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			if b, err := hex.DecodeString(v); err == nil {
				sigs = append(sigs, b)
			}
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrUnauthorized
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return ErrUnauthorized
	}
	mac := hmac.New(sha256.New, []byte(c.String("secret")))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	sum := mac.Sum(nil)
	for _, s := range sigs {
		if hmac.Equal(s, sum) {
			return nil
		}
	}
	return ErrUnauthorized
}

// IsBinary reports whether a request body is stored as binary data
// (binary.data) instead of body: not JSON, form or text, and either a
// clearly binary media type or not valid UTF-8 (ADR 0024).
func IsBinary(contentType string, body []byte) bool {
	if len(body) == 0 {
		return false
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"), mt == "application/x-www-form-urlencoded",
		strings.HasPrefix(mt, "text/"), mt == "application/xml" || strings.HasSuffix(mt, "+xml"):
		return !utf8.Valid(body)
	case strings.HasPrefix(mt, "image/"), strings.HasPrefix(mt, "audio/"), strings.HasPrefix(mt, "video/"),
		mt == "application/octet-stream", mt == "application/pdf", mt == "application/zip", mt == "application/gzip":
		return true
	}
	return !utf8.Valid(body)
}

// Item turns a request into the trigger item. dropHeader (the header used
// for authentication) is left out; so are Cookie headers.
func Item(r *http.Request, path string, body []byte, dropHeader string) map[string]any {
	headers := map[string]any{}
	for k, v := range r.Header {
		if strings.EqualFold(k, dropHeader) || strings.EqualFold(k, "Cookie") {
			continue
		}
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	query := map[string]any{}
	for k, v := range r.URL.Query() {
		query[k] = v[len(v)-1]
	}
	item := map[string]any{"method": r.Method, "path": path, "headers": headers, "query": query}
	if len(body) == 0 {
		return item
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		var v any
		if err := sdk.DecodeJSON(body, &v); err == nil {
			item["body"] = v
			return item
		}
	case mediaType == "application/x-www-form-urlencoded":
		if vals, err := url.ParseQuery(string(body)); err == nil {
			form := map[string]any{}
			for k, v := range vals {
				form[k] = v[len(v)-1]
			}
			item["body"] = form
			return item
		}
	}
	if utf8.Valid(body) {
		item["body"] = string(body)
	} else {
		item["bodyBase64"] = base64.StdEncoding.EncodeToString(body)
	}
	return item
}
