// Package sftpnode holds the SFTP node sftp.file@1 and the sftp credential
// (ADR 0039): upload binary data, download files as binary data, list,
// delete and rename files on an SFTP server. Connections go through the
// netguard dialer and the server's host key must be pinned.
package sftpnode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

const (
	defaultMaxEntries = 1000
	maxMaxEntries     = 50_000
	dialTimeout       = 15 * time.Second
)

var operations = []string{"upload", "download", "list", "delete", "rename"}

// CredentialType is the sftp credential.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: "sftp", DisplayName: "SFTP", Fields: []sdk.CredentialField{
		{Name: "host", DisplayName: "Host", Required: true},
		{Name: "port", DisplayName: "Port (default 22)"},
		{Name: "username", DisplayName: "User name", Required: true},
		{Name: "password", DisplayName: "Password", Secret: true},
		{Name: "privateKey", DisplayName: "Private key (OpenSSH or PEM)", Secret: true},
		{Name: "passphrase", DisplayName: "Private key passphrase", Secret: true},
		{Name: "hostKey", DisplayName: "Server host key: lines of `ssh-keyscan <host>`, a public key, or a SHA256:… fingerprint", Required: true},
	}}
}

// Node is sftp.file@1.
type Node struct {
	policy netguard.Policy
}

// New returns the node; connections are checked against policy.
func New(policy netguard.Policy) *Node { return &Node{policy: policy} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "sftp.file", Version: 1, Mode: sdk.ModePerItem, DisplayName: "SFTP", Category: "action",
		Description: "Uploads the item's binary data to an SFTP server, downloads a file as binary data, lists a directory, deletes or renames files.",
		Inputs:      mainPort, Outputs: mainPort,
		// Uploads replace the file, deletes of missing files succeed and a
		// rename whose source is gone but whose target exists counts as done.
		Idempotent:  true,
		Credentials: []sdk.CredentialSlot{{Name: "sftp", Types: []string{"sftp"}, Required: true}},
		Params: json.RawMessage(`{"type":"object","required":["operation"],"properties":{
			"operation":{"enum":["upload","download","list","delete","rename"]},
			"path":{"type":"string","description":"remote path: the file (upload, download, delete, rename) or directory (list, default .); relative paths start in the user's home; upload: a path ending in / or empty takes the file name"},
			"newPath":{"type":"string","description":"rename: the new path (replaces an existing file)"},
			"pattern":{"type":"string","description":"list: only names matching this glob, e.g. *.csv"},
			"maxEntries":{"type":"integer","minimum":1,"maximum":50000,"default":1000,"description":"list: at most this many entries"},
			"createDirs":{"type":"boolean","default":false,"description":"upload, rename: create missing parent directories"},
			"binaryField":{"type":"string","default":"data","description":"upload: binary data to send; download: where to put the file"}}}`),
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
	Path        string `json:"path"`
	NewPath     string `json:"newPath"`
	Pattern     string `json:"pattern"`
	MaxEntries  int    `json:"maxEntries"`
	CreateDirs  bool   `json:"createDirs"`
	BinaryField string `json:"binaryField"`
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	if in.Count("main") == 0 {
		return nil
	}
	cred, err := in.Credential("sftp")
	if err != nil {
		return err
	}
	c, closeFn, err := n.connect(ctx, cred)
	if err != nil {
		return err
	}
	defer closeFn()
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, item sdk.Item) ([]sdk.Item, error) {
		var p params
		for name, dst := range map[string]any{"operation": &p.Operation, "path": &p.Path, "newPath": &p.NewPath, "pattern": &p.Pattern,
			"maxEntries": &p.MaxEntries, "createDirs": &p.CreateDirs, "binaryField": &p.BinaryField} {
			if err := in.ParamInto(name, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		if p.BinaryField == "" {
			p.BinaryField = "data"
		}
		switch p.Operation {
		case "upload":
			return upload(ctx, in, c, p, item)
		case "download":
			return download(ctx, in, c, p)
		case "list":
			return list(c, p)
		case "delete":
			return remove(c, p)
		case "rename":
			return rename(c, p)
		default:
			return nil, sdk.Permanent(fmt.Errorf("operation must be one of %v", operations))
		}
	})
}

