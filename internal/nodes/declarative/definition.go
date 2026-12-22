// Package declarative runs nodes defined as data: a JSON definition names an
// HTTP API's base URL, credential types with a fixed auth scheme and
// operations with request templates and response mappings (ADR 0025).
package declarative

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/pkg/sdk"
)

// FormatVersion is the definition format this package reads.
const FormatVersion = 1

// Limits.
const (
	defaultMaxPages = 10
	maxPagesLimit   = 100
	maxItems        = 50_000
)

// Definition is a declarative node definition.
type Definition struct {
	Format      int    `json:"format"`
	Type        string `json:"type"`
	Version     int    `json:"version"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Category    string `json:"category"`
	BaseURL     string `json:"baseUrl"`
	// CredentialTypes are the credential types the node accepts in its
	// "auth" slot; CredentialRequired makes the slot required.
	CredentialTypes    []CredentialType      `json:"credentialTypes"`
	CredentialRequired bool                  `json:"credentialRequired"`
	OmitErrorBody      bool                  `json:"omitErrorBody,omitempty"`
	Operations         map[string]*Operation `json:"operations"`
}

// CredentialType is a credential type with the scheme that applies it.
type CredentialType struct {
	Type        string                `json:"type"`
	DisplayName string                `json:"displayName"`
	Fields      []sdk.CredentialField `json:"fields"`
	Auth        Auth                  `json:"auth"`
}

// Auth applies a credential to a request; templates never see credentials.
type Auth struct {
	// Scheme: bearer (field), header (name, field), query (name, field),
	// basic (userField, passwordField).
	Scheme        string `json:"scheme"`
	Field         string `json:"field,omitempty"`
	Name          string `json:"name,omitempty"`
	UserField     string `json:"userField,omitempty"`
	PasswordField string `json:"passwordField,omitempty"`
}

// Operation is one choice of the node's operation parameter.
type Operation struct {
	DisplayName string `json:"displayName"`
	Description string `json:"description,omitempty"`
	Idempotent  bool   `json:"idempotent"`
	// Params are JSON Schemas of the operation's parameters by name.
	Params     map[string]json.RawMessage `json:"params"`
	Required   []string                   `json:"required,omitempty"`
	Request    Request                    `json:"request"`
	Response   Response                   `json:"response"`
	Pagination *Pagination                `json:"pagination,omitempty"`

	c compiled
}

// Request is the request template. Expressions see params, json and item.
type Request struct {
	Method   string         `json:"method"`
	Path     string         `json:"path"`
	Query    map[string]any `json:"query,omitempty"`
	Headers  map[string]any `json:"headers,omitempty"`
	Body     any            `json:"body,omitempty"`
	BodyType string         `json:"bodyType,omitempty"` // json (default) | form
}

// Response maps a response to items. Expressions also see response
// ({statusCode, headers, body}).
type Response struct {
	Items        string `json:"items,omitempty"`
	ErrorIf      string `json:"errorIf,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	RetryIf      string `json:"retryIf,omitempty"`
}

// Pagination follows a query cursor or a complete same-origin GET URL.
type Pagination struct {
	LinkHeader      bool   `json:"linkHeader,omitempty"`
	GraphQLVariable string `json:"graphqlVariable,omitempty"`
	FailOnLimit     bool   `json:"failOnLimit,omitempty"`
	NextURL         string `json:"nextUrl,omitempty"`
	Next            string `json:"next"`
	Param           string `json:"param"`
	MaxPages        int    `json:"maxPages,omitempty"`
}

type compiled struct {
	path                                  []expression.Value // one per segment after the leading "/"
	query, headers, body                  expression.Value
	items, errorIf, errorMessage, retryIf expression.Value
	next                                  expression.Value
}

var (
	identRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	opts    = expression.Options{Extra: []string{"params", "response"}}
)

