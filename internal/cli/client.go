package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// apiClient talks to a cocon server's HTTP API. URL and token come from
// --url, COCON_URL and COCON_TOKEN, then from the login stored by
// `cocon login` (never from repository files).
type apiClient struct {
	base  string
	token string
	http  *http.Client
}

func newAPIClient(base string) (*apiClient, error) {
	if base == "" {
		base = os.Getenv("COCON_URL")
	}
	token := os.Getenv("COCON_TOKEN")
	if base == "" || token == "" {
		stored, path, err := loadClientConfig()
		if err != nil {
			return nil, err
		}
		if stored != nil {
			if base == "" {
				base = stored.URL
			}
			// The stored token belongs to the stored server only.
			if token == "" && sameServer(base, stored.URL) {
				token = stored.Token
			}
			if token == "" {
				return nil, fmt.Errorf("no token for %s: the login in %s is for %s; run cocon login %s or set COCON_TOKEN", base, path, stored.URL, base)
			}
		}
	}
	if base == "" {
		return nil, errors.New("no server: run cocon login <url>, or set COCON_URL (or --url) and COCON_TOKEN")
	}
	if token == "" {
		return nil, errors.New("no token: run cocon login <url>, or set COCON_TOKEN (a personal API token)")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", base)
	}
	return &apiClient{base: strings.TrimSuffix(base, "/"), token: token, http: &http.Client{Timeout: 2 * time.Minute}}, nil
}

// apiError is an error answer of the API.
type apiError struct {
	Status  int             `json:"-"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Body    json.RawMessage `json:"-"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s (HTTP %d, %s)", e.Message, e.Status, e.Code)
}

// do sends a JSON request and decodes a 2xx answer into out (if not nil).
func (c *apiClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Body: raw}
		if json.Unmarshal(raw, e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(raw))
		}
		return e
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// projectID resolves a project by ID or name.
func (c *apiClient) projectID(ctx context.Context, project string) (string, error) {
	if project == "" {
		return "", errors.New("no project: set it in cocon.json or with --project")
	}
	if _, err := uuid.Parse(project); err == nil {
		return project, nil
	}
	var list struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := c.do(ctx, "GET", "/v1/projects", nil, &list); err != nil {
		return "", err
	}
	for _, p := range list.Items {
		if p.Name == project {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("no project named %q (or no access to it)", project)
}