// connect dials through the network guard, verifies the pinned host key,
// authenticates and starts the SFTP subsystem. Cancelling ctx closes the
// connection.
func (n *Node) connect(ctx context.Context, cred sdk.Credential) (*sftp.Client, func(), error) {
	host := strings.TrimSpace(cred.String("host"))
	port := 22
	if v := strings.TrimSpace(cred.String("port")); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return nil, nil, sdk.Permanent(fmt.Errorf("credential port %q is invalid", v))
		}
		port = p
	}
	if host == "" || cred.String("username") == "" {
		return nil, nil, sdk.Permanent(errors.New("credential host and username are required"))
	}
	hk, err := parseHostKeys(cred.String("hostKey"))
	if err != nil {
		return nil, nil, sdk.WithCode(sdk.Permanent(err), "sftp_host_key")
	}
	auth, err := authMethods(cred)
	if err != nil {
		return nil, nil, sdk.Permanent(err)
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := n.policy.Dialer(dialTimeout).DialContext(ctx, "tcp", addr)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, nil, sdk.Permanent(err)
		}
		return nil, nil, sdk.Retryable(fmt.Errorf("connect to %s: %w", addr, err))
	}
	_ = conn.SetDeadline(time.Now().Add(dialTimeout))
	sc, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{User: cred.String("username"), Auth: auth,
		HostKeyCallback: hk.callback, HostKeyAlgorithms: hk.algorithms, Timeout: dialTimeout})
	if err != nil {
		_ = conn.Close()
		var mismatch *hostKeyError
		switch {
		case errors.As(err, &mismatch):
			return nil, nil, sdk.WithCode(sdk.Permanent(mismatch), "sftp_host_key")
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, nil, sdk.WithCode(sdk.Permanent(fmt.Errorf("authentication failed for user %q", cred.String("username"))), "sftp_auth")
		default:
			return nil, nil, sdk.Retryable(fmt.Errorf("ssh handshake with %s: %w", addr, err))
		}
	}
	_ = conn.SetDeadline(time.Time{})
	client := ssh.NewClient(sc, chans, reqs)
	sc2, err := sftp.NewClient(client, sftp.UseConcurrentWrites(true))
	if err != nil {
		_ = client.Close()
		return nil, nil, sdk.Retryable(fmt.Errorf("start sftp on %s: %w", addr, err))
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-done:
		}
	}()
	return sc2, func() { close(done); _ = sc2.Close(); _ = client.Close() }, nil
}

func authMethods(cred sdk.Credential) ([]ssh.AuthMethod, error) {
	var auth []ssh.AuthMethod
	if key := strings.TrimSpace(cred.String("privateKey")); key != "" {
		var signer ssh.Signer
		var err error
		if pp := cred.String("passphrase"); pp != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(pp))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(key))
		}
		if err != nil {
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				return nil, errors.New("credential privateKey is encrypted: set passphrase")
			}
			return nil, errors.New("credential privateKey cannot be parsed (OpenSSH or PEM private key expected)")
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if pw := cred.String("password"); pw != "" {
		auth = append(auth, ssh.Password(pw), ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
			answers := make([]string, len(qs))
			for i := range qs {
				answers[i] = pw
			}
			return answers, nil
		}))
	}
	if len(auth) == 0 {
		return nil, errors.New("credential needs a password or a privateKey")
	}
	return auth, nil
}

// hostKeys are the pinned keys or fingerprints of a server.
type hostKeys struct {
	keys         []ssh.PublicKey
	fingerprints []string
	algorithms   []string // offered to the server so it presents a pinned key type
}

// hostKeyError reports a server key that is not pinned, with its
// fingerprint so the operator can check and pin it.
type hostKeyError struct{ got string }

