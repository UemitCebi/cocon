package declarative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/internal/linkheader"
	"cocon.xebi.io/pkg/sdk"
)

const (
	maxResponseBytes = 16 << 20
	requestTimeout   = 30 * time.Second
	errorBodyLen     = 512
)

// Node runs a definition.
type Node struct {
	def     *Definition
	client  *http.Client
	baseURL string
}

// New returns the node for a loaded definition; the client should be the
// netguard client in production.
func New(def *Definition, client *http.Client) *Node {
	return &Node{def: def, client: client, baseURL: strings.TrimSuffix(def.BaseURL, "/")}
}

// WithBaseURL returns a copy that sends requests to base instead of the
// definition's base URL (tests).
func (n *Node) WithBaseURL(base string) *Node {
	c := *n
	c.baseURL = strings.TrimSuffix(base, "/")
	return &c
}

func (n *Node) Describe() sdk.Description {
	d := n.def
	idempotent := true
	for _, op := range d.Operations {
		idempotent = idempotent && op.Idempotent
	}
	desc := sdk.Description{Type: d.Type, Version: d.Version, DisplayName: d.DisplayName, Description: d.Description,
		Category: cmpOr(d.Category, "action"), Mode: sdk.ModePerItem, Idempotent: idempotent,
		Inputs: []sdk.Port{{Name: "main"}}, Outputs: []sdk.Port{{Name: "main"}}, Params: d.paramSchema()}
	if len(d.CredentialTypes) > 0 {
		types := make([]string, len(d.CredentialTypes))
		for i, ct := range d.CredentialTypes {
			types[i] = ct.Type
		}
		desc.Credentials = []sdk.CredentialSlot{{Name: "auth", Types: types, Required: d.CredentialRequired}}
	}
	return desc
}

// ValidateParams checks at save time that a literal operation exists and
// that its required parameters are set (the schema subset has no if/then).
func (n *Node) ValidateParams(params map[string]any) error {
	name, ok := params["operation"].(string)
	if !ok || expression.HasExpression(name) {
		return nil // checked at run time
	}
	op, ok := n.def.Operations[name]
	if !ok {
		return fmt.Errorf("unknown operation %q", name)
	}
	for _, r := range op.Required {
		if v, ok := params[r]; !ok || v == nil || v == "" {
			return fmt.Errorf("operation %s needs %s", name, r)
		}
	}
	for p := range params {
		if _, ok := op.Params[p]; !ok && p != "operation" {
			return fmt.Errorf("operation %s has no parameter %s", name, p)
		}
	}
	return nil
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	var auth requestAuth
	if len(n.def.CredentialTypes) > 0 {
		c, err := in.Credential("auth")
		switch {
		case errors.Is(err, sdk.ErrNoCredential) && !n.def.CredentialRequired:
		case err != nil:
			return sdk.Permanent(err)
		default:
			if auth, err = n.authFor(c); err != nil {
				return err
			}
		}
	}
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var name string
		if err := in.ParamInto("operation", i, &name); err != nil {
			return nil, sdk.Permanent(err)
		}
		op, ok := n.def.Operations[name]
		if !ok {
			return nil, sdk.Permanent(fmt.Errorf("unknown operation %q", name))
		}
		params := map[string]any{}
		for p := range op.Params {
			v, ok, err := in.Param(p, i)
			if err != nil {
				return nil, sdk.Permanent(err)
			}
			if ok && v != nil {
				params[p] = expression.Normalize(v)
			}
		}
		for _, r := range op.Required {
			if v, ok := params[r]; !ok || v == "" {
				return nil, sdk.Permanent(fmt.Errorf("operation %s needs %s", name, r))
			}
		}
		js, _ := expression.Normalize(it.JSON).(map[string]any)
		env := expression.Env{JSON: js, Index: i, Execution: map[string]any{"id": in.Execution().ExecutionID},
			Extra: map[string]any{"params": params, "response": map[string]any{}}}
		return n.run(ctx, op, env, auth)
	})
}

