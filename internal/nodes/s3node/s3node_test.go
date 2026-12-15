package s3node_test

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/s3node"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/s3/s3test"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}

func cred(cfg s3.Config) sdk.Credential {
	return sdk.NewCredential("c1", "s3", obj{"accessKeyId": cfg.AccessKeyID, "secretAccessKey": cfg.SecretAccessKey,
		"region": cfg.Region, "endpoint": cfg.Endpoint})
}

func run(t *testing.T, policy netguard.Policy, c sdk.Credential, params obj, blobs map[string][]byte, items ...sdk.Item) (*sdktest.Output, *sdktest.Input, error) {
	t.Helper()
	if len(items) == 0 {
		items = []sdk.Item{{JSON: obj{}}}
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: params, Blobs: blobs,
		Credentials: map[string]sdk.Credential{"s3": c}}
	out, err := sdktest.Run(context.Background(), s3node.New(netguard.NewClient(policy, netguard.Options{})), in)
	return out, in, err
}

func TestS3Node(t *testing.T) {
	cfg := s3test.Start(t, "reports")
	c := cred(cfg)
	csv := []byte("id,total\n1,10\n2,20\n")

	// upload: key defaults to the file name, media type from the binary data
	item := sdk.Item{JSON: obj{}, Binary: map[string]sdk.BlobRef{"data": {ID: "b1", Size: int64(len(csv)), MimeType: "text/csv", FileName: "dezember.csv"}}}
	out, _, err := run(t, loopback, c, obj{"operation": "upload", "bucket": "reports"}, map[string][]byte{"b1": csv}, item)
	if err != nil {
		t.Fatal(err)
	}
	got := out.Ports["main"][0].JSON
	if got["key"] != "dezember.csv" || got["size"] != int64(len(csv)) || got["etag"] == "" {
		t.Errorf("upload %v", got)
	}

	// upload to an explicit key with a nested prefix
	for i := range 3 {
		if _, _, err := run(t, loopback, c, obj{"operation": "upload", "bucket": "reports", "key": fmt.Sprintf("2026/12/r%d.csv", i)},
			map[string][]byte{"b1": csv}, item); err != nil {
			t.Fatal(err)
		}
	}

	// download: binary data under binaryField, file name from the key
	out, in, err := run(t, loopback, c, obj{"operation": "download", "bucket": "reports", "key": "2026/12/r1.csv", "binaryField": "file"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dl := out.Ports["main"][0]
	ref := dl.Binary["file"]
	if string(in.Blobs[ref.ID]) != string(csv) || ref.FileName != "r1.csv" || ref.MimeType != "text/csv" || dl.JSON["size"] != int64(len(csv)) {
		t.Errorf("download %v %+v", dl.JSON, ref)
	}

	// list: prefix and maxKeys; paging is the client's (tested there)
	out, _, err = run(t, loopback, c, obj{"operation": "list", "bucket": "reports", "prefix": "2026/"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(out.Ports["main"]); n != 3 || out.Ports["main"][0].JSON["key"] != "2026/12/r0.csv" {
		t.Errorf("list %v", out.Ports["main"])
	}
	out, _, err = run(t, loopback, c, obj{"operation": "list", "bucket": "reports", "maxKeys": 2}, nil)
	if err != nil || len(out.Ports["main"]) != 2 {
		t.Errorf("list maxKeys=2: %v %v", err, out)
	}

	// delete, then download is a permanent not-found
	if _, _, err := run(t, loopback, c, obj{"operation": "delete", "bucket": "reports", "key": "dezember.csv"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(t, loopback, c, obj{"operation": "delete", "bucket": "reports", "key": "dezember.csv"}, nil); err != nil {
		t.Errorf("deleting a missing key: %v", err) // S3 semantics: succeeds
	}
	_, _, err = run(t, loopback, c, obj{"operation": "download", "bucket": "reports", "key": "dezember.csv"}, nil)
	if !s3.IsNotFound(err) || sdk.IsRetryable(err) {
		t.Errorf("download after delete: %v", err)
	}

	t.Run("errors", func(t *testing.T) {
		for name, tc := range map[string]struct {
			policy netguard.Policy
			c      sdk.Credential
			params obj
			items  []sdk.Item
			want   string
		}{
			"no binary data":   {loopback, c, obj{"operation": "upload", "bucket": "reports", "key": "x"}, nil, "no binary data"},
			"no key":           {loopback, c, obj{"operation": "download", "bucket": "reports"}, nil, "key is required"},
			"wrong secret":     {loopback, cred(s3.Config{AccessKeyID: cfg.AccessKeyID, SecretAccessKey: "wrong", Endpoint: cfg.Endpoint}), obj{"operation": "list", "bucket": "reports"}, nil, "SignatureDoesNotMatch"},
			"no such bucket":   {loopback, c, obj{"operation": "list", "bucket": "missing"}, nil, "NoSuchBucket"},
			"blocked by guard": {netguard.Policy{}, c, obj{"operation": "list", "bucket": "reports"}, nil, "destination not allowed"},
		} {
			t.Run(name, func(t *testing.T) {
				_, _, err := run(t, tc.policy, tc.c, tc.params, nil, tc.items...)
				if err == nil || !strings.Contains(err.Error(), tc.want) || sdk.IsRetryable(err) {
					t.Errorf("got %v, want permanent %q", err, tc.want)
				}
			})
		}
	})
}

func TestValidateParams(t *testing.T) {
	n := s3node.New(nil)
	if err := n.ValidateParams(obj{"operation": "copy"}); err == nil {
		t.Error("copy accepted")
	}
	for _, op := range []any{"upload", "{{ json.op }}"} {
		if err := n.ValidateParams(obj{"operation": op}); err != nil {
			t.Error(err)
		}
	}
}
