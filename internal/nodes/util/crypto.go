package util

import (
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // offered for checksums, not security
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // offered for checksums, not security
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"io"

	"github.com/google/uuid"

	"cocon.xebi.io/pkg/sdk"
)

// maxRandomBytes bounds randomBytes' length.
const maxRandomBytes = 1024

// Crypto hashes, signs (HMAC) and generates UUIDs and random bytes.
type Crypto struct{}

func (Crypto) Describe() sdk.Description {
	return sdk.Description{Type: "util.crypto", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Crypto", Category: "transform",
		Description: "Hashes or signs (HMAC) a value or binary data, generates UUIDs and random bytes.",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Credentials: []sdk.CredentialSlot{{Name: "secret", Types: []string{"hmacSecret"}}},
		Params: schema(`{"type":"object","required":["operation"],"properties":{
			"operation":{"enum":["hash","hmac","uuid","randomBytes"]},
			"algorithm":{"enum":["md5","sha1","sha256","sha512"],"default":"sha256"},
			"value":{"description":"hash, hmac: the text to hash; ignored if binaryField is set"},
			"binaryField":{"type":"string","description":"hash, hmac: hash this binary data instead of value"},
			"encoding":{"enum":["hex","base64"],"default":"hex"},
			"length":{"type":"integer","minimum":1,"maximum":1024,"default":32,"description":"randomBytes: number of bytes"},
			"field":{"type":"string","default":"hash"}},
			"additionalProperties":false}`)}
}

var hashes = map[string]func() hash.Hash{"md5": md5.New, "sha1": sha1.New, "sha256": sha256.New, "sha512": sha512.New}

func (Crypto) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var p struct {
			Operation, Algorithm, BinaryField, Encoding, Field string
			Value                                              any
			Length                                             int
		}
		for name, dst := range map[string]any{"operation": &p.Operation, "algorithm": &p.Algorithm, "binaryField": &p.BinaryField,
			"encoding": &p.Encoding, "field": &p.Field, "value": &p.Value, "length": &p.Length} {
			if err := in.ParamInto(name, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		field := orDefault(p.Field, "hash")
		var sum []byte
		switch p.Operation {
		case "uuid":
			return []sdk.Item{with(it, field, uuid.NewString())}, nil
		case "randomBytes":
			n := p.Length
			if n == 0 {
				n = 32
			}
			if n < 1 || n > maxRandomBytes {
				return nil, sdk.Permanent(fmt.Errorf("length must be 1..%d", maxRandomBytes))
			}
			sum = make([]byte, n)
			_, _ = rand.Read(sum) // never fails (crypto/rand)
		case "hash", "hmac":
			newHash, ok := hashes[orDefault(p.Algorithm, "sha256")]
			if !ok {
				return nil, sdk.Permanent(fmt.Errorf("unknown algorithm %q", p.Algorithm))
			}
			h := newHash()
			if p.Operation == "hmac" {
				cred, err := in.Credential("secret")
				if err != nil {
					return nil, sdk.Permanent(err)
				}
				h = hmac.New(newHash, []byte(cred.String("secret")))
			}
			if err := feed(ctx, in, it, p.BinaryField, p.Value, h); err != nil {
				return nil, err
			}
			sum = h.Sum(nil)
		default:
			return nil, sdk.Permanent(fmt.Errorf("unknown operation %q", p.Operation))
		}
		var enc string
		switch orDefault(p.Encoding, "hex") {
		case "hex":
			enc = hex.EncodeToString(sum)
		case "base64":
			enc = base64.StdEncoding.EncodeToString(sum)
		default:
			return nil, sdk.Permanent(fmt.Errorf("unknown encoding %q", p.Encoding))
		}
		return []sdk.Item{with(it, field, enc)}, nil
	})
}

// feed writes the binary data, or else the value as text, into h.
func feed(ctx context.Context, in sdk.Input, it sdk.Item, binaryField string, value any, h hash.Hash) error {
	if binaryField == "" {
		_, _ = io.WriteString(h, text(value))
		return nil
	}
	ref, err := binary(it, binaryField)
	if err != nil {
		return err
	}
	rc, err := sdk.OpenBlob(ctx, in, ref)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	if _, err := io.Copy(h, rc); err != nil {
		return sdk.Retryable(err)
	}
	return nil
}
