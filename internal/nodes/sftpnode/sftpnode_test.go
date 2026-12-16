package sftpnode_test

import (
	"context"
	"io"
	"net/netip"
	"strings"
	"testing"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/sftpnode"
	"cocon.xebi.io/internal/nodes/sftpnode/sftptest"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}

func cred(s *sftptest.Server, extra obj) sdk.Credential {
	data := obj{"host": s.Host, "port": s.Port, "username": s.User, "password": s.Password, "hostKey": s.HostKey}
	for k, v := range extra {
		if v == nil {
			delete(data, k)
		} else {
			data[k] = v
		}
	}
	return sdk.NewCredential("c1", "sftp", data)
}

func run(t *testing.T, policy netguard.Policy, c sdk.Credential, params obj, blobs map[string][]byte, items ...sdk.Item) (*sdktest.Output, *sdktest.Input, error) {
	t.Helper()
	if len(items) == 0 {
		items = []sdk.Item{{JSON: obj{}}}
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: params, Blobs: blobs,
		Credentials: map[string]sdk.Credential{"sftp": c}}
	out, err := sdktest.Run(context.Background(), sftpnode.New(policy), in)
	return out, in, err
}

func TestSFTPNode(t *testing.T) {
	srv := sftptest.Start(t)
	c := cred(srv, nil)
	fs := srv.Client(t)
	csv := []byte("id,total\n1,10\n2,20\n")
	item := sdk.Item{JSON: obj{}, Binary: map[string]sdk.BlobRef{"data": {ID: "b1", Size: int64(len(csv)), MimeType: "text/csv", FileName: "dezember.csv"}}}
	blobs := map[string][]byte{"b1": csv}

	// upload into a directory that must be created; the name comes from the file
	out, _, err := run(t, loopback, c, obj{"operation": "upload", "path": "/inbox/", "createDirs": true}, blobs, item)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Ports["main"][0].JSON; got["path"] != "/inbox/dezember.csv" || got["size"] != int64(len(csv)) {
		t.Errorf("upload %v", got)
	}
	for _, name := range []string{"/inbox/a.csv", "/inbox/b.txt", "/inbox/c.csv"} {
		if _, _, err := run(t, loopback, c, obj{"operation": "upload", "path": name}, blobs, item); err != nil {
			t.Fatal(err)
		}
	}
	// replacing an existing file works and leaves no temporary file
	if _, _, err := run(t, loopback, c, obj{"operation": "upload", "path": "/inbox/a.csv"}, map[string][]byte{"b1": []byte("new")},
		sdk.Item{JSON: obj{}, Binary: map[string]sdk.BlobRef{"data": {ID: "b1", Size: 3}}}); err != nil {
		t.Fatal(err)
	}
	f, err := fs.Open("/inbox/a.csv")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if string(b) != "new" {
		t.Errorf("replaced file %q", b)
	}

	// list: sorted, pattern, maxEntries; no .part files left behind
	out, _, err = run(t, loopback, c, obj{"operation": "list", "path": "/inbox"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range out.Ports["main"] {
		names = append(names, it.JSON["name"].(string))
	}
	if strings.Join(names, ",") != "a.csv,b.txt,c.csv,dezember.csv" {
		t.Errorf("list %v", names)
	}
	out, _, err = run(t, loopback, c, obj{"operation": "list", "path": "/inbox", "pattern": "*.csv", "maxEntries": 2}, nil)
	if err != nil || len(out.Ports["main"]) != 2 || out.Ports["main"][1].JSON["path"] != "/inbox/c.csv" {
		t.Errorf("list pattern: %v %v", err, out)
	}

	// download with the private key instead of the password
	keyCred := cred(srv, obj{"password": nil, "privateKey": srv.ClientKey})
	out, in, err := run(t, loopback, keyCred, obj{"operation": "download", "path": "/inbox/dezember.csv", "binaryField": "file"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dl := out.Ports["main"][0]
	ref := dl.Binary["file"]
	if string(in.Blobs[ref.ID]) != string(csv) || ref.FileName != "dezember.csv" || dl.JSON["size"] != int64(len(csv)) {
		t.Errorf("download %v %+v", dl.JSON, ref)
	}

	// rename into a new directory; repeating it is a no-op
	for range 2 {
		out, _, err = run(t, loopback, c, obj{"operation": "rename", "path": "/inbox/dezember.csv", "newPath": "/done/dezember.csv", "createDirs": true}, nil)
		if err != nil || out.Ports["main"][0].JSON["newPath"] != "/done/dezember.csv" {
			t.Fatalf("rename: %v %v", err, out)
		}
	}
	if _, err := fs.Stat("/done/dezember.csv"); err != nil {
		t.Errorf("renamed file: %v", err)
	}

	// delete; a second delete reports deleted false
	for _, want := range []bool{true, false} {
		out, _, err = run(t, loopback, c, obj{"operation": "delete", "path": "/inbox/b.txt"}, nil)
		if err != nil || out.Ports["main"][0].JSON["deleted"] != want {
			t.Errorf("delete: %v %v", err, out)
		}
	}

	t.Run("errors", func(t *testing.T) {
		for name, tc := range map[string]struct {
			policy netguard.Policy
			c      sdk.Credential
			params obj
			items  []sdk.Item
			want   string
			code   string
		}{
			"missing file":     {loopback, c, obj{"operation": "download", "path": "/inbox/nope.csv"}, nil, "not exist", "sftp_no_such_file"},
			"no binary data":   {loopback, c, obj{"operation": "upload", "path": "/x"}, nil, "no binary data", ""},
			"no path":          {loopback, c, obj{"operation": "download"}, nil, "path is required", ""},
			"rename missing":   {loopback, c, obj{"operation": "rename", "path": "/nope", "newPath": "/nope2"}, nil, "not exist", "sftp_no_such_file"},
			"bad pattern":      {loopback, c, obj{"operation": "list", "pattern": "["}, nil, "pattern", ""},
			"wrong password":   {loopback, cred(srv, obj{"password": "wrong"}), obj{"operation": "list"}, nil, "authentication failed", "sftp_auth"},
			"no auth":          {loopback, cred(srv, obj{"password": nil}), obj{"operation": "list"}, nil, "password or a privateKey", ""},
			"bad key":          {loopback, cred(srv, obj{"privateKey": "nope"}), obj{"operation": "list"}, nil, "privateKey cannot be parsed", ""},
			"no host key":      {loopback, cred(srv, obj{"hostKey": nil}), obj{"operation": "list"}, nil, "hostKey is required", "sftp_host_key"},
			"host key differs": {loopback, cred(srv, obj{"hostKey": "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}), obj{"operation": "list"}, nil, srv.HostKeyFingerprint, "sftp_host_key"},
			"blocked by guard": {netguard.Policy{}, c, obj{"operation": "list"}, nil, "destination not allowed", ""},
			"bad port":         {loopback, cred(srv, obj{"port": "x"}), obj{"operation": "list"}, nil, "port", ""},
		} {
			t.Run(name, func(t *testing.T) {
				_, _, err := run(t, tc.policy, tc.c, tc.params, nil, tc.items...)
				if err == nil || !strings.Contains(err.Error(), tc.want) || sdk.IsRetryable(err) {
					t.Errorf("got %v, want permanent %q", err, tc.want)
				}
				if tc.code != "" && sdk.ErrorCode(err) != tc.code {
					t.Errorf("code %q, want %q", sdk.ErrorCode(err), tc.code)
				}
			})
		}
	})

	t.Run("host key formats", func(t *testing.T) {
		for name, hk := range map[string]string{
			"fingerprint": srv.HostKeyFingerprint,
			"known_hosts": "# ssh-keyscan\n[127.0.0.1]:" + "22 " + srv.HostKey + "\n",
			"several":     "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n" + srv.HostKey,
		} {
			if _, _, err := run(t, loopback, cred(srv, obj{"hostKey": hk}), obj{"operation": "list", "path": "/"}, nil); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

func TestValidateParams(t *testing.T) {
	n := sftpnode.New(netguard.Policy{})
	if err := n.ValidateParams(obj{"operation": "copy"}); err == nil {
		t.Error("copy accepted")
	}
	for _, op := range []any{"rename", "{{ json.op }}"} {
		if err := n.ValidateParams(obj{"operation": op}); err != nil {
			t.Error(err)
		}
	}
}
