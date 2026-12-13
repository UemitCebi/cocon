package util

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// Limits against decompression bombs.
const (
	maxZipEntries = 1000
	// maxUncompressed bounds the bytes one item decompresses to.
	maxUncompressed int64 = 1 << 30
)

var errTooLarge = errors.New("decompressed data exceeds 1 GiB")

// Compression compresses binary data to gzip or zip and decompresses it.
type Compression struct{}

func (Compression) Describe() sdk.Description {
	return sdk.Description{Type: "util.compression", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Compression", Category: "transform",
		Description: "Compresses binary data to gzip or zip, or decompresses it (a zip's files become binary fields file_0, file_1, …).",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Params: schema(`{"type":"object","required":["operation","format"],"properties":{
			"operation":{"enum":["compress","decompress"]},
			"format":{"enum":["gzip","zip"]},
			"binaryField":{"type":"string","default":"data","description":"the binary data to (de)compress; zip compress: comma-separated, default all"},
			"outputField":{"type":"string","default":"data","description":"compress, gzip decompress: the binary field written; zip decompress: the prefix (file → file_0, file_1, …)"},
			"fileName":{"type":"string","description":"compress: the archive's file name"}},
			"additionalProperties":false}`)}
}

type compressionParams struct {
	Operation, Format, BinaryField, OutputField, FileName string
}

func (Compression) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var p compressionParams
		for name, dst := range map[string]*string{"operation": &p.Operation, "format": &p.Format, "binaryField": &p.BinaryField,
			"outputField": &p.OutputField, "fileName": &p.FileName} {
			if err := in.ParamInto(name, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		var bin map[string]sdk.BlobRef
		var err error
		switch p.Operation + "/" + p.Format {
		case "compress/gzip":
			bin, err = gzipCompress(ctx, in, it, p)
		case "compress/zip":
			bin, err = zipCompress(ctx, in, it, p)
		case "decompress/gzip":
			bin, err = gzipDecompress(ctx, in, it, p)
		case "decompress/zip":
			bin, err = zipDecompress(ctx, in, it, p)
		default:
			err = sdk.Permanent(fmt.Errorf("unknown operation %q or format %q", p.Operation, p.Format))
		}
		if err != nil {
			return nil, err
		}
		return []sdk.Item{{JSON: it.JSON, Binary: bin}}, nil
	})
}

// produce streams what write writes into a new blob.
func produce(ctx context.Context, in sdk.Input, meta sdk.BlobMeta, write func(io.Writer) error) (sdk.BlobRef, error) {
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(write(pw)) }()
	ref, err := sdk.PutBlob(ctx, in, pr, meta)
	_ = pr.CloseWithError(errors.New("blob store stopped reading"))
	return ref, err
}

func gzipCompress(ctx context.Context, in sdk.Input, it sdk.Item, p compressionParams) (map[string]sdk.BlobRef, error) {
	src, err := binary(it, orDefault(p.BinaryField, "data"))
	if err != nil {
		return nil, err
	}
	name := orDefault(p.FileName, orDefault(src.FileName, "data")+".gz")
	ref, err := produce(ctx, in, sdk.BlobMeta{MimeType: "application/gzip", FileName: name}, func(w io.Writer) error {
		rc, err := sdk.OpenBlob(ctx, in, src)
		if err != nil {
			return err
		}
		defer func() { _ = rc.Close() }()
		zw := gzip.NewWriter(w)
		zw.Name = src.FileName
		if _, err := io.Copy(zw, rc); err != nil {
			return err
		}
		return zw.Close()
	})
	if err != nil {
		return nil, err
	}
	return map[string]sdk.BlobRef{orDefault(p.OutputField, "data"): ref}, nil
}

