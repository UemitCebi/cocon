package codenode

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"unicode/utf8"

	"cocon.xebi.io/pkg/sdk"
)

// MaxReadBinary bounds the binary content one invocation loads into the VM
// (readBinary); larger files belong in util.extractFromFile (ADR 0044).
const MaxReadBinary = 8 << 20

// binaryView builds what user code sees of each item's binary data: name →
// {id, fileName, mimeType, size}, plus data when read is "text" or
// "base64". budget is the content still allowed in this invocation.
func binaryView(ctx context.Context, in sdk.Input, items []sdk.Item, read string, budget *int64) ([]map[string]any, error) {
	views := make([]map[string]any, len(items))
	for i, it := range items {
		if len(it.Binary) == 0 {
			continue
		}
		v := make(map[string]any, len(it.Binary))
		for _, name := range slices.Sorted(maps.Keys(it.Binary)) {
			ref := it.Binary[name]
			e := map[string]any{"id": ref.ID, "size": ref.Size}
			if ref.FileName != "" {
				e["fileName"] = ref.FileName
			}
			if ref.MimeType != "" {
				e["mimeType"] = ref.MimeType
			}
			if read != "" {
				data, err := readContent(ctx, in, ref, read, budget)
				if err != nil {
					return nil, fmt.Errorf("binary data %q of item %d: %w", name, i, err)
				}
				e["data"] = data
			}
			v[name] = e
		}
		views[i] = v
	}
	return views, nil
}

func readContent(ctx context.Context, in sdk.Input, ref sdk.BlobRef, read string, budget *int64) (string, error) {
	if ref.Size > *budget {
		return "", sdk.Permanent(fmt.Errorf("readBinary loads at most %d bytes per run; use util.extractFromFile for large files", MaxReadBinary))
	}
	r, err := sdk.OpenBlob(ctx, in, ref)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.LimitReader(r, *budget+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > *budget {
		return "", sdk.Permanent(fmt.Errorf("readBinary loads at most %d bytes per run; use util.extractFromFile for large files", MaxReadBinary))
	}
	*budget -= int64(len(b))
	if read == "base64" {
		return base64.StdEncoding.EncodeToString(b), nil
	}
	if !utf8.Valid(b) {
		return "", sdk.Permanent(errors.New(`not UTF-8 text; use readBinary "base64"`))
	}
	return string(b), nil
}

// outputBinary maps the binary field of a returned item back to blob
// references. Code can pass on files it received (by id) and change their
// fileName and mimeType; it cannot create new ones.
func outputBinary(b map[string]any, known map[string]sdk.BlobRef, item int) (map[string]sdk.BlobRef, error) {
	if len(b) == 0 {
		return nil, nil
	}
	out := make(map[string]sdk.BlobRef, len(b))
	for _, name := range slices.Sorted(maps.Keys(b)) {
		e, _ := b[name].(map[string]any)
		id, _ := e["id"].(string)
		ref, ok := known[id]
		if !ok {
			return nil, sdk.Permanent(fmt.Errorf("returned item %d: binary data %q must keep the id of an input file; code cannot create files (return the content in json and use util.convertToFile)", item, name))
		}
		if s, ok := e["fileName"].(string); ok {
			ref.FileName = s
		}
		if s, ok := e["mimeType"].(string); ok {
			ref.MimeType = s
		}
		out[name] = ref
	}
	return out, nil
}

// knownBlobs indexes the input items' binary data by id.
func knownBlobs(items []sdk.Item) map[string]sdk.BlobRef {
	known := map[string]sdk.BlobRef{}
	for _, it := range items {
		for _, ref := range it.Binary {
			known[ref.ID] = ref
		}
	}
	return known
}
