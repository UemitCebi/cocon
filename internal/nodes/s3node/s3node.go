// Package s3node holds the S3 node s3.object@1 and the s3 credential
// (ADR 0037): upload binary data, download objects as binary data, list
// and delete objects, on AWS S3 or any S3-compatible service.
package s3node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/pkg/sdk"
)

const (
	defaultMaxKeys = 1000
	maxMaxKeys     = 50_000
)

var operations = []string{"upload", "download", "list", "delete"}

// CredentialType is the s3 credential.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: "s3", DisplayName: "S3", Fields: []sdk.CredentialField{
		{Name: "accessKeyId", DisplayName: "Access key ID", Required: true},
		{Name: "secretAccessKey", DisplayName: "Secret access key", Secret: true, Required: true},
		{Name: "sessionToken", DisplayName: "Session token (temporary credentials)", Secret: true},
		{Name: "region", DisplayName: "Region (default us-east-1; auto for R2)"},
		{Name: "endpoint", DisplayName: "Endpoint for S3-compatible services, e.g. https://<account>.r2.cloudflarestorage.com"},
	}}
}

// Node is s3.object@1.
type Node struct {
	client *http.Client
}

// New returns the node; requests go through client (a netguard client in
// production).
func New(client *http.Client) *Node { return &Node{client: client} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "s3.object", Version: 1, Mode: sdk.ModePerItem, DisplayName: "S3", Category: "action",
		Description: "Uploads the item's binary data to S3, downloads an object as binary data, lists or deletes objects.",
		Inputs:      mainPort, Outputs: mainPort,
		Idempotent:  true, // same key, same content: repeating is harmless
		Credentials: []sdk.CredentialSlot{{Name: "s3", Types: []string{"s3"}, Required: true}},
		Params: json.RawMessage(`{"type":"object","required":["operation","bucket"],"properties":{
			"operation":{"enum":["upload","download","list","delete"]},
			"bucket":{"type":"string"},
			"key":{"type":"string","description":"object key (upload, download, delete); upload defaults to the file name"},
			"prefix":{"type":"string","description":"list: only keys starting with this"},
			"maxKeys":{"type":"integer","minimum":1,"maximum":50000,"default":1000,"description":"list: at most this many objects"},
			"binaryField":{"type":"string","default":"data","description":"upload: binary data to send; download: where to put the object"},
			"contentType":{"type":"string","description":"upload: overrides the binary data's media type"}}}`),
	}
}

// ValidateParams implements sdk.ParamValidator.
func (*Node) ValidateParams(p map[string]any) error {
	if op, ok := p["operation"].(string); ok && !strings.Contains(op, "{{") && !slices.Contains(operations, op) {
		return fmt.Errorf("operation must be one of %v", operations)
	}
	return nil
}