// Load parses, checks and compiles a definition.
func Load(data []byte) (*Definition, error) {
	var d Definition
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("declarative: %w", err)
	}
	if err := d.check(); err != nil {
		return nil, fmt.Errorf("declarative %s: %w", d.Type, err)
	}
	return &d, nil
}

func (d *Definition) check() error {
	if d.Format != FormatVersion {
		return fmt.Errorf("format %d, want %d", d.Format, FormatVersion)
	}
	if d.Type == "" || d.Version < 1 || d.DisplayName == "" {
		return errors.New("type, version and displayName are required")
	}
	u, err := url.Parse(d.BaseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("baseUrl %q must be an https URL without query or user", d.BaseURL)
	}
	for _, ct := range d.CredentialTypes {
		if err := ct.check(); err != nil {
			return fmt.Errorf("credential type %s: %w", ct.Type, err)
		}
	}
	if d.CredentialRequired && len(d.CredentialTypes) == 0 {
		return errors.New("credentialRequired without credential types")
	}
	if len(d.Operations) == 0 {
		return errors.New("no operations")
	}
	union := map[string]json.RawMessage{}
	for _, name := range slices.Sorted(maps.Keys(d.Operations)) {
		op := d.Operations[name]
		if !identRe.MatchString(name) {
			return fmt.Errorf("operation name %q", name)
		}
		if err := op.compile(); err != nil {
			return fmt.Errorf("operation %s: %w", name, err)
		}
		for p, s := range op.Params {
			var c bytes.Buffer
			if err := json.Compact(&c, s); err != nil {
				return fmt.Errorf("operation %s: param %s: %w", name, p, err)
			}
			if prev, ok := union[p]; ok && !bytes.Equal(prev, c.Bytes()) {
				return fmt.Errorf("param %s has different schemas in different operations", p)
			}
			union[p] = c.Bytes()
		}
	}
	return nil
}

func (ct CredentialType) check() error {
	if ct.Type == credential.OAuthCode {
		if ct.DisplayName != "" || ct.Fields != nil || ct.Auth != (Auth{}) {
			return errors.New("delegated OAuth2 must reference the built-in type only")
		}
		return nil
	}
	if ct.Type == "" || len(ct.Fields) == 0 {
		return errors.New("type and fields are required")
	}
	has := func(f string) bool {
		return f != "" && slices.ContainsFunc(ct.Fields, func(cf sdk.CredentialField) bool { return cf.Name == f })
	}
	a := ct.Auth
	switch a.Scheme {
	case "bearer":
		if has(a.Field) {
			return nil
		}
	case "header", "query":
		if has(a.Field) && a.Name != "" {
			return nil
		}
	case "basic":
		if has(a.UserField) && has(a.PasswordField) {
			return nil
		}
	default:
		return fmt.Errorf("unknown auth scheme %q", a.Scheme)
	}
	return fmt.Errorf("auth scheme %s names missing fields", a.Scheme)
}

