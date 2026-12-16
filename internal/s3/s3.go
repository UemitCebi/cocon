// Package s3 is a minimal S3 client (ADR 0037): put, get, head, delete and
// list objects, signed with AWS Signature Version 4. It works with AWS S3
// and S3-compatible services (MinIO, Cloudflare R2, Wasabi, Hetzner, …).
// The caller supplies the HTTP client, so tenant traffic goes through the
// network guard.
package s3

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Config addresses an account.
type Config struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string // temporary credentials; optional
	Region          string // default us-east-1
	// Endpoint is the service URL for S3-compatible services, e.g.
	// http://minio:9000; empty means AWS. Custom endpoints use path-style
	// addressing ({endpoint}/{bucket}/{key}).
	Endpoint string
}

// Client talks to one account.
type Client struct {
	cfg  Config
	http *http.Client
	base *url.URL // nil: AWS
	now  func() time.Time
}

// New returns a client; hc is used for every request.
func New(cfg Config, hc *http.Client) (*Client, error) {
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("s3: access key ID and secret access key are required")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	c := &Client{cfg: cfg, http: hc, now: time.Now}
	if cfg.Endpoint != "" {
		u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || (u.Path != "" && u.Path != "/") {
			return nil, errors.New("s3: endpoint must be an http(s) URL without a path, e.g. https://minio.example.com")
		}
		u.Path = ""
		c.base = u
	}
	return c, nil
}

// Error is an S3 error response.
type Error struct {
	Status  int
	Code    string // e.g. NoSuchKey, AccessDenied, SlowDown
	Message string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("s3: HTTP %d", e.Status)
	}
	return fmt.Sprintf("s3: %s: %s", e.Code, e.Message)
}

// Retryable reports throttling and server errors.
func (e *Error) Retryable() bool {
	return e.Status == 429 || e.Status >= 500 || e.Code == "SlowDown" || e.Code == "RequestTimeout"
}

// IsNotFound reports a missing object or bucket.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound)
}

// Object describes a stored object.
type Object struct {
	Key          string    `json:"key"`
	Size         int64     `json:"size"`
	ETag         string    `json:"etag"`
	LastModified time.Time `json:"lastModified"`
	ContentType  string    `json:"contentType,omitempty"`
}

// Put uploads size bytes from r. The payload is not hashed (UNSIGNED-PAYLOAD),
// so r is streamed once.
func (c *Client) Put(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) (Object, error) {
	if key == "" {
		return Object{}, errors.New("s3: key is required")
	}
	h := http.Header{}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	resp, err := c.do(ctx, http.MethodPut, bucket, key, nil, h, r, size)
	if err != nil {
		return Object{}, err
	}
	_ = resp.Body.Close()
	return Object{Key: key, Size: size, ETag: strings.Trim(resp.Header.Get("ETag"), `"`), ContentType: contentType}, nil
}

// CreateBucket creates a bucket (in the client's region).
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	var body io.Reader
	var size int64
	if c.cfg.Region != "us-east-1" {
		x := `<CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><LocationConstraint>` + c.cfg.Region + `</LocationConstraint></CreateBucketConfiguration>`
		body, size = strings.NewReader(x), int64(len(x))
	}
	resp, err := c.do(ctx, http.MethodPut, bucket, "", nil, nil, body, size)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// Get opens an object; the caller closes the body.
func (c *Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, Object, error) {
	resp, err := c.do(ctx, http.MethodGet, bucket, key, nil, nil, nil, 0)
	if err != nil {
		return nil, Object{}, err
	}
	return resp.Body, objectOf(key, resp), nil
}

// Head returns an object's metadata.
func (c *Client) Head(ctx context.Context, bucket, key string) (Object, error) {
	resp, err := c.do(ctx, http.MethodHead, bucket, key, nil, nil, nil, 0)
	if err != nil {
		return Object{}, err
	}
	_ = resp.Body.Close()
	return objectOf(key, resp), nil
}