type requestAuth struct {
	apply func(*http.Request)
	grant *sdk.Credential
}

func (n *Node) authFor(c sdk.Credential) (requestAuth, error) {
	i := slices.IndexFunc(n.def.CredentialTypes, func(ct CredentialType) bool { return ct.Type == c.Type })
	if i < 0 {
		return requestAuth{}, sdk.Permanent(fmt.Errorf("credential type %s is not supported by %s", c.Type, n.def.DisplayName))
	}
	if c.Type == credential.OAuthCode {
		return requestAuth{grant: &c}, nil
	}
	a := n.def.CredentialTypes[i].Auth
	return requestAuth{apply: func(req *http.Request) {
		switch a.Scheme {
		case "bearer":
			req.Header.Set("Authorization", "Bearer "+c.String(a.Field))
		case "header":
			req.Header.Set(a.Name, c.String(a.Field))
		case "query":
			q := req.URL.Query()
			q.Set(a.Name, c.String(a.Field))
			req.URL.RawQuery = q.Encode()
		case "basic":
			req.SetBasicAuth(c.String(a.UserField), c.String(a.PasswordField))
		}
	}}, nil
}

// run sends the operation's request, following pagination.
func (n *Node) run(ctx context.Context, op *Operation, env expression.Env, auth requestAuth) ([]sdk.Item, error) {
	var items []sdk.Item
	maxPages := 1
	if op.Pagination != nil {
		maxPages = op.Pagination.MaxPages
		if maxPages == 0 {
			maxPages = defaultMaxPages
		}
	}
	urlPaging := op.Pagination != nil && (op.Pagination.LinkHeader || op.Pagination.NextURL != "")
	graphPaging := op.Pagination != nil && op.Pagination.GraphQLVariable != ""
	strictPaging := urlPaging || graphPaging || (op.Pagination != nil && op.Pagination.FailOnLimit)
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < maxPages; page++ {
		req, cancel, err := n.build(ctx, op, env, cursor)
		if err != nil {
			return nil, err
		}
		if strictPaging {
			key := req.URL.String()
			if graphPaging {
				key = cursor
			}
			if seen[key] {
				cancel()
				return nil, sdk.Permanent(errors.New("repeated pagination URL or cursor"))
			}
			seen[key] = true
		}
		resp, err := n.do(req, auth, urlPaging)
		cancel()
		if err != nil {
			return nil, err
		}
		env.Extra["response"] = resp.env
		if err := n.check(op, env); err != nil {
			return nil, err
		}
		got, err := mapItems(op, env, resp.body)
		if err != nil {
			return nil, err
		}
		items = append(items, got...)
		if len(items) > maxItems {
			return nil, sdk.Permanent(fmt.Errorf("more than %d items", maxItems))
		}
		if op.Pagination == nil {
			break
		}
		var next any
		if op.Pagination.LinkHeader {
			next = linkheader.Next(resp.link)
		} else {
			next, err = op.c.next.Eval(env)
		}
		if err != nil {
			return nil, sdk.Permanent(err)
		}
		if urlPaging && next != nil {
			if _, ok := next.(string); !ok {
				return nil, sdk.Permanent(errors.New("nextUrl must be a string"))
			}
		}
		if cursor = expression.Stringify(next); cursor == "" {
			break
		}
		if strictPaging && page+1 == maxPages {
			return nil, sdk.Permanent(errors.New("pagination exceeded maxPages"))
		}
	}
	return items, nil
}