func (op *Operation) compile() error {
	if op.DisplayName == "" {
		return errors.New("displayName is required")
	}
	for p := range op.Params {
		if !identRe.MatchString(p) || p == "operation" {
			return fmt.Errorf("param name %q", p)
		}
	}
	for _, r := range op.Required {
		if _, ok := op.Params[r]; !ok {
			return fmt.Errorf("required param %s is not declared", r)
		}
	}
	rq := op.Request
	if !slices.Contains(methods, rq.Method) {
		return fmt.Errorf("method %q", rq.Method)
	}
	if !strings.HasPrefix(rq.Path, "/") || strings.ContainsAny(rq.Path, "?#") {
		return fmt.Errorf("path %q must start with / and have no query", rq.Path)
	}
	if rq.BodyType != "" && rq.BodyType != "json" && rq.BodyType != "form" {
		return fmt.Errorf("bodyType %q", rq.BodyType)
	}
	if rq.Body != nil && rq.Method == "GET" {
		return errors.New("GET with a body")
	}
	if _, isObj := rq.Body.(map[string]any); rq.BodyType == "form" && !isObj {
		return errors.New("form body must be an object")
	}
	c := &op.c
	var err error
	for i, seg := range strings.Split(rq.Path[1:], "/") {
		v, err := expression.Compile(seg, opts)
		if err != nil {
			return fmt.Errorf("path segment %d: %w", i+1, err)
		}
		c.path = append(c.path, v)
	}
	compile := func(dst *expression.Value, v any, what string) {
		if err != nil || v == nil {
			return
		}
		if *dst, err = expression.Compile(v, opts); err != nil {
			err = fmt.Errorf("%s: %w", what, err)
		}
	}
	compileStr := func(dst *expression.Value, s, what string) {
		if s != "" {
			compile(dst, s, what)
		}
	}
	if rq.Query != nil {
		compile(&c.query, map[string]any(rq.Query), "query")
	}
	if rq.Headers != nil {
		compile(&c.headers, map[string]any(rq.Headers), "headers")
	}
	compile(&c.body, rq.Body, "body")
	rs := op.Response
	compileStr(&c.items, rs.Items, "items")
	compileStr(&c.errorIf, rs.ErrorIf, "errorIf")
	compileStr(&c.errorMessage, rs.ErrorMessage, "errorMessage")
	compileStr(&c.retryIf, rs.RetryIf, "retryIf")
	if err != nil {
		return err
	}
	if rs.ErrorIf == "" && (rs.ErrorMessage != "" || rs.RetryIf != "") {
		return errors.New("errorMessage and retryIf need errorIf")
	}
	if p := op.Pagination; p != nil {
		if p.LinkHeader {
			if p.GraphQLVariable != "" || p.NextURL != "" || p.Next != "" || p.Param != "" || rq.Method != "GET" {
				return errors.New("linkHeader requires GET without another pagination mode")
			}
		} else if p.GraphQLVariable != "" {
			body, _ := rq.Body.(map[string]any)
			variables, ok := body["variables"].(map[string]any)
			_, used := variables[p.GraphQLVariable]
			if p.Next == "" || p.NextURL != "" || p.Param != "" || !identRe.MatchString(p.GraphQLVariable) || rq.Method != "POST" || rq.BodyType == "form" || !op.Idempotent || !ok || used {
				return errors.New("graphqlVariable requires an unused variable in an idempotent JSON POST with next and no other pagination target")
			}
		} else if p.NextURL != "" {
			if p.Next != "" || p.Param != "" || rq.Method != "GET" {
				return errors.New("nextUrl requires GET without cursor pagination")
			}
			compileStr(&c.next, p.NextURL, "pagination.nextUrl")
		} else if p.Next == "" || p.Param == "" {
			return errors.New("pagination needs next and param")
		}
		if p.MaxPages < 0 || p.MaxPages > maxPagesLimit {
			return fmt.Errorf("maxPages must be 0..%d", maxPagesLimit)
		}
		compileStr(&c.next, p.Next, "pagination.next")
	}
	return err
}

// paramSchema is the node's parameter schema: operation plus the union of
// the operations' parameters.
func (d *Definition) paramSchema() json.RawMessage {
	names := slices.Sorted(maps.Keys(d.Operations))
	props := map[string]json.RawMessage{}
	for _, op := range d.Operations {
		maps.Copy(props, op.Params)
	}
	opSchema, _ := json.Marshal(map[string]any{"enum": names})
	props["operation"] = opSchema
	s, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"operation"}, "properties": props, "additionalProperties": false})
	return s
}

// SDKCredentialTypes returns the definition's credential types for the
// registry.
func (d *Definition) SDKCredentialTypes() []sdk.CredentialType {
	var out []sdk.CredentialType
	for _, ct := range d.CredentialTypes {
		if ct.Type != credential.OAuthCode {
			out = append(out, sdk.CredentialType{Type: ct.Type, DisplayName: ct.DisplayName, Fields: ct.Fields})
		}
	}
	return out
}