func zipCompress(ctx context.Context, in sdk.Input, it sdk.Item, p compressionParams) (map[string]sdk.BlobRef, error) {
	var fields []string
	if p.BinaryField == "" {
		fields = slices.Sorted(maps.Keys(it.Binary))
	} else {
		for f := range strings.SplitSeq(p.BinaryField, ",") {
			fields = append(fields, strings.TrimSpace(f))
		}
	}
	if len(fields) == 0 {
		return nil, sdk.Permanent(errors.New("the item has no binary data"))
	}
	srcs := make([]sdk.BlobRef, len(fields))
	for k, f := range fields {
		ref, err := binary(it, f)
		if err != nil {
			return nil, err
		}
		srcs[k] = ref
	}
	name := orDefault(p.FileName, "data.zip")
	ref, err := produce(ctx, in, sdk.BlobMeta{MimeType: "application/zip", FileName: name}, func(w io.Writer) error {
		zw := zip.NewWriter(w)
		used := map[string]bool{}
		for k, src := range srcs {
			entry := uniqueName(used, entryName(src, fields[k]))
			fw, err := zw.Create(entry)
			if err != nil {
				return err
			}
			rc, err := sdk.OpenBlob(ctx, in, src)
			if err != nil {
				return err
			}
			_, err = io.Copy(fw, rc)
			_ = rc.Close()
			if err != nil {
				return err
			}
		}
		return zw.Close()
	})
	if err != nil {
		return nil, err
	}
	return map[string]sdk.BlobRef{orDefault(p.OutputField, "data"): ref}, nil
}

func entryName(ref sdk.BlobRef, field string) string {
	if n := path.Base(strings.ReplaceAll(ref.FileName, `\`, "/")); n != "" && n != "." && n != "/" && n != ".." {
		return n
	}
	return field
}

func uniqueName(used map[string]bool, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	n := name
	for k := 1; used[n]; k++ {
		n = base + "_" + strconv.Itoa(k) + ext
	}
	used[n] = true
	return n
}

// capped fails once more than its budget was read.
type capped struct {
	r    io.Reader
	left *int64
}

func (c capped) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	*c.left -= int64(n)
	if *c.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

func gzipDecompress(ctx context.Context, in sdk.Input, it sdk.Item, p compressionParams) (map[string]sdk.BlobRef, error) {
	src, err := binary(it, orDefault(p.BinaryField, "data"))
	if err != nil {
		return nil, err
	}
	rc, err := sdk.OpenBlob(ctx, in, src)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		return nil, sdk.Permanent(fmt.Errorf("gzip: %w", err))
	}
	name := zr.Name
	if name == "" {
		name = strings.TrimSuffix(src.FileName, ".gz")
	}
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	left := maxUncompressed
	ref, err := sdk.PutBlob(ctx, in, capped{zr, &left}, sdk.BlobMeta{MimeType: mimeOf(name), FileName: name})
	if err != nil {
		return nil, decompressErr(err)
	}
	return map[string]sdk.BlobRef{orDefault(p.OutputField, "data"): ref}, nil
}

func zipDecompress(ctx context.Context, in sdk.Input, it sdk.Item, p compressionParams) (map[string]sdk.BlobRef, error) {
	src, err := binary(it, orDefault(p.BinaryField, "data"))
	if err != nil {
		return nil, err
	}
	// zip needs random access: spool the archive to a temporary file.
	f, err := os.CreateTemp("", "cocon-zip-*")
	if err != nil {
		return nil, sdk.Retryable(err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	rc, err := sdk.OpenBlob(ctx, in, src)
	if err != nil {
		return nil, err
	}
	size, err := io.Copy(f, rc)
	_ = rc.Close()
	if err != nil {
		return nil, sdk.Retryable(err)
	}
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return nil, sdk.Permanent(fmt.Errorf("zip: %w", err))
	}
	if len(zr.File) > maxZipEntries {
		return nil, sdk.Permanent(fmt.Errorf("zip: more than %d entries", maxZipEntries))
	}
	prefix := orDefault(p.OutputField, "file")
	bin := map[string]sdk.BlobRef{}
	left := maxUncompressed
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		name := path.Base(strings.ReplaceAll(zf.Name, `\`, "/"))
		r, err := zf.Open()
		if err != nil {
			return nil, sdk.Permanent(fmt.Errorf("zip: %s: %w", name, err))
		}
		ref, err := sdk.PutBlob(ctx, in, capped{r, &left}, sdk.BlobMeta{MimeType: mimeOf(name), FileName: name})
		_ = r.Close()
		if err != nil {
			return nil, decompressErr(err)
		}
		bin[prefix+"_"+strconv.Itoa(len(bin))] = ref
	}
	return bin, nil
}

// decompressErr makes corrupt or oversized data permanent.
func decompressErr(err error) error {
	if errors.Is(err, errTooLarge) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) ||
		errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, zip.ErrAlgorithm) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return sdk.Permanent(err)
	}
	return err
}

func mimeOf(name string) string {
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}