func (n *Node) build(ctx context.Context, op *Operation, env expression.Env, cursor string) (*http.Request, context.CancelFunc, error) {
	var path strings.Builder
	for i, seg := range op.c.path {
		v, err := seg.Eval(env)
		if err != nil {
			return nil, nil, sdk.Permanent(err)
		}
		s := expression.Stringify(v)
		if seg.Dynamic() {
			if s == "" {
				return nil, nil, sdk.Permanent(fmt.Errorf("path segment %d is empty", i+1))
			}
			s = url.PathEscape(s)
		}
		path.WriteString("/" + s)
	}
	u, err := url.Parse(n.baseURL + path.String())
	if err != nil {
		return nil, nil, sdk.Permanent(err)
	}
	q, err := evalValues(op.c.query, env)
	if err != nil {
		return nil, nil, err
	}
	if cursor != "" && (op.Pagination.LinkHeader || op.Pagination.NextURL != "") {
		next, err := url.Parse(cursor)
		if err != nil || next.User != nil || next.Opaque != "" || strings.Contains(cursor, "#") || next.Scheme != u.Scheme || !strings.EqualFold(next.Host, u.Host) {
			return nil, nil, sdk.Permanent(errors.New("invalid or cross-origin pagination URL"))
		}
		u = next
	} else {
		if cursor != "" && op.Pagination.Param != "" {
			q.Set(op.Pagination.Param, cursor)
		}
		u.RawQuery = q.Encode()
	}
	var body io.Reader
	contentType := ""
	if op.c.body != nil {
		v, err := op.c.body.Eval(env)
		if err != nil {
			return nil, nil, sdk.Permanent(err)
		}
		v = prune(v)
		if cursor != "" && op.Pagination.GraphQLVariable != "" {
			// prune made a fresh object. Keep the query and all other variables intact.
			obj, _ := v.(map[string]any)
			vars, ok := obj["variables"].(map[string]any)
			if !ok {
				return nil, nil, sdk.Permanent(errors.New("missing GraphQL variables"))
			}
			vars[op.Pagination.GraphQLVariable] = cursor
		}
		if op.Request.BodyType == "form" {
			form, err := values(v)
			if err != nil {
				return nil, nil, err
			}
			body, contentType = strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
		} else {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, nil, sdk.Permanent(err)
			}
			body, contentType = bytes.NewReader(b), "application/json; charset=utf-8"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	req, err := http.NewRequestWithContext(ctx, op.Request.Method, u.String(), body)
	if err != nil {
		cancel()
		return nil, nil, sdk.Permanent(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if op.c.headers != nil {
		h, err := op.c.headers.Eval(env)
		if err != nil {
			cancel()
			return nil, nil, sdk.Permanent(err)
		}
		hm, _ := h.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(hm)) {
			if hm[k] != nil {
				req.Header.Set(k, expression.Stringify(hm[k]))
			}
		}
	}
	return req, cancel, nil
}

func evalValues(v expression.Value, env expression.Env) (url.Values, error) {
	if v == nil {
		return url.Values{}, nil
	}
	r, err := v.Eval(env)
	if err != nil {
		return nil, sdk.Permanent(err)
	}
	return values(prune(r))
}

// values encodes a flat object as query or form values; arrays repeat.
func values(v any) (url.Values, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, sdk.Permanent(errors.New("query and form bodies must be objects"))
	}
	out := url.Values{}
	for k, x := range m {
		if arr, ok := x.([]any); ok {
			for _, e := range arr {
				out.Add(k, expression.Stringify(e))
			}
			continue
		}
		out.Set(k, expression.Stringify(x))
	}
	return out, nil
}

// prune drops object keys whose value is null, recursively, so optional
// parameters disappear from requests.
func prune(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if x != nil {
				out[k] = prune(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = prune(x)
		}
		return out
	}
	return v
}

type response struct {
	link string
	env  map[string]any // {statusCode, headers, body} normalized
	body any            // exact numbers
}

func (n *Node) do(req *http.Request, auth requestAuth, urlPaging bool) (response, error) {
	if auth.grant != nil {
		if err := credential.ApplyGrant(req, *auth.grant); err != nil {
			return response{}, err
		}
	} else if auth.apply != nil {
		auth.apply(req)
	}
	client := n.client
	if auth.grant != nil || urlPaging {
		client = credential.WithoutRedirects(client)
	}
	resp, err := client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return response{}, sdk.Permanent(err)
		}
		return response{}, sdk.Retryable(errors.New(redactURL(err.Error(), req.URL)))
	}
	defer func() { _ = resp.Body.Close() }()
	if (auth.grant != nil || urlPaging) && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return response{}, sdk.Permanent(errors.New("resource redirect blocked"))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return response{}, sdk.Retryable(fmt.Errorf("read response: %w", err))
	}
	if len(raw) > maxResponseBytes {
		return response{}, sdk.Permanent(fmt.Errorf("response larger than %d MiB", maxResponseBytes>>20))
	}
	if auth.grant != nil {
		if err := credential.CheckGrantResponse(resp, raw, auth.grant.String("accessToken")); err != nil {
			return response{}, err
		}
	}
	if resp.StatusCode >= 400 {
		err := fmt.Errorf("%s: HTTP %d", n.def.DisplayName, resp.StatusCode)
		if !n.def.OmitErrorBody {
			err = fmt.Errorf("%s: HTTP %s: %s", n.def.DisplayName, resp.Status, snippet(raw))
		}
		if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return response{}, sdk.Retryable(err)
		}
		return response{}, sdk.Permanent(err)
	}
	var body any
	if len(raw) > 0 {
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		switch {
		case mt == "application/json" || strings.HasSuffix(mt, "+json"):
			if err := sdk.DecodeJSON(raw, &body); err != nil {
				return response{}, sdk.Permanent(fmt.Errorf("%s: response is not valid JSON: %w", n.def.DisplayName, err))
			}
		case utf8.Valid(raw):
			body = string(raw)
		default:
			return response{}, sdk.Permanent(fmt.Errorf("%s: binary responses are not supported", n.def.DisplayName))
		}
	}
	headers := make(map[string]any, len(resp.Header))
	for k, v := range resp.Header {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return response{body: body, link: strings.Join(resp.Header.Values("Link"), ", "), env: map[string]any{"statusCode": resp.StatusCode, "headers": headers, "body": expression.Normalize(body)}}, nil
}

