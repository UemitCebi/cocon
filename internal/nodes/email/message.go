package email

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
)

// attachment is one file of a message.
type attachment struct {
	name, mimeType string
	data           []byte
}

// message is what the node sends.
type message struct {
	from        *mail.Address
	replyTo     []*mail.Address
	to, cc, bcc []*mail.Address
	subject     string
	text, html  string
	attachments []attachment
	messageID   string
	date        time.Time
}

// recipients are the envelope recipients: To, Cc and Bcc.
func (m *message) recipients() []string {
	var out []string
	for _, l := range [][]*mail.Address{m.to, m.cc, m.bcc} {
		for _, a := range l {
			out = append(out, a.Address)
		}
	}
	return out
}

// messageID derives a stable Message-ID from the run's idempotency key, so a
// receiver can recognize a message that was sent twice.
func messageID(key, domain string) string {
	sum := sha256.Sum256([]byte(key))
	return "<" + hex.EncodeToString(sum[:16]) + "@" + domain + ">"
}

// parseAddresses reads a string ("a@x, B <b@y>") or a list of strings.
func parseAddresses(v any, field string) ([]*mail.Address, error) {
	var parts []string
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		if strings.TrimSpace(t) == "" {
			return nil, nil
		}
		parts = []string{t}
	case []any:
		for _, x := range t {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("%s: addresses must be text", field)
			}
			parts = append(parts, s)
		}
	default:
		return nil, fmt.Errorf("%s: must be an address, a comma-separated list or an array", field)
	}
	var out []*mail.Address
	for _, p := range parts {
		if strings.ContainsAny(p, "\r\n") {
			return nil, fmt.Errorf("%s: line breaks are not allowed", field)
		}
		l, err := mail.ParseAddressList(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		out = append(out, l...)
	}
	return out, nil
}

// build renders the message: text and/or HTML (multipart/alternative when
// both), attachments in multipart/mixed. Header values are encoded, so
// non-ASCII names and subjects survive.
func (m *message) build() ([]byte, error) {
	if strings.ContainsAny(m.subject, "\r\n") {
		return nil, errors.New("subject: line breaks are not allowed")
	}
	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", m.from.String())
	if len(m.to) > 0 {
		h("To", list(m.to))
	}
	if len(m.cc) > 0 {
		h("Cc", list(m.cc))
	}
	if len(m.replyTo) > 0 {
		h("Reply-To", list(m.replyTo))
	}
	h("Subject", mime.QEncoding.Encode("utf-8", m.subject))
	h("Date", m.date.Format(time.RFC1123Z))
	h("Message-ID", m.messageID)
	h("MIME-Version", "1.0")

	body, ctype, err := m.content()
	if err != nil {
		return nil, err
	}
	if len(m.attachments) == 0 {
		for k, v := range ctype {
			h(k, v[0])
		}
		b.WriteString("\r\n")
		b.Write(body)
		return b.Bytes(), nil
	}
	mw := multipart.NewWriter(&b)
	h("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": mw.Boundary()}))
	b.WriteString("\r\n")
	pw, err := mw.CreatePart(ctype)
	if err != nil {
		return nil, err
	}
	_, _ = pw.Write(body)
	for _, a := range m.attachments {
		ph := textproto.MIMEHeader{}
		ph.Set("Content-Type", cmpOr(a.mimeType, "application/octet-stream"))
		ph.Set("Content-Transfer-Encoding", "base64")
		ph.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.name}))
		w, err := mw.CreatePart(ph)
		if err != nil {
			return nil, err
		}
		writeBase64(w, a.data)
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// content renders the text/HTML part(s) with their header.
func (m *message) content() ([]byte, textproto.MIMEHeader, error) {
	part := func(ctype, s string) ([]byte, textproto.MIMEHeader) {
		var buf bytes.Buffer
		qw := quotedprintable.NewWriter(&buf)
		_, _ = qw.Write([]byte(s))
		_ = qw.Close()
		return buf.Bytes(), textproto.MIMEHeader{"Content-Type": {ctype + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}}
	}
	switch {
	case m.text != "" && m.html != "":
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for _, p := range []struct{ ctype, s string }{{"text/plain", m.text}, {"text/html", m.html}} {
			body, hdr := part(p.ctype, p.s)
			w, err := mw.CreatePart(hdr)
			if err != nil {
				return nil, nil, err
			}
			_, _ = w.Write(body)
		}
		if err := mw.Close(); err != nil {
			return nil, nil, err
		}
		return buf.Bytes(), textproto.MIMEHeader{"Content-Type": {mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": mw.Boundary()})}}, nil
	case m.html != "":
		body, hdr := part("text/html", m.html)
		return body, hdr, nil
	default:
		body, hdr := part("text/plain", m.text)
		return body, hdr, nil
	}
}

func list(as []*mail.Address) string {
	s := make([]string, len(as))
	for i, a := range as {
		s[i] = a.String()
	}
	return strings.Join(s, ", ")
}

// writeBase64 writes data in 76-character lines (RFC 2045).
func writeBase64(w io.Writer, data []byte) {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		_, _ = io.WriteString(w, enc[:76]+"\r\n")
		enc = enc[76:]
	}
	_, _ = io.WriteString(w, enc+"\r\n")
}
