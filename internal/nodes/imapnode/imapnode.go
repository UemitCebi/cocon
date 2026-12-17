// Package imapnode holds the IMAP node imap.read@1 and the imap credential
// (ADR 0041): it reads the messages of a mailbox that arrived after a
// cursor kept in workflow state, oldest first, with their attachments as
// binary data. With a schedule trigger, core.setState and core.dedupe it
// is the IMAP polling trigger. Connections go through the netguard dialer.
package imapnode

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset" // also registers ISO-8859-x, Windows-125x, … for bodies
	"github.com/emersion/go-message/mail"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

const (
	defaultMaxMessages = 50
	maxMaxMessages     = 500
	maxTextBytes       = 1 << 20 // per text or HTML body
	dialTimeout        = 15 * time.Second
)

// CredentialType is the imap credential.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: "imap", DisplayName: "IMAP", Fields: []sdk.CredentialField{
		{Name: "host", DisplayName: "Host", Required: true},
		{Name: "port", DisplayName: "Port (default 993, 143 for starttls or none)"},
		{Name: "tls", DisplayName: "TLS: implicit (default), starttls or none"},
		{Name: "user", DisplayName: "User", Required: true},
		{Name: "password", DisplayName: "Password (or app password)", Secret: true, Required: true},
	}}
}

// Options tune the node.
type Options struct {
	RootCAs *x509.CertPool // nil: the system's CA pool
}

// Node is imap.read@1.
type Node struct {
	policy netguard.Policy
	opts   Options
}

// New returns the node; connections are checked against policy.
func New(policy netguard.Policy, opts Options) *Node { return &Node{policy: policy, opts: opts} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "imap.read", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Read Email (IMAP)", Category: "action",
		Description: "Reads the messages of a mailbox after a cursor (oldest first, one item each, attachments as binary data) without marking them read. " +
			"Keep the items' cursor in workflow state (core.setState set) and skip repeats with core.dedupe on messageId.",
		Inputs: mainPort, Outputs: mainPort,
		Idempotent:  true, // read-only (BODY.PEEK, EXAMINE)
		Credentials: []sdk.CredentialSlot{{Name: "imap", Types: []string{"imap"}, Required: true}},
		Params: json.RawMessage(`{"type":"object","properties":{
			"mailbox":{"type":"string","default":"INBOX"},
			"cursor":{"type":["string","null"],"description":"the cursor of the last message handled (\"<uidvalidity>:<uid>\", from an item's cursor), usually {{ state.<key> }}; null, empty or from an older mailbox: start over"},
			"since":{"type":["string","null"],"description":"when starting over: only messages received on or after this date (YYYY-MM-DD or RFC 3339)"},
			"maxMessages":{"type":"integer","minimum":1,"maximum":500,"default":50,"description":"at most this many messages per run; the rest come in the next runs"},
			"attachments":{"type":"boolean","default":true,"description":"store attachments as binary data attachment0, attachment1, …"}}}`),
	}
}

type params struct {
	Mailbox     string `json:"mailbox"`
	Cursor      string `json:"cursor"`
	Since       string `json:"since"`
	MaxMessages int    `json:"maxMessages"`
	Attachments *bool  `json:"attachments"`
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	if in.Count("main") == 0 {
		return nil
	}
	cred, err := in.Credential("imap")
	if err != nil {
		return err
	}
	c, closeFn, err := n.connect(ctx, cred)
	if err != nil {
		return err
	}
	defer closeFn()
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, _ sdk.Item) ([]sdk.Item, error) {
		var p params
		for name, dst := range map[string]any{"mailbox": &p.Mailbox, "cursor": &p.Cursor, "since": &p.Since,
			"maxMessages": &p.MaxMessages, "attachments": &p.Attachments} {
			if err := in.ParamInto(name, i, dst); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		return read(ctx, in, c, p)
	})
}

