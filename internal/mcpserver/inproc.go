package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// apiCall sends a request to the REST API in-process with the agent's own
// token, so every tool is subject to exactly the checks of the API (ADR
// 0029).
type apiCall struct {
	api   http.Handler
	token string
}

// apiError is an error answer of the API, passed to the agent as the tool's
// error message.
type apiError struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
	Body    json.RawMessage
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("%s (%s)", e.Message, e.Code)
}

// do calls method path with body (JSON, nil for none) and returns the
// answer's JSON; a status of 300 or more is an *apiError.
func (c apiCall) do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	c.api.ServeHTTP(rec, req)
	if rec.status >= 300 {
		e := &apiError{Status: rec.status, Body: rec.body.Bytes()}
		_ = json.Unmarshal(rec.body.Bytes(), e)
		return nil, e
	}
	return rec.body.Bytes(), nil
}

// into is do with the answer decoded into out.
func (c apiCall) into(ctx context.Context, method, path string, body, out any) error {
	raw, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(out)
}

// recorder is a minimal http.ResponseWriter.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.body.Write(b)
}

func errorsAs(err error, target **apiError) bool { return errors.As(err, target) }
