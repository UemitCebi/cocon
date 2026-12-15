package email_test

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/netip"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/email"
	"cocon.xebi.io/internal/nodes/email/emailtest"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}

func smtpCred(f *emailtest.Server, extra obj) sdk.Credential {
	host, port, _ := net.SplitHostPort(f.Addr)
	d := obj{"host": host, "port": port, "user": "reports", "password": "pa:ss", "from": "Reports <reports@example.com>"}
	for k, v := range extra {
		d[k] = v
	}
	return sdk.NewCredential("c1", "smtp", d)
}

func send(t *testing.T, f *emailtest.Server, cred sdk.Credential, params obj, policy netguard.Policy, blobs map[string][]byte, items ...sdk.Item) (*sdktest.Output, error) {
	t.Helper()
	if len(items) == 0 {
		items = []sdk.Item{{JSON: obj{}}}
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: params, Blobs: blobs,
		Info: sdk.ExecutionInfo{ExecutionID: "e1", NodeID: "mail"}, Credentials: map[string]sdk.Credential{"smtp": cred}}
	var roots = f.Roots
	node := email.New(policy, email.Options{RootCAs: roots, Now: func() time.Time { return time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC) }})
	return sdktest.Run(context.Background(), node, in)
}

func TestSendEmail(t *testing.T) {
	t.Run("STARTTLS, PLAIN, text and HTML, Bcc, attachment", func(t *testing.T) {
		f := emailtest.NewServer(t, nil)
		blobs := map[string][]byte{"b1": []byte("id,total\n1,10\n")}
		item := sdk.Item{JSON: obj{}, Binary: map[string]sdk.BlobRef{"report": {ID: "b1", Size: 14, MimeType: "text/csv", FileName: "dezember.csv"}}}
		out, err := send(t, f, smtpCred(f, nil), obj{
			"to": "Jürgen Müller <juergen@example.com>, ops@example.com", "bcc": []any{"audit@example.com"},
			"subject": "Bericht für Dezember", "text": "Hallo,\nanbei der Bericht.", "html": "<p>Hallo, anbei der Bericht.</p>",
			"attachments": []any{"report"},
		}, loopback, blobs, item)
		if err != nil {
			t.Fatal(err)
		}
		got := f.Messages()
		if len(got) != 1 {
			t.Fatalf("%d messages", len(got))
		}
		r := got[0]
		if !r.TLS || r.Auth != "PLAIN" || r.User != "reports:pa:ss" || r.From != "reports@example.com" {
			t.Errorf("session %+v", r)
		}
		if strings.Join(r.Rcpt, ",") != "juergen@example.com,ops@example.com,audit@example.com" {
			t.Errorf("recipients %v", r.Rcpt)
		}
		msg, err := mail.ReadMessage(strings.NewReader(r.Data + "\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		to, _ := msg.Header.AddressList("To")
		if subject != "Bericht für Dezember" || len(to) != 2 || to[0].Name != "Jürgen Müller" || msg.Header.Get("Bcc") != "" {
			t.Errorf("headers %v", msg.Header)
		}
		mid := msg.Header.Get("Message-ID")
		if !strings.HasSuffix(mid, "@example.com>") || out.Ports["main"][0].JSON["messageId"] != mid {
			t.Errorf("message id %q, output %v", mid, out.Ports["main"][0].JSON)
		}
		// multipart/mixed: alternative (text, html) + the CSV.
		_, ps, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
		mr := multipart.NewReader(msg.Body, ps["boundary"])
		var types []string
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
			types = append(types, ct)
			if ct == "text/csv" {
				raw, _ := io.ReadAll(p)
				if data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(raw), "\r\n", "")); err != nil || string(data) != "id,total\n1,10\n" {
					t.Errorf("attachment %q %v", data, err)
				}
				if _, dps, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition")); dps["filename"] != "dezember.csv" {
					t.Errorf("attachment disposition %q", p.Header.Get("Content-Disposition"))
				}
			}
		}
		if strings.Join(types, ",") != "multipart/alternative,text/csv" {
			t.Errorf("parts %v", types)
		}
		// The same run and item give the same Message-ID (receivers can spot a repeat).
		if _, err := send(t, f, smtpCred(f, nil), obj{"to": "a@example.com", "subject": "s", "text": "t"}, loopback, nil); err != nil {
			t.Fatal(err)
		}
		if again := f.Messages()[1]; !strings.Contains(again.Data, mid) {
			t.Error("message id not stable for the same run and item")
		}
	})

	t.Run("implicit TLS and LOGIN", func(t *testing.T) {
		f := emailtest.NewServer(t, func(f *emailtest.Server) { f.Implicit, f.Mechs = true, "LOGIN XOAUTH2" })
		if _, err := send(t, f, smtpCred(f, obj{"tls": "implicit"}), obj{"to": "a@example.com", "subject": "s", "text": "t"}, loopback, nil); err != nil {
			t.Fatal(err)
		}
		if r := f.Messages()[0]; !r.TLS || r.Auth != "LOGIN" || r.User != "reports:pa:ss" {
			t.Errorf("session %+v", r)
		}
	})

	t.Run("no TLS to a local relay, without login", func(t *testing.T) {
		f := emailtest.NewServer(t, func(f *emailtest.Server) { f.NoTLS = true })
		cred := smtpCred(f, obj{"tls": "none", "user": "", "password": ""})
		if _, err := send(t, f, cred, obj{"to": "a@example.com", "from": "app@example.com", "subject": "s", "html": "<b>t</b>"}, loopback, nil); err != nil {
			t.Fatal(err)
		}
		if r := f.Messages()[0]; r.TLS || r.Auth != "" || !strings.Contains(r.Data, "text/html") {
			t.Errorf("session %+v", r)
		}
	})

	t.Run("errors", func(t *testing.T) {
		base := obj{"to": "a@example.com", "subject": "s", "text": "t"}
		for name, tc := range map[string]struct {
			configure func(*emailtest.Server)
			cred      obj
			params    obj
			policy    *netguard.Policy
			retryable bool
			want      string
		}{
			"unknown recipient":  {func(f *emailtest.Server) { f.RcptCode["a@example.com"] = 550 }, nil, nil, nil, false, "recipient a@example.com: 550"},
			"mailbox busy":       {func(f *emailtest.Server) { f.RcptCode["a@example.com"] = 450 }, nil, nil, nil, true, "450"},
			"greylisted message": {func(f *emailtest.Server) { f.DataCode = 451 }, nil, nil, nil, true, "message: 451"},
			"dropped after data": {func(f *emailtest.Server) { f.Drop = true }, nil, nil, nil, false, "may have been delivered"},
			"no STARTTLS":        {func(f *emailtest.Server) { f.NoTLS = true }, nil, nil, nil, false, "does not offer STARTTLS"},
			"no usable auth":     {func(f *emailtest.Server) { f.Mechs = "XOAUTH2" }, nil, nil, nil, false, "no PLAIN or LOGIN"},
			"blocked network":    {nil, nil, nil, &netguard.Policy{}, false, "not allowed"},
			"header injection":   {nil, nil, obj{"to": "a@example.com", "subject": "hi\r\nBcc: x@evil.example", "text": "t"}, nil, false, "line breaks"},
			"no body":            {nil, nil, obj{"to": "a@example.com", "subject": "s"}, nil, false, "text or html"},
			"no sender":          {nil, obj{"from": ""}, nil, nil, false, "one sender is required"},
			"bad address":        {nil, nil, obj{"to": "not an address", "subject": "s", "text": "t"}, nil, false, "to:"},
			"bad tls mode":       {nil, obj{"tls": "ssl"}, nil, nil, false, "starttls, implicit or none"},
			"missing attachment": {nil, nil, obj{"to": "a@example.com", "subject": "s", "text": "t", "attachments": []any{"pdf"}}, nil, false, `no binary data "pdf"`},
		} {
			f := emailtest.NewServer(t, tc.configure)
			params := tc.params
			if params == nil {
				params = base
			}
			policy := loopback
			if tc.policy != nil {
				policy = *tc.policy
			}
			_, err := send(t, f, smtpCred(f, tc.cred), params, policy, nil)
			if err == nil || sdk.IsRetryable(err) != tc.retryable || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "pa:ss") {
				t.Errorf("%s: %v", name, err)
			}
			if name != "dropped after data" && len(f.Messages()) != 0 {
				t.Errorf("%s: a message was accepted", name)
			}
		}
	})

	t.Run("an untrusted certificate fails", func(t *testing.T) {
		f := emailtest.NewServer(t, nil)
		in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": {{JSON: obj{}}}}, Params: obj{"to": "a@example.com", "subject": "s", "text": "t"},
			Credentials: map[string]sdk.Credential{"smtp": smtpCred(f, nil)}}
		_, err := sdktest.Run(context.Background(), email.New(loopback, email.Options{}), in)
		if err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "STARTTLS") {
			t.Errorf("untrusted: %v", err)
		}
	})
}