// connect dials through the network guard, sets up TLS and logs in.
// Cancelling ctx closes the connection.
func (n *Node) connect(ctx context.Context, cred sdk.Credential) (*imapclient.Client, func(), error) {
	host := strings.TrimSpace(cred.String("host"))
	mode := strings.ToLower(strings.TrimSpace(cred.String("tls")))
	if mode == "" {
		mode = "implicit"
	}
	defPort := map[string]int{"implicit": 993, "starttls": 143, "none": 143}
	port, ok := defPort[mode]
	if !ok {
		return nil, nil, sdk.Permanent(fmt.Errorf("imap: tls must be implicit, starttls or none, got %q", mode))
	}
	if v := strings.TrimSpace(cred.String("port")); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return nil, nil, sdk.Permanent(fmt.Errorf("imap: credential port %q is invalid", v))
		}
		port = p
	}
	if host == "" || cred.String("user") == "" {
		return nil, nil, sdk.Permanent(errors.New("imap: credential host and user are required"))
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := n.policy.Dialer(dialTimeout).DialContext(ctx, "tcp", addr)
	if err != nil {
		if netguard.IsBlocked(err) {
			return nil, nil, sdk.Permanent(err)
		}
		return nil, nil, sdk.Retryable(fmt.Errorf("imap: connect to %s: %w", addr, err))
	}
	_ = conn.SetDeadline(time.Now().Add(dialTimeout))
	tlsCfg := &tls.Config{ServerName: host, RootCAs: n.opts.RootCAs, MinVersion: tls.VersionTLS12}
	opts := &imapclient.Options{TLSConfig: tlsCfg, WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader}}
	var c *imapclient.Client
	switch mode {
	case "implicit":
		tc := tls.Client(conn, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, nil, classify(fmt.Errorf("imap: TLS with %s: %w", addr, err))
		}
		c = imapclient.New(tc, opts)
	case "starttls":
		c, err = imapclient.NewStartTLS(conn, opts)
		if err != nil {
			_ = conn.Close()
			return nil, nil, classify(fmt.Errorf("imap: STARTTLS with %s: %w", addr, err))
		}
	default:
		c = imapclient.New(conn, opts)
	}
	if err := c.WaitGreeting(); err != nil {
		_ = c.Close()
		return nil, nil, sdk.Retryable(fmt.Errorf("imap: greeting from %s: %w", addr, err))
	}
	if err := c.Login(cred.String("user"), cred.String("password")).Wait(); err != nil {
		_ = c.Close()
		var ie *imap.Error
		if errors.As(err, &ie) {
			return nil, nil, sdk.WithCode(sdk.Permanent(fmt.Errorf("imap: login failed for %q: %s", cred.String("user"), ie.Text)), "imap_auth")
		}
		return nil, nil, sdk.Retryable(fmt.Errorf("imap: login: %w", err))
	}
	_ = conn.SetDeadline(time.Time{})
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-done:
		}
	}()
	return c, func() { close(done); _ = c.Logout().Wait(); _ = c.Close() }, nil
}