func (e *hostKeyError) Error() string {
	return "the server's host key " + e.got + " does not match the credential's hostKey"
}

// parseHostKeys accepts, one per line, known_hosts lines (ssh-keyscan
// output), authorized_keys-style public keys and SHA256 fingerprints.
func parseHostKeys(s string) (hostKeys, error) {
	var hk hostKeys
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "SHA256:") {
			hk.fingerprints = append(hk.fingerprints, line)
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			if _, _, key, _, _, err = ssh.ParseKnownHosts([]byte(line)); err != nil {
				return hk, errors.New("credential hostKey: each line must be a public key, a known_hosts line or a SHA256:… fingerprint")
			}
		}
		hk.keys = append(hk.keys, key)
	}
	if len(hk.keys) == 0 && len(hk.fingerprints) == 0 {
		return hk, errors.New("credential hostKey is required (run ssh-keyscan <host>)")
	}
	if len(hk.fingerprints) == 0 { // with fingerprints any key type may match
		for _, k := range hk.keys {
			if k.Type() == ssh.KeyAlgoRSA {
				hk.algorithms = append(hk.algorithms, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
			}
			hk.algorithms = append(hk.algorithms, k.Type())
		}
	}
	return hk, nil
}

func (hk hostKeys) callback(_ string, _ net.Addr, key ssh.PublicKey) error {
	fp := ssh.FingerprintSHA256(key)
	if slices.Contains(hk.fingerprints, fp) {
		return nil
	}
	for _, k := range hk.keys {
		if k.Type() == key.Type() && string(k.Marshal()) == string(key.Marshal()) {
			return nil
		}
	}
	return &hostKeyError{got: key.Type() + " " + fp}
}

