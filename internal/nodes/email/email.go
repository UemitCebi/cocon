// Package email holds the email.send@1 node and the smtp credential
// (ADR 0036): one message per item over SMTP, text and/or HTML, with binary
// data as attachments.
package email

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"strings"
	"time"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

const (
	maxRecipients  = 100
	maxMessageSize = 25 << 20 // what common providers accept
)

// CredentialType is the smtp credential.
func CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: "smtp", DisplayName: "SMTP", Fields: []sdk.CredentialField{
		{Name: "host", DisplayName: "Host", Required: true},
		{Name: "port", DisplayName: "Port (default 587, 465 for implicit TLS, 25 without TLS)"},
		{Name: "tls", DisplayName: "TLS: starttls (default), implicit or none"},
		{Name: "user", DisplayName: "User"},
		{Name: "password", DisplayName: "Password", Secret: true},
		{Name: "from", DisplayName: "Default sender, e.g. Reports <reports@example.com>"},
	}}
}

// Options adjust the node; zero values are for production.
type Options struct {
	RootCAs *x509.CertPool // nil: the system's CA pool
	Helo    string         // EHLO name; default cocon.local
	Now     func() time.Time
}

// Node is email.send@1.
type Node struct {
	policy netguard.Policy
	opts   Options
}

// New returns the node; connections must pass policy.
func New(policy netguard.Policy, opts Options) *Node {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Node{policy: policy, opts: opts}
}

var mainPort = []sdk.Port{{Name: "main"}}

func (*Node) Describe() sdk.Description {
	return sdk.Description{Type: "email.send", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Send Email", Category: "action",
		Description: "Sends one email per item over SMTP: text and/or HTML, binary data as attachments.",
		Inputs:      mainPort, Outputs: mainPort,
		Idempotent:  false, // a crashed run is interrupted, never sent twice
		Credentials: []sdk.CredentialSlot{{Name: "smtp", Types: []string{"smtp"}, Required: true}},
		Params: json.RawMessage(`{"type":"object","required":["to","subject"],"properties":{
			"to":{"type":["string","array"],"description":"address, comma-separated list or array"},
			"cc":{"type":["string","array"]},
			"bcc":{"type":["string","array"]},
			"from":{"type":"string","description":"sender; default: the credential's from"},
			"replyTo":{"type":["string","array"]},
			"subject":{"type":"string"},
			"text":{"type":"string","description":"plain-text body"},
			"html":{"type":"string","description":"HTML body; with text, mail clients pick one"},
			"attachments":{"type":"array","items":{"type":"string"},"description":"names of the item's binary data to attach"}}}`),
	}
}

func (n *Node) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	cred, err := in.Credential("smtp")
	if err != nil {
		return err
	}
	acct, err := accountOf(cred)
	if err != nil {
		return err
	}
	defaultFrom := cred.String("from")
	return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, i int, item sdk.Item) ([]sdk.Item, error) {
		raw := map[string]any{}
		for _, name := range []string{"to", "cc", "bcc", "from", "replyTo", "subject", "text", "html", "attachments"} {
			var v any
			if err := in.ParamInto(name, i, &v); err != nil {
				return nil, sdk.Permanent(err)
			}
			raw[name] = v
		}
		m, err := n.message(ctx, in, i, item, raw, defaultFrom)
		if err != nil {
			return nil, err
		}
		body, err := m.build()
		if err != nil {
			return nil, sdk.Permanent(err)
		}
		if len(body) > maxMessageSize {
			return nil, sdk.Permanent(fmt.Errorf("the message is larger than %d MiB", maxMessageSize>>20))
		}
		if err := send(ctx, n.policy, tlsRoots{pool: n.opts.RootCAs, helo: n.opts.Helo}, acct, m, body); err != nil {
			return nil, err
		}
		return []sdk.Item{{JSON: map[string]any{"messageId": m.messageID, "accepted": m.recipients()}}}, nil
	})
}

func (n *Node) message(ctx context.Context, in sdk.Input, i int, item sdk.Item, p map[string]any, defaultFrom string) (*message, error) {
	m := &message{date: n.opts.Now()}
	var err error
	addr := func(field string) []*mail.Address {
		if err != nil {
			return nil
		}
		var l []*mail.Address
		l, err = parseAddresses(p[field], field)
		return l
	}
	m.to, m.cc, m.bcc, m.replyTo = addr("to"), addr("cc"), addr("bcc"), addr("replyTo")
	if err != nil {
		return nil, sdk.Permanent(err)
	}
	fromStr, _ := p["from"].(string)
	from, err := parseAddresses(cmpOr(strings.TrimSpace(fromStr), defaultFrom), "from")
	switch {
	case err != nil:
		return nil, sdk.Permanent(err)
	case len(from) != 1:
		return nil, sdk.Permanent(errors.New("from: one sender is required (in the node or the credential)"))
	}
	m.from = from[0]
	switch n := len(m.recipients()); {
	case n == 0:
		return nil, sdk.Permanent(errors.New("to: at least one recipient is required"))
	case n > maxRecipients:
		return nil, sdk.Permanent(fmt.Errorf("at most %d recipients per message", maxRecipients))
	}
	m.subject, _ = p["subject"].(string)
	m.text, _ = p["text"].(string)
	m.html, _ = p["html"].(string)
	if m.text == "" && m.html == "" {
		return nil, sdk.Permanent(errors.New("text or html is required"))
	}
	if names, ok := p["attachments"].([]any); ok {
		for _, x := range names {
			name, _ := x.(string)
			ref, ok := item.Binary[name]
			if !ok {
				return nil, sdk.Permanent(fmt.Errorf("attachments: the item has no binary data %q", name))
			}
			if ref.Size > maxMessageSize {
				return nil, sdk.Permanent(fmt.Errorf("attachment %q is larger than %d MiB", name, maxMessageSize>>20))
			}
			rc, err := sdk.OpenBlob(ctx, in, ref)
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(io.LimitReader(rc, maxMessageSize+1))
			_ = rc.Close()
			if err != nil {
				return nil, sdk.Retryable(fmt.Errorf("attachment %q: %w", name, err))
			}
			m.attachments = append(m.attachments, attachment{name: cmpOr(ref.FileName, name), mimeType: ref.MimeType, data: data})
		}
	}
	domain := m.from.Address[strings.LastIndex(m.from.Address, "@")+1:]
	exec := in.Execution()
	m.messageID = messageID(fmt.Sprintf("%s/%d", exec.IdempotencyKey(), i), domain)
	return m, nil
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}