// read selects the mailbox read-only and emits the messages after the
// cursor in UID order.
func read(ctx context.Context, in sdk.Input, c *imapclient.Client, p params) ([]sdk.Item, error) {
	mailbox := p.Mailbox
	if mailbox == "" {
		mailbox = "INBOX"
	}
	limit := p.MaxMessages
	if limit == 0 {
		limit = defaultMaxMessages
	}
	if limit < 1 || limit > maxMaxMessages {
		return nil, sdk.Permanent(fmt.Errorf("maxMessages must be between 1 and %d", maxMaxMessages))
	}
	var since time.Time
	if s := strings.TrimSpace(p.Since); s != "" {
		var err error
		if since, err = time.Parse("2006-01-02", s); err != nil {
			if since, err = time.Parse(time.RFC3339, s); err != nil {
				return nil, sdk.Permanent(fmt.Errorf("since %q must be a date (YYYY-MM-DD) or an RFC 3339 time", s))
			}
		}
	}
	cv, cu, hasCursor, err := parseCursor(p.Cursor)
	if err != nil {
		return nil, sdk.Permanent(err)
	}

	sel, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return nil, classify(err)
	}
	criteria := &imap.SearchCriteria{}
	after := imap.UID(0)
	if hasCursor && cv == sel.UIDValidity {
		after = imap.UID(cu)
		criteria.UID = []imap.UIDSet{{{Start: after + 1, Stop: 0}}} // after+1:*
	} else if !since.IsZero() {
		criteria.Since = since
	}
	found, err := c.UIDSearch(criteria, nil).Wait()
	if err != nil {
		return nil, classify(err)
	}
	var uids []imap.UID
	for _, u := range found.AllUIDs() {
		if u > after { // "n:*" also matches the last message when none is newer
			uids = append(uids, u)
		}
	}
	slices.Sort(uids)
	if len(uids) > limit {
		uids = uids[:limit]
	}
	if len(uids) == 0 {
		return nil, nil
	}
	withAttachments := p.Attachments == nil || *p.Attachments

	cmd := c.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true,
		BodySection: []*imap.FetchItemBodySection{{Peek: true}}})
	defer func() { _ = cmd.Close() }()
	var items []sdk.Item
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}
		m := message{mailbox: mailbox, uidValidity: sel.UIDValidity}
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			switch it := item.(type) {
			case imapclient.FetchItemDataUID:
				m.uid = it.UID
			case imapclient.FetchItemDataFlags:
				m.flags = it.Flags
			case imapclient.FetchItemDataInternalDate:
				m.received = it.Time
			case imapclient.FetchItemDataRFC822Size:
				m.size = it.Size
			case imapclient.FetchItemDataBodySection:
				err := m.parse(ctx, in, it.Literal, withAttachments)
				_, _ = io.Copy(io.Discard, it.Literal)
				if err != nil {
					return nil, err
				}
			}
		}
		items = append(items, m.item())
	}
	if err := cmd.Close(); err != nil {
		return nil, classify(err)
	}
	slices.SortFunc(items, func(a, b sdk.Item) int { return cmp.Compare(a.JSON["uid"].(uint32), b.JSON["uid"].(uint32)) })
	return items, nil
}

// parseCursor reads "<uidvalidity>:<uid>"; empty means none.
func parseCursor(s string) (validity, uid uint32, ok bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, false, nil
	}
	v, u, found := strings.Cut(s, ":")
	vn, err1 := strconv.ParseUint(v, 10, 32)
	un, err2 := strconv.ParseUint(u, 10, 32)
	if !found || err1 != nil || err2 != nil {
		return 0, 0, false, fmt.Errorf("cursor %q must be \"<uidvalidity>:<uid>\" as an item's cursor gives it", s)
	}
	return uint32(vn), uint32(un), true, nil
}

// message collects one fetched message.
type message struct {
	mailbox     string
	uidValidity uint32
	uid         imap.UID
	flags       []imap.Flag
	received    time.Time
	size        int64
	json        map[string]any
	binary      map[string]sdk.BlobRef
}

func (m *message) item() sdk.Item {
	j := m.json
	if j == nil {
		j = map[string]any{}
	}
	flags := make([]string, len(m.flags))
	seen := false
	for i, f := range m.flags {
		flags[i] = string(f)
		seen = seen || f == imap.FlagSeen
	}
	j["uid"] = uint32(m.uid)
	j["uidValidity"] = m.uidValidity
	j["cursor"] = fmt.Sprintf("%d:%d", m.uidValidity, m.uid)
	j["mailbox"] = m.mailbox
	j["flags"] = flags
	j["seen"] = seen
	j["size"] = m.size
	j["receivedAt"] = m.received.UTC()
	if _, ok := j["date"]; !ok {
		j["date"] = m.received.UTC()
	}
	return sdk.Item{JSON: j, Binary: m.binary}
}

