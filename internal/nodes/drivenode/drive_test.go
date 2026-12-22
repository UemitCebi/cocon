package drivenode

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

func TestDrive(t *testing.T) {
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.RawQuery != "secret" {
			t.Error("wrong download request")
		}
		switch r.URL.Path {
		case "/file":
			fmt.Fprint(w, "csv")
		case "/redirect":
			http.Redirect(w, r, "/file?secret", http.StatusFound)
		case "/fail":
			http.Error(w, "secret", http.StatusServiceUnavailable)
		default:
			t.Error("unexpected download")
		}
	}))
	defer files.Close()
	graph := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-grant" {
			t.Error("missing grant")
		}
		const base = "/v1.0/drives/d/items/"
		switch r.URL.Path {
		case base + "folder/children":
			fmt.Fprintf(w, `{"value":[{"id":"a","folder":{}}],"@odata.nextLink":"https://%s/next"}`, r.Host)
			return
		case "/next":
			fmt.Fprint(w, `{"value":[{"id":"b"}]}`)
			return
		case base + "bad/children":
			fmt.Fprintf(w, `{"value":[],"@odata.nextLink":"%s/file?secret"}`, files.URL)
			return
		case base + "folder:/a b.csv:/content":
			data, _ := io.ReadAll(r.Body)
			if r.Method != "PUT" || string(data) != "csv" {
				t.Error("wrong upload")
			}
			w.WriteHeader(http.StatusCreated)
		case base + "file", base + "redirect", base + "fail", base + "insecure":
		default:
			t.Error("wrong path", r.URL.Path)
		}
		u := files.URL + "/" + strings.TrimPrefix(r.URL.Path, base) + "?secret"
		if r.URL.Path == base+"insecure" {
			u = "http://example.invalid/?secret"
		}
		fmt.Fprintf(w, `{"id":"a","name":"a b.csv","size":3,"file":{"mimeType":"text/csv"},"@microsoft.graph.downloadUrl":%q}`, u)
	}))
	defer graph.Close()
	n := New(graph.Client())
	n.origin = graph.URL
	for _, tc := range []struct {
		op, id string
		fail   bool
	}{
		{"list", "folder", false}, {"getMetadata", "file", false}, {"download", "file", false}, {"upload", "folder", false},
		{"list", "bad", true}, {"download", "redirect", true}, {"download", "fail", true}, {"download", "insecure", true}, {"download", "..", true},
	} {
		in := &sdktest.Input{
			Params:      map[string]any{"operation": tc.op, "driveId": "d", "itemId": tc.id},
			Ports:       map[string][]sdk.Item{"main": {{JSON: map[string]any{}, Binary: map[string]sdk.BlobRef{"data": {ID: "input", Size: 3, FileName: "a b.csv"}}}}},
			Blobs:       map[string][]byte{"input": []byte("csv")},
			Credentials: map[string]sdk.Credential{"auth": sdk.NewCredential("g", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": graph.URL, "accessToken": "test-grant"})},
		}
		out, err := sdktest.Run(t.Context(), n, in)
		if tc.fail {
			if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), files.URL) {
				t.Fatalf("%v: %v", tc, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%v: %v", tc, err)
		}
		items := out.Ports["main"]
		if len(items) == 0 || items[0].JSON["id"] != "a" || strings.Contains(fmt.Sprint(items), "secret") {
			t.Fatalf("%v: %v", tc, items)
		}
		if tc.op == "list" && (len(items) != 2 || items[1].JSON["id"] != "b") {
			t.Fatal(items)
		}
		if tc.op == "download" {
			ref := items[0].Binary["data"]
			if string(in.Blobs[ref.ID]) != "csv" || ref.MimeType != "text/csv" || ref.FileName != "a b.csv" {
				t.Fatal(ref)
			}
		}
	}
}

func TestDriveSizeLimit(t *testing.T) {
	if _, err := readBounded(strings.NewReader(strings.Repeat("x", limit+1))); err == nil || sdk.IsRetryable(err) {
		t.Fatal(err)
	}
}
