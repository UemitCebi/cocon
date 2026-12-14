package httpnode

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// Pagination limits (ADR 0032).
const (
	defaultMaxPages = 100
	maxMaxPages     = 1000
	// MaxRecords caps the records one input item may produce.
	MaxRecords = 50_000
)

// pagination is the pagination parameter.
type pagination struct {
	Mode       string `json:"mode"`
	ItemsPath  string `json:"itemsPath"`
	NextPath   string `json:"nextPath"`
	CursorPath string `json:"cursorPath"`
	Param      string `json:"param"`
	Start      *int64 `json:"start"`
	PageSize   int    `json:"pageSize"`
	MaxPages   int    `json:"maxPages"`
	OnMaxPages string `json:"onMaxPages"`
}

const paginationSchema = `{"type":"object","required":["mode"],"description":"follow pages and emit one item per record instead of one response item","properties":{
	"mode":{"enum":["linkHeader","nextUrl","cursor","page","offset"],"description":"linkHeader: Link rel=next; nextUrl: URL at nextPath; cursor: token at cursorPath sent as param; page: param counts up from start (1); offset: param advances by the records received from start (0)"},
	"itemsPath":{"type":"string","description":"dotted path to the records array in each page's body; empty: the body is the array"},
	"nextPath":{"type":"string","description":"nextUrl: dotted path to the next page's URL"},
	"cursorPath":{"type":"string","description":"cursor: dotted path to the next cursor"},
	"param":{"type":"string","description":"cursor, page, offset: query parameter to send"},
	"start":{"type":"integer","description":"page: first page (default 1); offset: first offset (default 0)"},
	"pageSize":{"type":"integer","minimum":0,"description":"page, offset: a page with fewer records is the last"},
	"maxPages":{"type":"integer","minimum":1,"maximum":1000,"default":100},
	"onMaxPages":{"enum":["error","stop"],"default":"error","description":"what happens when more pages remain after maxPages"}}}`

func (pg *pagination) check() error {
	switch pg.Mode {
	case "linkHeader":
	case "nextUrl":
		if pg.NextPath == "" {
			return errors.New("pagination mode nextUrl needs nextPath")
		}
	case "cursor":
		if pg.CursorPath == "" || pg.Param == "" {
			return errors.New("pagination mode cursor needs cursorPath and param")
		}
	case "page", "offset":
		if pg.Param == "" {
			return fmt.Errorf("pagination mode %s needs param", pg.Mode)
		}
	default:
		return fmt.Errorf("unknown pagination mode %q", pg.Mode)
	}
	if pg.MaxPages == 0 {
		pg.MaxPages = defaultMaxPages
	}
	if pg.MaxPages < 1 || pg.MaxPages > maxMaxPages {
		return fmt.Errorf("pagination maxPages must be 1 to %d", maxMaxPages)
	}
	if pg.PageSize < 0 {
		return errors.New("pagination pageSize must not be negative")
	}
	if pg.OnMaxPages != "" && pg.OnMaxPages != "error" && pg.OnMaxPages != "stop" {
		return errors.New("pagination onMaxPages must be error or stop")
	}
	return nil
}

