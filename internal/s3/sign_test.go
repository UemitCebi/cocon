package s3

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// TestSignAWSExample checks the signer against the "GET Bucket (List
// Objects)" example of AWS's Signature Version 4 documentation.
func TestSignAWSExample(t *testing.T) {
	c := &Client{cfg: Config{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", Region: "us-east-1"},
		now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }}
	u := &url.URL{Scheme: "https", Host: "examplebucket.s3.amazonaws.com", Path: "/"}
	u.RawQuery = canonicalQuery(url.Values{"max-keys": {"2"}, "prefix": {"J"}})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
	c.sign(req, u, emptySHA256)
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("authorization\n got %s\nwant %s", got, want)
	}
}

func TestURIEncode(t *testing.T) {
	if got := uriEncode("a b/ü+~", false); got != "a%20b/%C3%BC%2B~" {
		t.Errorf("path %s", got)
	}
	if got := uriEncode("a/b", true); got != "a%2Fb" {
		t.Errorf("query %s", got)
	}
}