// Delete removes an object; a missing object is not an error (S3 semantics).
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	resp, err := c.do(ctx, http.MethodDelete, bucket, key, nil, nil, nil, 0)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// List returns up to max objects under prefix after the continuation token,
// and the token of the next page ("" at the end).
func (c *Client) List(ctx context.Context, bucket, prefix, token string, maxKeys int) ([]Object, string, error) {
	q := url.Values{"list-type": {"2"}}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	if token != "" {
		q.Set("continuation-token", token)
	}
	if maxKeys > 0 {
		q.Set("max-keys", strconv.Itoa(maxKeys))
	}
	resp, err := c.do(ctx, http.MethodGet, bucket, "", q, nil, nil, 0)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var res struct {
		Contents []struct {
			Key          string    `xml:"Key"`
			Size         int64     `xml:"Size"`
			ETag         string    `xml:"ETag"`
			LastModified time.Time `xml:"LastModified"`
		} `xml:"Contents"`
		IsTruncated           bool   `xml:"IsTruncated"`
		NextContinuationToken string `xml:"NextContinuationToken"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&res); err != nil {
		return nil, "", fmt.Errorf("s3: list response: %w", err)
	}
	out := make([]Object, len(res.Contents))
	for i, o := range res.Contents {
		out[i] = Object{Key: o.Key, Size: o.Size, ETag: strings.Trim(o.ETag, `"`), LastModified: o.LastModified.UTC()}
	}
	next := ""
	if res.IsTruncated {
		next = res.NextContinuationToken
	}
	return out, next, nil
}

func objectOf(key string, resp *http.Response) Object {
	o := Object{Key: key, Size: resp.ContentLength, ETag: strings.Trim(resp.Header.Get("ETag"), `"`), ContentType: resp.Header.Get("Content-Type")}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		o.LastModified = t.UTC()
	}
	return o
}

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// do signs and sends a request; non-2xx answers become *Error.
func (c *Client) do(ctx context.Context, method, bucket, key string, q url.Values, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	if bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	if key == "" && method != http.MethodGet && method != http.MethodPut {
		return nil, errors.New("s3: key is required")
	}
	u := c.objectURL(bucket, key)
	u.RawQuery = canonicalQuery(q)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
	}
	for k, v := range h {
		req.Header[k] = v
	}
	payload := emptySHA256
	if method == http.MethodPut {
		payload = "UNSIGNED-PAYLOAD"
	}
	c.sign(req, u, payload)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		e := &Error{Status: resp.StatusCode}
		var x struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		if xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&x) == nil {
			e.Code, e.Message = x.Code, x.Message
		}
		if e.Code == "" && resp.StatusCode == http.StatusNotFound {
			e.Code, e.Message = "NotFound", "the object or bucket does not exist"
		}
		return nil, e
	}
	return resp, nil
}

// objectURL addresses bucket and key: virtual-hosted on AWS (path-style for
// bucket names with dots, which break TLS), path-style on custom endpoints.
func (c *Client) objectURL(bucket, key string) *url.URL {
	path := "/" + uriEncode(key, false)
	if c.base != nil {
		u := *c.base
		u.Path = "/" + bucket + "/" + key
		u.RawPath = "/" + uriEncode(bucket, false) + path
		if key == "" {
			u.Path, u.RawPath = "/"+bucket+"/", "/"+uriEncode(bucket, false)+"/"
		}
		return &u
	}
	host := "s3." + c.cfg.Region + ".amazonaws.com"
	if strings.Contains(bucket, ".") {
		return &url.URL{Scheme: "https", Host: host, Path: "/" + bucket + "/" + key, RawPath: "/" + uriEncode(bucket, false) + path}
	}
	return &url.URL{Scheme: "https", Host: bucket + "." + host, Path: "/" + key, RawPath: path}
}

// sign adds the SigV4 headers (host, x-amz-date, x-amz-content-sha256,
// optional x-amz-security-token) and Authorization.
func (c *Client) sign(req *http.Request, u *url.URL, payload string) {
	now := c.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payload)
	if c.cfg.SessionToken != "" {
		req.Header.Set("x-amz-security-token", c.cfg.SessionToken)
	}
	headers := map[string]string{"host": u.Host, "x-amz-date": amzDate, "x-amz-content-sha256": payload}
	if c.cfg.SessionToken != "" {
		headers["x-amz-security-token"] = c.cfg.SessionToken
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + strings.TrimSpace(headers[k]) + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{req.Method, u.EscapedPath(), u.RawQuery, ch.String(), signed, payload}, "\n")
	scope := day + "/" + c.cfg.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	key := hmacSHA256([]byte("AWS4"+c.cfg.SecretAccessKey), day)
	for _, part := range []string{c.cfg.Region, "s3", "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	sig := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.cfg.AccessKeyID+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// canonicalQuery sorts and encodes parameters the SigV4 way (%20, not +).
func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes everything but unreserved characters; slashes
// stay unless encodeSlash (query values).
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