// paginate sends the request and its follow-up pages and returns one item
// per record. Every page is sent to the first request's scheme and host
// only, because credentials go with each page.
func (r *Request) paginate(ctx context.Context, p params, auth func(*http.Request) error) ([]sdk.Item, error) {
	pg := *p.Pagination
	if err := pg.check(); err != nil {
		return nil, sdk.Permanent(err)
	}
	if p.BodyType == "binary" || p.ResponseFormat == "file" || p.ResponseFormat == "text" {
		return nil, sdk.Permanent(errors.New("pagination needs JSON responses and no binary body"))
	}
	var counter int64
	switch {
	case pg.Start != nil:
		counter = *pg.Start
	case pg.Mode == "page":
		counter = 1
	}
	var origin *url.URL
	var items []sdk.Item
	prevCursor := ""
	for page := 1; ; page++ {
		if pg.Mode == "page" || pg.Mode == "offset" {
			p.Query = withQuery(p.Query, pg.Param, strconv.FormatInt(counter, 10))
		}
		req, cancel, err := build(ctx, p, nil)
		if err != nil {
			return nil, err
		}
		if origin == nil {
			origin = req.URL
		} else if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
			cancel()
			return nil, sdk.Permanent(fmt.Errorf("next page %s://%s is not on %s://%s", req.URL.Scheme, req.URL.Host, origin.Scheme, origin.Host))
		}
		if auth != nil {
			if err := auth(req); err != nil {
				cancel()
				return nil, err
			}
		}
		res, err := r.do(req, p)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page, err)
		}
		body := res.json["body"]
		records, err := recordsOf(body, pg.ItemsPath)
		if err != nil {
			return nil, sdk.Permanent(fmt.Errorf("page %d: %w", page, err))
		}
		for _, rec := range records {
			m, ok := rec.(map[string]any)
			if !ok {
				m = map[string]any{"value": rec}
			}
			items = append(items, sdk.Item{JSON: m})
		}
		if len(items) > MaxRecords {
			return nil, sdk.Permanent(fmt.Errorf("more than %d records", MaxRecords))
		}
		if len(records) == 0 {
			return items, nil
		}
		// Find the next page; done when there is none.
		next := ""
		switch pg.Mode {
		case "linkHeader":
			if h, ok := res.json["headers"].(map[string]any); ok {
				link, _ := h["link"].(string)
				next = linkNext(link)
			}
		case "nextUrl":
			if v, ok := lookup(body, pg.NextPath); ok && v != nil {
				next = fmt.Sprint(v)
			}
		case "cursor":
			if v, ok := lookup(body, pg.CursorPath); ok && v != nil {
				next = fmt.Sprint(v)
			}
			if next == prevCursor {
				next = "" // a repeated cursor would loop forever
			}
			prevCursor = next
		case "page", "offset":
			if pg.PageSize > 0 && len(records) < pg.PageSize {
				return items, nil
			}
			if pg.Mode == "page" {
				counter++
			} else {
				counter += int64(len(records))
			}
			next = "more"
		}
		if next == "" {
			return items, nil
		}
		if page >= pg.MaxPages {
			if pg.OnMaxPages == "stop" {
				return items, nil
			}
			return nil, sdk.Permanent(fmt.Errorf("more than %d pages; raise pagination.maxPages or set onMaxPages to stop", pg.MaxPages))
		}
		switch pg.Mode {
		case "linkHeader", "nextUrl":
			u, err := req.URL.Parse(next) // relative links resolve against the current page
			if err != nil {
				return nil, sdk.Permanent(fmt.Errorf("page %d: invalid next URL: %w", page, err))
			}
			p.URL, p.Query = u.String(), nil
		case "cursor":
			p.Query = withQuery(p.Query, pg.Param, next)
		}
	}
}

// withQuery returns a copy of q with name set to value.
func withQuery(q map[string]any, name, value string) map[string]any {
	c := maps.Clone(q)
	if c == nil {
		c = map[string]any{}
	}
	c[name] = value
	return c
}

// recordsOf returns the records array at path ("" = the body itself); a
// missing or null value means no records.
func recordsOf(body any, path string) ([]any, error) {
	v := body
	if path != "" {
		var ok bool
		if v, ok = lookup(body, path); !ok {
			return nil, nil
		}
	}
	switch a := v.(type) {
	case nil:
		return nil, nil
	case []any:
		return a, nil
	}
	if path == "" {
		return nil, errors.New("the response body is not an array; set pagination.itemsPath")
	}
	return nil, fmt.Errorf("%s is not an array", path)
}

// lookup follows a dotted path through objects. A key that contains dots
// (@odata.nextLink) matches as a whole first.
func lookup(v any, path string) (any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	if x, ok := m[path]; ok {
		return x, true
	}
	head, rest, found := strings.Cut(path, ".")
	if !found {
		return nil, false
	}
	x, ok := m[head]
	if !ok {
		return nil, false
	}
	return lookup(x, rest)
}

// linkNext returns the rel="next" URL of a Link header (RFC 8288).
func linkNext(header string) string {
	for part := range strings.SplitSeq(header, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok {
			continue
		}
		target = strings.TrimSpace(target)
		if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(param), "=")
			if !strings.EqualFold(strings.TrimSpace(k), "rel") {
				continue
			}
			for rel := range strings.FieldsSeq(strings.Trim(strings.TrimSpace(v), `"`)) {
				if strings.EqualFold(rel, "next") {
					return target[1 : len(target)-1]
				}
			}
		}
	}
	return ""
}