// check applies errorIf, errorMessage and retryIf.
func (n *Node) check(op *Operation, env expression.Env) error {
	if op.c.errorIf == nil {
		return nil
	}
	failed, err := op.c.errorIf.Eval(env)
	if err != nil {
		return sdk.Permanent(err)
	}
	if failed != true {
		return nil
	}
	msg := "the API reported an error"
	if op.c.errorMessage != nil {
		if v, err := op.c.errorMessage.Eval(env); err == nil && expression.Stringify(v) != "" {
			msg = expression.Stringify(v)
		}
	}
	e := fmt.Errorf("%s: %s", n.def.DisplayName, msg)
	if op.c.retryIf != nil {
		if retry, err := op.c.retryIf.Eval(env); err == nil && retry == true {
			return sdk.Retryable(e)
		}
	}
	return sdk.Permanent(e)
}

// mapItems turns the response into items: the items expression (or the
// body) as an array becomes one item per element, an object one item,
// null none; other values become {value}.
func mapItems(op *Operation, env expression.Env, body any) ([]sdk.Item, error) {
	v := body
	if op.c.items != nil {
		var err error
		if v, err = op.c.items.Eval(env); err != nil {
			return nil, sdk.Permanent(err)
		}
	}
	toItem := func(x any) sdk.Item {
		if m, ok := x.(map[string]any); ok {
			return sdk.Item{JSON: m}
		}
		return sdk.Item{JSON: map[string]any{"value": x}}
	}
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]sdk.Item, len(t))
		for i, x := range t {
			out[i] = toItem(x)
		}
		return out, nil
	}
	return []sdk.Item{toItem(v)}, nil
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

// redactURL removes the query string from URLs in transport errors (query
// auth, personal data).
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
