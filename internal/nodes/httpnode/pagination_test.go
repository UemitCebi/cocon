package httpnode_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"cocon.xebi.io/pkg/sdk"
)

// pager serves the same five records through every pagination style.
func pager(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	unauthorized := &atomic.Int32{}
	records := []obj{{"id": 1}, {"id": 2}, {"id": 3}, {"id": 4}, {"id": 5}}
	slice := func(from, n int) []obj {
		if from >= len(records) {
			return []obj{}
		}
		return records[from:min(from+n, len(records))]
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			unauthorized.Add(1)
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
		switch r.URL.Path {
		case "/issues": // GitHub style: array body, Link header
			page := max(1, atoi(q.Get("page")))
			if page < 3 {
				w.Header().Set("Link", fmt.Sprintf(`<%s/issues?page=%d&since=%s>; rel="next", <%s/issues?page=3>; rel="last"`,
					srv.URL, page+1, q.Get("since"), srv.URL))
			}
			write(slice((page-1)*2, 2))
		case "/relative":
			page := max(1, atoi(q.Get("page")))
			if page < 3 {
				w.Header().Set("Link", fmt.Sprintf(`</relative?page=%d>; rel="next"`, page+1))
			}
			write(slice((page-1)*2, 2))
		case "/cursor":
			from := atoi(q.Get("after"))
			out := obj{"data": slice(from, 2), "meta": obj{"next": nil}}
			if from+2 < len(records) {
				out["meta"] = obj{"next": strconv.Itoa(from + 2)}
			}
			write(out)
		case "/pages":
			write(obj{"items": slice((atoi(q.Get("page"))-1)*2, 2)})
		case "/offset":
			write(slice(atoi(q.Get("offset")), 2))
		case "/graph":
			from := atoi(q.Get("skip"))
			out := obj{"value": slice(from, 2)}
			if from+2 < len(records) {
				out["@odata.nextLink"] = fmt.Sprintf("%s/graph?skip=%d", srv.URL, from+2)
			}
			write(out)
		case "/forever":
			w.Header().Set("Link", fmt.Sprintf(`<%s/forever>; rel="next"`, srv.URL))
			write(slice(0, 1))
		case "/elsewhere":
			w.Header().Set("Link", `<http://other.example/steal>; rel="next"`)
			write(slice(0, 1))
		case "/object":
			write(obj{"a": 1})
		case "/scalars":
			write([]any{"x", 2})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, unauthorized
}

func ids(t *testing.T, items []sdk.Item) string {
	t.Helper()
	var s []string
	for _, it := range items {
		s = append(s, fmt.Sprint(it.JSON["id"]))
	}
	return strings.Join(s, ",")
}

func TestPagination(t *testing.T) {
	srv, unauthorized := pager(t)
	c := sdk.NewCredential("c", "httpBearer", obj{"token": "tok"})
	cred := &c
	cases := []struct {
		name, path string
		pg         obj
		query      obj
	}{
		{"link header", "/issues", obj{"mode": "linkHeader"}, obj{"since": "2026-01-01T00:00:00Z", "page": "1"}},
		{"relative link", "/relative", obj{"mode": "linkHeader"}, nil},
		{"cursor", "/cursor", obj{"mode": "cursor", "itemsPath": "data", "cursorPath": "meta.next", "param": "after"}, nil},
		{"page", "/pages", obj{"mode": "page", "itemsPath": "items", "param": "page", "pageSize": 2}, nil},
		{"page until empty", "/pages", obj{"mode": "page", "itemsPath": "items", "param": "page"}, nil},
		{"offset", "/offset", obj{"mode": "offset", "param": "offset", "pageSize": 2}, nil},
		{"next url with dotted key", "/graph", obj{"mode": "nextUrl", "itemsPath": "value", "nextPath": "@odata.nextLink"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := run(t, obj{"url": srv.URL + c.path, "query": c.query, "pagination": c.pg}, cred)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(t, out.Ports["main"]); got != "1,2,3,4,5" {
				t.Errorf("records %s, want 1,2,3,4,5", got)
			}
		})
	}
	if n := unauthorized.Load(); n != 0 {
		t.Errorf("%d pages were sent without the credential", n)
	}

	t.Run("lineage points at the input item", func(t *testing.T) {
		out, err := run(t, obj{"url": srv.URL + "/offset", "pagination": obj{"mode": "offset", "param": "offset"}}, cred)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range out.Ports["main"] {
			if len(it.Lineage) != 1 || it.Lineage[0].Index != 0 {
				t.Fatalf("lineage %v", it.Lineage)
			}
		}
	})
	t.Run("scalars are wrapped", func(t *testing.T) {
		out, err := run(t, obj{"url": srv.URL + "/scalars", "pagination": obj{"mode": "linkHeader"}}, cred)
		if err != nil {
			t.Fatal(err)
		}
		if items := out.Ports["main"]; len(items) != 2 || items[0].JSON["value"] != "x" {
			t.Errorf("items %v", items)
		}
	})

	failures := []struct {
		name   string
		params obj
		want   string
	}{
		{"max pages", obj{"url": srv.URL + "/forever", "pagination": obj{"mode": "linkHeader", "maxPages": 3}}, "more than 3 pages"},
		{"other host", obj{"url": srv.URL + "/elsewhere", "pagination": obj{"mode": "linkHeader"}}, "is not on"},
		{"object body", obj{"url": srv.URL + "/object", "pagination": obj{"mode": "linkHeader"}}, "itemsPath"},
		{"items path not an array", obj{"url": srv.URL + "/object", "pagination": obj{"mode": "linkHeader", "itemsPath": "a"}}, "not an array"},
		{"cursor without param", obj{"url": srv.URL + "/cursor", "pagination": obj{"mode": "cursor", "cursorPath": "meta.next"}}, "needs cursorPath and param"},
		{"file response", obj{"url": srv.URL + "/issues", "responseFormat": "file", "pagination": obj{"mode": "linkHeader"}}, "JSON responses"},
		{"idempotency key", obj{"url": srv.URL + "/issues", "idempotencyKey": true, "pagination": obj{"mode": "linkHeader"}}, "idempotencyKey"},
	}
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			_, err := run(t, f.params, cred)
			if err == nil || !strings.Contains(err.Error(), f.want) || sdk.IsRetryable(err) {
				t.Errorf("err %v, want permanent %q", err, f.want)
			}
		})
	}
	t.Run("max pages stop", func(t *testing.T) {
		out, err := run(t, obj{"url": srv.URL + "/forever", "pagination": obj{"mode": "linkHeader", "maxPages": 3, "onMaxPages": "stop"}}, cred)
		if err != nil || len(out.Ports["main"]) != 3 {
			t.Errorf("stop: %v %v", out, err)
		}
	})
}
