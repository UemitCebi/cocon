// Package drivenode implements Microsoft Graph drive items (ADR 0055).
package drivenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

const limit = 16 << 20

type Node struct {
	client *http.Client
	origin string
}

func New(client *http.Client) *Node {
	return &Node{credential.WithoutRedirects(client), "https://graph.microsoft.com"}
}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "microsoft.drive", Version: 1, DisplayName: "Microsoft Drive", Category: "action", Mode: sdk.ModePerItem,
		Description: "OneDrive and SharePoint document libraries. Upload replaces a same-name file. Transfers up to 16 MiB.",
		Inputs:      []sdk.Port{{Name: "main"}}, Outputs: []sdk.Port{{Name: "main"}},
		Credentials: []sdk.CredentialSlot{{Name: "auth", Required: true, Types: []string{credential.OAuthCode}}},
		Params: json.RawMessage(`{"type":"object","required":["operation","driveId","itemId"],"additionalProperties":false,"properties":{
 "operation":{"enum":["list","getMetadata","upload","download"]},
 "driveId":{"type":"string","description":"drive ID of the OneDrive or document library"},
 "itemId":{"type":"string","description":"Folder ID for list and upload, file ID for download"},
 "fileName":{"type":"string","description":"Upload name, defaults to binary file name"},
 "binaryField":{"type":"string","default":"data"}}}`)}
}

func segment(s string) bool {
	return strings.TrimSpace(s) != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	c, err := in.Credential("auth")
	if err != nil {
		return sdk.Permanent(err)
	}
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var op, drive, id, name, field string
		for key, dst := range map[string]*string{"operation": &op, "driveId": &drive, "itemId": &id, "fileName": &name, "binaryField": &field} {
			if err := in.ParamInto(key, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		if !segment(drive) || !segment(id) {
			return nil, sdk.Permanent(errors.New("invalid driveId or itemId"))
		}
		if field == "" {
			field = "data"
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		target := n.origin + "/v1.0/drives/" + url.PathEscape(drive) + "/items/" + url.PathEscape(id)
		const selectFields = "?$select=id,name,size,file,folder"
		var body io.Reader
		switch op {
		case "list":
			return n.list(ctx, c, target+"/children"+selectFields)
		case "getMetadata":
			target += selectFields
		case "download":
			target += selectFields + ",@microsoft.graph.downloadUrl"
		case "upload":
			ref, ok := it.Binary[field]
			if !ok || ref.Size > limit {
				return nil, sdk.Permanent(errors.New("upload requires binary data up to 16 MiB"))
			}
			if name == "" {
				name = ref.FileName
			}
			if !segment(name) || strings.Contains(name, ":") {
				return nil, sdk.Permanent(errors.New("invalid upload file name"))
			}
			rc, err := sdk.OpenBlob(ctx, in, ref)
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			data, err := readBounded(rc)
			if err != nil {
				return nil, err
			}
			body = bytes.NewReader(data)
			target += ":/" + url.PathEscape(name) + ":/content"
		default:
			return nil, sdk.Permanent(errors.New("unexpected drive operation"))
		}
		var item driveItem
		if err := n.graph(ctx, c, target, body, &item); err != nil {
			return nil, err
		}
		result, err := item.output()
		if err != nil {
			return nil, err
		}
		if op == "download" {
			data, err := n.request(ctx, item.Download, nil, nil)
			if err != nil {
				return nil, err
			}
			ref, err := sdk.PutBlob(ctx, in, bytes.NewReader(data), sdk.BlobMeta{FileName: item.Name, MimeType: item.File.MimeType})
			if err != nil {
				return nil, err
			}
			result.Binary = map[string]sdk.BlobRef{field: ref}
		}
		return []sdk.Item{result}, nil
	})
}

type driveItem struct {
	ID       string
	Name     string
	Size     int64
	File     struct{ MimeType string }
	Folder   *struct{}
	Download string `json:"@microsoft.graph.downloadUrl"`
}

// Only expose selected metadata. Graph can include temporary URLs even on writes.
func (d driveItem) output() (sdk.Item, error) {
	if d.ID == "" {
		return sdk.Item{}, sdk.Permanent(errors.New("missing Drive item ID"))
	}
	return sdk.Item{JSON: map[string]any{"id": d.ID, "name": d.Name, "size": d.Size, "mimeType": d.File.MimeType, "isFolder": d.Folder != nil}}, nil
}

func (n *Node) list(ctx context.Context, c sdk.Credential, target string) ([]sdk.Item, error) {
	var results []sdk.Item
	seen := map[string]bool{}
	for target != "" {
		if seen[target] || len(seen) >= 100 {
			return nil, sdk.Permanent(errors.New("repeated Drive page or more than 100 pages"))
		}
		seen[target] = true
		var page struct {
			Value []driveItem
			Next  string `json:"@odata.nextLink"`
		}
		if err := n.graph(ctx, c, target, nil, &page); err != nil {
			return nil, err
		}
		if page.Value == nil || len(results)+len(page.Value) > 50000 {
			return nil, sdk.Permanent(errors.New("invalid Drive page or more than 50000 items"))
		}
		for _, d := range page.Value {
			item, err := d.output()
			if err != nil {
				return nil, err
			}
			results = append(results, item)
		}
		target = page.Next
	}
	return results, nil
}

func (n *Node) graph(ctx context.Context, c sdk.Credential, target string, body io.Reader, dst any) error {
	data, err := n.request(ctx, target, body, &c)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, dst) != nil {
		return sdk.Permanent(errors.New("invalid Drive response"))
	}
	return nil
}

func readBounded(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, sdk.Retryable(errors.New("drive read failed"))
	}
	if len(data) > limit {
		return nil, sdk.Permanent(errors.New("drive transfer exceeds 16 MiB"))
	}
	return data, nil
}

// Never propagate transport errors, response text or URLs from either hop.
func (n *Node) request(ctx context.Context, target string, body io.Reader, c *sdk.Credential) ([]byte, error) {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPut
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil || req.URL.Scheme != "https" || req.URL.Host == "" || req.URL.User != nil || strings.Contains(target, "#") {
		return nil, sdk.Permanent(errors.New("invalid Drive URL"))
	}
	if c != nil {
		if req.URL.Scheme+"://"+req.URL.Host != n.origin {
			return nil, sdk.Permanent(errors.New("unexpected Graph origin"))
		}
		if err := credential.ApplyGrant(req, *c); err != nil {
			return nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
	}
	resp, err := n.client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, sdk.Permanent(errors.New("drive destination blocked"))
		}
		return nil, sdk.Retryable(errors.New("drive request failed"))
	}
	defer func() { _ = resp.Body.Close() }()
	status := resp.StatusCode
	if status != http.StatusOK && (method != http.MethodPut || status != http.StatusCreated) {
		err := fmt.Errorf("drive HTTP %d", status)
		if status == 408 || status == 429 || status >= 500 {
			return nil, sdk.Retryable(err)
		}
		return nil, sdk.Permanent(err)
	}
	data, err := readBounded(resp.Body)
	if err != nil {
		return nil, err
	}
	if c != nil {
		if err := credential.CheckGrantResponse(resp, data, c.String("accessToken")); err != nil {
			return nil, err
		}
	}
	return data, nil
}