type params struct {
	Operation   string `json:"operation"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	Prefix      string `json:"prefix"`
	MaxKeys     int    `json:"maxKeys"`
	BinaryField string `json:"binaryField"`
	ContentType string `json:"contentType"`
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	cred, err := in.Credential("s3")
	if err != nil {
		return err
	}
	c, err := s3.New(s3.Config{AccessKeyID: cred.String("accessKeyId"), SecretAccessKey: cred.String("secretAccessKey"),
		SessionToken: cred.String("sessionToken"), Region: strings.TrimSpace(cred.String("region")),
		Endpoint: strings.TrimSpace(cred.String("endpoint"))}, n.client)
	if err != nil {
		return sdk.Permanent(err)
	}
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, item sdk.Item) ([]sdk.Item, error) {
		var p params
		for name, dst := range map[string]any{"operation": &p.Operation, "bucket": &p.Bucket, "key": &p.Key, "prefix": &p.Prefix,
			"maxKeys": &p.MaxKeys, "binaryField": &p.BinaryField, "contentType": &p.ContentType} {
			if err := in.ParamInto(name, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		p.BinaryField = cmpOr(p.BinaryField, "data")
		p.Bucket = strings.TrimSpace(p.Bucket)
		if p.Bucket == "" {
			return nil, sdk.Permanent(errors.New("bucket is required"))
		}
		switch p.Operation {
		case "upload":
			return upload(ctx, in, c, p, item)
		case "download":
			return download(ctx, in, c, p)
		case "list":
			return list(ctx, c, p)
		case "delete":
			if p.Key == "" {
				return nil, sdk.Permanent(errors.New("key is required"))
			}
			if err := c.Delete(ctx, p.Bucket, p.Key); err != nil {
				return nil, classify(err)
			}
			return []sdk.Item{{JSON: map[string]any{"bucket": p.Bucket, "key": p.Key, "deleted": true}}}, nil
		default:
			return nil, sdk.Permanent(fmt.Errorf("operation must be one of %v", operations))
		}
	})
}

func upload(ctx context.Context, in sdk.Input, c *s3.Client, p params, item sdk.Item) ([]sdk.Item, error) {
	ref, ok := item.Binary[p.BinaryField]
	if !ok {
		return nil, sdk.Permanent(fmt.Errorf("the item has no binary data %q to upload", p.BinaryField))
	}
	key := cmpOr(p.Key, ref.FileName)
	if key == "" {
		return nil, sdk.Permanent(errors.New("key is required (the binary data has no file name)"))
	}
	rc, err := sdk.OpenBlob(ctx, in, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	obj, err := c.Put(ctx, p.Bucket, key, rc, ref.Size, cmpOr(p.ContentType, ref.MimeType))
	if err != nil {
		return nil, classify(err)
	}
	return []sdk.Item{{JSON: map[string]any{"bucket": p.Bucket, "key": obj.Key, "size": obj.Size, "etag": obj.ETag}}}, nil
}

func download(ctx context.Context, in sdk.Input, c *s3.Client, p params) ([]sdk.Item, error) {
	if p.Key == "" {
		return nil, sdk.Permanent(errors.New("key is required"))
	}
	rc, obj, err := c.Get(ctx, p.Bucket, p.Key)
	if err != nil {
		return nil, classify(err)
	}
	defer func() { _ = rc.Close() }()
	name := p.Key[strings.LastIndex(p.Key, "/")+1:]
	ref, err := sdk.PutBlob(ctx, in, rc, sdk.BlobMeta{MimeType: obj.ContentType, FileName: name})
	if err != nil {
		return nil, err
	}
	return []sdk.Item{{JSON: map[string]any{"bucket": p.Bucket, "key": p.Key, "size": ref.Size, "etag": obj.ETag,
		"lastModified": obj.LastModified, "contentType": obj.ContentType}, Binary: map[string]sdk.BlobRef{p.BinaryField: ref}}}, nil
}

// list emits one item per object, following pages up to maxKeys.
func list(ctx context.Context, c *s3.Client, p params) ([]sdk.Item, error) {
	limit := cmpOr(p.MaxKeys, defaultMaxKeys)
	if limit < 1 || limit > maxMaxKeys {
		return nil, sdk.Permanent(fmt.Errorf("maxKeys must be between 1 and %d", maxMaxKeys))
	}
	var items []sdk.Item
	token := ""
	for len(items) < limit {
		objs, next, err := c.List(ctx, p.Bucket, p.Prefix, token, min(1000, limit-len(items)))
		if err != nil {
			return nil, classify(err)
		}
		for _, o := range objs {
			items = append(items, sdk.Item{JSON: map[string]any{"bucket": p.Bucket, "key": o.Key, "size": o.Size, "etag": o.ETag, "lastModified": o.LastModified}})
		}
		if next == "" {
			break
		}
		token = next
	}
	return items, nil
}

// classify: throttling and server errors are retryable, other S3 errors
// (missing key, access denied) permanent; transport errors retryable unless
// the network guard blocked the destination.
func classify(err error) error {
	var se *s3.Error
	switch {
	case errors.As(err, &se) && se.Retryable():
		return sdk.WithCode(sdk.Retryable(err), errorCode(se))
	case errors.As(err, &se):
		return sdk.WithCode(sdk.Permanent(err), errorCode(se))
	case netguard.IsBlocked(err):
		return sdk.Permanent(err)
	default:
		return sdk.Retryable(err)
	}
}

// errorCode is s3_<S3 code>, e.g. s3_NoSuchKey, or s3_<status> for errors
// without a body (HEAD).
func errorCode(e *s3.Error) string {
	if e.Code != "" {
		return "s3_" + e.Code
	}
	return fmt.Sprintf("s3_%d", e.Status)
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}