// parse reads headers, the first text and HTML bodies and, if wanted, the
// attachments (stored as binary data).
func (m *message) parse(ctx context.Context, in sdk.Input, r io.Reader, withAttachments bool) error {
	mr, err := mail.CreateReader(r)
	if err != nil && mr == nil {
		m.json = map[string]any{"parseError": err.Error()}
		return nil
	}
	h := mr.Header
	j := map[string]any{"text": "", "html": ""}
	if s, err := h.Subject(); err == nil {
		j["subject"] = s
	} else {
		j["subject"] = h.Get("Subject")
	}
	if id, err := h.MessageID(); err == nil && id != "" {
		j["messageId"] = id
	}
	if ids, err := h.MsgIDList("In-Reply-To"); err == nil && len(ids) > 0 {
		j["inReplyTo"] = ids[0]
	}
	if d, err := h.Date(); err == nil && !d.IsZero() {
		j["date"] = d.UTC()
	}
	from := addresses(h, "From")
	if len(from) > 0 {
		j["from"] = from[0]
	}
	j["to"] = addresses(h, "To")
	j["cc"] = addresses(h, "Cc")
	j["replyTo"] = addresses(h, "Reply-To")
	var atts []map[string]any
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			j["parseError"] = err.Error()
			break
		}
		switch ph := part.Header.(type) {
		case *mail.InlineHeader:
			ct, _, _ := ph.ContentType()
			name := ""
			if _, cp, err := ph.ContentDisposition(); err == nil {
				name = cp["filename"]
			}
			switch {
			case name == "" && ct == "text/plain" && j["text"] == "":
				j["text"] = readText(part.Body)
				continue
			case name == "" && ct == "text/html" && j["html"] == "":
				j["html"] = readText(part.Body)
				continue
			case name == "" && strings.HasPrefix(ct, "text/"):
				continue
			}
			if att, err := m.attach(ctx, in, part.Body, name, ct, len(atts), withAttachments); err != nil {
				return err
			} else if att != nil {
				atts = append(atts, att)
			}
		case *mail.AttachmentHeader:
			name, _ := ph.Filename()
			ct, _, _ := ph.ContentType()
			if att, err := m.attach(ctx, in, part.Body, name, ct, len(atts), withAttachments); err != nil {
				return err
			} else if att != nil {
				atts = append(atts, att)
			}
		}
	}
	if atts == nil {
		atts = []map[string]any{}
	}
	j["attachments"] = atts
	m.json = j
	return nil
}

// attach stores an attachment as binary data attachment<i>; without
// withAttachments it only describes it.
func (m *message) attach(ctx context.Context, in sdk.Input, body io.Reader, name, contentType string, i int, withAttachments bool) (map[string]any, error) {
	att := map[string]any{"fileName": name, "contentType": contentType}
	if !withAttachments {
		return att, nil
	}
	field := "attachment" + strconv.Itoa(i)
	ref, err := sdk.PutBlob(ctx, in, body, sdk.BlobMeta{FileName: name, MimeType: contentType})
	if err != nil {
		return nil, err
	}
	if m.binary == nil {
		m.binary = map[string]sdk.BlobRef{}
	}
	m.binary[field] = ref
	att["field"] = field
	att["size"] = ref.Size
	return att, nil
}

func readText(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, maxTextBytes))
	return strings.ToValidUTF8(string(b), "�")
}

func addresses(h mail.Header, key string) []map[string]any {
	list, err := h.AddressList(key)
	out := []map[string]any{}
	if err != nil {
		if raw := strings.TrimSpace(h.Get(key)); raw != "" {
			out = append(out, map[string]any{"name": "", "address": raw})
		}
		return out
	}
	for _, a := range list {
		out = append(out, map[string]any{"name": a.Name, "address": a.Address})
	}
	return out
}

// classify: IMAP NO/BAD answers and certificate errors are permanent,
// connection errors retryable.
func classify(err error) error {
	var ie *imap.Error
	var certErr *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	switch {
	case errors.As(err, &ie) && ie.Code == imap.ResponseCodeNonExistent:
		return sdk.WithCode(sdk.Permanent(fmt.Errorf("imap: %s", ie.Text)), "imap_no_mailbox")
	case errors.As(err, &ie):
		return sdk.WithCode(sdk.Permanent(fmt.Errorf("imap: %s", ie.Text)), "imap_error")
	case errors.As(err, &certErr), errors.As(err, &unknown), errors.As(err, &hostErr):
		return sdk.WithCode(sdk.Permanent(err), "imap_tls")
	case netguard.IsBlocked(err):
		return sdk.Permanent(err)
	default:
		return sdk.Retryable(err)
	}
}