func upload(ctx context.Context, in sdk.Input, c *sftp.Client, p params, item sdk.Item) ([]sdk.Item, error) {
	ref, ok := item.Binary[p.BinaryField]
	if !ok {
		return nil, sdk.Permanent(fmt.Errorf("the item has no binary data %q to upload", p.BinaryField))
	}
	dst := p.Path
	if dst == "" || strings.HasSuffix(dst, "/") {
		if ref.FileName == "" {
			return nil, sdk.Permanent(errors.New("path is required (the binary data has no file name)"))
		}
		dst += path.Base(ref.FileName)
	}
	if p.CreateDirs {
		if err := c.MkdirAll(path.Dir(dst)); err != nil {
			return nil, classify(err)
		}
	}
	rc, err := sdk.OpenBlob(ctx, in, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	// Write to a hidden temporary name in the same directory, then rename,
	// so whoever polls the directory never sees a partial file.
	tmp := path.Join(path.Dir(dst), "."+path.Base(dst)+"."+randHex()+".part")
	f, err := c.Create(tmp)
	if err != nil {
		return nil, classify(err)
	}
	n, err := f.ReadFrom(rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = replace(c, tmp, dst)
	}
	if err != nil {
		_ = c.Remove(tmp)
		return nil, classify(err)
	}
	return []sdk.Item{{JSON: map[string]any{"path": dst, "size": n}}}, nil
}

func download(ctx context.Context, in sdk.Input, c *sftp.Client, p params) ([]sdk.Item, error) {
	if p.Path == "" {
		return nil, sdk.Permanent(errors.New("path is required"))
	}
	f, err := c.Open(p.Path)
	if err != nil {
		return nil, classify(err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, classify(err)
	}
	if st.IsDir() {
		return nil, sdk.Permanent(fmt.Errorf("%s is a directory", p.Path))
	}
	ref, err := sdk.PutBlob(ctx, in, f, sdk.BlobMeta{FileName: path.Base(p.Path)})
	if err != nil {
		return nil, err
	}
	return []sdk.Item{{JSON: map[string]any{"path": p.Path, "name": path.Base(p.Path), "size": ref.Size, "modTime": st.ModTime().UTC()},
		Binary: map[string]sdk.BlobRef{p.BinaryField: ref}}}, nil
}

// list emits one item per directory entry (sorted by name), up to maxEntries.
func list(c *sftp.Client, p params) ([]sdk.Item, error) {
	limit := p.MaxEntries
	if limit == 0 {
		limit = defaultMaxEntries
	}
	if limit < 1 || limit > maxMaxEntries {
		return nil, sdk.Permanent(fmt.Errorf("maxEntries must be between 1 and %d", maxMaxEntries))
	}
	if p.Pattern != "" {
		if _, err := path.Match(p.Pattern, ""); err != nil {
			return nil, sdk.Permanent(fmt.Errorf("pattern %q is invalid", p.Pattern))
		}
	}
	dir := p.Path
	if dir == "" {
		dir = "."
	}
	entries, err := c.ReadDir(dir)
	if err != nil {
		return nil, classify(err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var items []sdk.Item
	for _, e := range entries {
		if p.Pattern != "" {
			if ok, _ := path.Match(p.Pattern, e.Name()); !ok {
				continue
			}
		}
		if len(items) == limit {
			break
		}
		items = append(items, sdk.Item{JSON: map[string]any{"path": path.Join(dir, e.Name()), "name": e.Name(), "size": e.Size(),
			"modTime": e.ModTime().UTC(), "isDir": e.IsDir()}})
	}
	return items, nil
}

// remove deletes a file (or empty directory); a missing one is not an error.
func remove(c *sftp.Client, p params) ([]sdk.Item, error) {
	if p.Path == "" {
		return nil, sdk.Permanent(errors.New("path is required"))
	}
	err := c.Remove(p.Path)
	if errors.Is(err, os.ErrNotExist) {
		return []sdk.Item{{JSON: map[string]any{"path": p.Path, "deleted": false}}}, nil
	}
	if err != nil {
		return nil, classify(err)
	}
	return []sdk.Item{{JSON: map[string]any{"path": p.Path, "deleted": true}}}, nil
}

// rename moves path to newPath, replacing newPath. When path is gone but
// newPath exists the rename already happened (a repeated run).
func rename(c *sftp.Client, p params) ([]sdk.Item, error) {
	if p.Path == "" || p.NewPath == "" {
		return nil, sdk.Permanent(errors.New("path and newPath are required"))
	}
	if p.CreateDirs {
		if err := c.MkdirAll(path.Dir(p.NewPath)); err != nil {
			return nil, classify(err)
		}
	}
	if err := replace(c, p.Path, p.NewPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, serr := c.Stat(p.Path); errors.Is(serr, os.ErrNotExist) {
				if _, terr := c.Stat(p.NewPath); terr == nil {
					return []sdk.Item{{JSON: map[string]any{"path": p.Path, "newPath": p.NewPath}}}, nil
				}
			}
		}
		return nil, classify(err)
	}
	return []sdk.Item{{JSON: map[string]any{"path": p.Path, "newPath": p.NewPath}}}, nil
}

// replace renames src to dst, replacing dst: with posix-rename where the
// server supports it, otherwise by removing dst first.
func replace(c *sftp.Client, src, dst string) error {
	if _, ok := c.HasExtension("posix-rename@openssh.com"); ok {
		return c.PosixRename(src, dst)
	}
	if _, err := c.Stat(src); err != nil {
		return err
	}
	if err := c.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return c.Rename(src, dst)
}

// classify: missing files and permission errors are permanent with a code,
// other SFTP status errors permanent, connection errors retryable.
func classify(err error) error {
	var se *sftp.StatusError
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sdk.WithCode(sdk.Permanent(err), "sftp_no_such_file")
	case errors.Is(err, os.ErrPermission):
		return sdk.WithCode(sdk.Permanent(err), "sftp_permission_denied")
	case errors.As(err, &se):
		return sdk.WithCode(sdk.Permanent(err), fmt.Sprintf("sftp_status_%d", se.FxCode()))
	default:
		return sdk.Retryable(err)
	}
}

func randHex() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
