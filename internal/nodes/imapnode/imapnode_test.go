package imapnode_test

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/imapnode"
	"cocon.xebi.io/internal/nodes/imapnode/imaptest"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}

func cred(s *imaptest.Server, extra obj) sdk.Credential {
	data := obj{"host": s.Host, "port": s.TLSPort, "user": s.User, "password": s.Password}
	for k, v := range extra {
		data[k] = v
	}
	return sdk.NewCredential("c1", "imap", data)
}

func run(t *testing.T, srv *imaptest.Server, policy netguard.Policy, c sdk.Credential, params obj) (*sdktest.Output, *sdktest.Input, error) {
	t.Helper()
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": {{JSON: obj{}}}}, Params: params,
		Credentials: map[string]sdk.Credential{"imap": c}}
	out, err := sdktest.Run(context.Background(), imapnode.New(policy, imapnode.Options{RootCAs: srv.RootCAs}), in)
	return out, in, err
}

func plain(n int) string {
	return fmt.Sprintf("From: Supplier %d <billing@supplier%d.example>\nTo: invoices@example.com\nSubject: Invoice %d\n"+
		"Message-ID: <inv-%d@supplier.example>\nDate: Mon, 14 Dec 2026 10:0%d:00 +0100\nContent-Type: text/plain; charset=utf-8\n\nPlease pay invoice %d.\n", n, n, n, n, n%10, n)
}

const withAttachment = `From: =?ISO-8859-1?Q?J=FCrgen_M=FCller?= <jm@lieferant.example>
To: invoices@example.com, Accounts <accounts@example.com>
Cc: boss@example.com
Subject: =?UTF-8?Q?Rechnung_f=C3=BCr_Dezember?=
Message-ID: <rechnung-12@lieferant.example>
Date: Tue, 15 Dec 2026 09:30:00 +0100
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="b1"

--b1
Content-Type: multipart/alternative; boundary="b2"

--b2
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

Gr=FC=DFe, anbei die Rechnung.
--b2
Content-Type: text/html; charset=utf-8

<p>Grüße, anbei die Rechnung.</p>
--b2--
--b1
Content-Type: text/csv; name="rechnung-12.csv"
Content-Disposition: attachment; filename="rechnung-12.csv"
Content-Transfer-Encoding: base64

aWQsdG90YWwKMTIsOTkuNTAK
--b1--
`

func TestReadMail(t *testing.T) {
	srv := imaptest.Start(t)
	c := cred(srv, nil)
	for n := 1; n <= 3; n++ {
		srv.Append(t, "INBOX", plain(n))
	}

	// No cursor: everything, oldest first, up to maxMessages.
	out, _, err := run(t, srv, loopback, c, obj{"maxMessages": 2, "cursor": nil})
	if err != nil {
		t.Fatal(err)
	}
	items := out.Ports["main"]
	if len(items) != 2 || items[0].JSON["subject"] != "Invoice 1" || items[1].JSON["subject"] != "Invoice 2" {
		t.Fatalf("first page %v", items)
	}
	first := items[0].JSON
	if first["messageId"] != "inv-1@supplier.example" || first["from"].(obj)["address"] != "billing@supplier1.example" ||
		!strings.Contains(first["text"].(string), "Please pay invoice 1.") || first["seen"] != false || first["mailbox"] != "INBOX" {
		t.Errorf("message %v", first)
	}
	cursor := items[1].JSON["cursor"].(string)

	// From the cursor: the rest, then nothing.
	out, _, err = run(t, srv, loopback, c, obj{"cursor": cursor})
	if err != nil || len(out.Ports["main"]) != 1 || out.Ports["main"][0].JSON["subject"] != "Invoice 3" {
		t.Fatalf("after cursor: %v %v", err, out)
	}
	cursor = out.Ports["main"][0].JSON["cursor"].(string)
	out, _, err = run(t, srv, loopback, c, obj{"cursor": cursor})
	if err != nil || len(out.Ports["main"]) != 0 {
		t.Fatalf("nothing new: %v %v", err, out.Ports["main"])
	}

	// A multipart message: decoded headers and bodies, the attachment as binary data.
	srv.Append(t, "INBOX", withAttachment)
	out, in, err := run(t, srv, loopback, c, obj{"cursor": cursor})
	if err != nil || len(out.Ports["main"]) != 1 {
		t.Fatalf("attachment run: %v %v", err, out)
	}
	m := out.Ports["main"][0]
	if m.JSON["subject"] != "Rechnung für Dezember" || m.JSON["from"].(obj)["name"] != "Jürgen Müller" ||
		!strings.Contains(m.JSON["text"].(string), "Grüße") || !strings.Contains(m.JSON["html"].(string), "<p>Grüße") ||
		len(m.JSON["to"].([]obj)) != 2 || len(m.JSON["cc"].([]obj)) != 1 {
		t.Errorf("decoded %v", m.JSON)
	}
	ref, ok := m.Binary["attachment0"]
	if !ok || ref.FileName != "rechnung-12.csv" || string(in.Blobs[ref.ID]) != "id,total\n12,99.50\n" {
		t.Errorf("attachment %+v %q", ref, in.Blobs[ref.ID])
	}
	if atts := m.JSON["attachments"].([]map[string]any); len(atts) != 1 || atts[0]["field"] != "attachment0" || atts[0]["contentType"] != "text/csv" {
		t.Errorf("attachments %v", m.JSON["attachments"])
	}
	// attachments false: described, not stored
	out, _, err = run(t, srv, loopback, c, obj{"cursor": cursor, "attachments": false})
	if err != nil || len(out.Ports["main"][0].Binary) != 0 || len(out.Ports["main"][0].JSON["attachments"].([]map[string]any)) != 1 {
		t.Errorf("without attachments: %v %v", err, out)
	}

	// Reading never marks messages as seen.
	out, _, _ = run(t, srv, loopback, c, obj{})
	for _, it := range out.Ports["main"] {
		if it.JSON["seen"] != false {
			t.Errorf("message %v was marked seen", it.JSON["uid"])
		}
	}

	// A new UIDVALIDITY (mailbox re-created): the old cursor no longer
	// applies and reading starts over.
	srv.Recreate(t, "INBOX")
	srv.Append(t, "INBOX", plain(7))
	out, _, err = run(t, srv, loopback, c, obj{"cursor": cursor})
	if err != nil || len(out.Ports["main"]) != 1 || out.Ports["main"][0].JSON["subject"] != "Invoice 7" ||
		strings.HasPrefix(out.Ports["main"][0].JSON["cursor"].(string), strings.Split(cursor, ":")[0]+":") {
		t.Errorf("after UIDVALIDITY change: %v %v", err, out)
	}
	// since applies when starting over (the test server stamps today's date).
	out, _, err = run(t, srv, loopback, c, obj{"since": "2099-01-01"})
	if err != nil || len(out.Ports["main"]) != 0 {
		t.Errorf("since in the future: %v %v", err, out)
	}

	t.Run("tls modes", func(t *testing.T) {
		for _, mode := range []string{"starttls", "none"} {
			if _, _, err := run(t, srv, loopback, cred(srv, obj{"tls": mode, "port": srv.PlainPort}), obj{}); err != nil {
				t.Errorf("%s: %v", mode, err)
			}
		}
	})

	t.Run("errors", func(t *testing.T) {
		for name, tc := range map[string]struct {
			policy netguard.Policy
			c      sdk.Credential
			params obj
			want   string
			code   string
		}{
			"wrong password":   {loopback, cred(srv, obj{"password": "wrong"}), obj{}, "login failed", "imap_auth"},
			"no mailbox":       {loopback, c, obj{"mailbox": "Archive/2026"}, "", "imap_no_mailbox"},
			"bad cursor":       {loopback, c, obj{"cursor": "abc"}, "uidvalidity", ""},
			"bad since":        {loopback, c, obj{"since": "yesterday"}, "since", ""},
			"bad tls":          {loopback, cred(srv, obj{"tls": "ssl"}), obj{}, "implicit, starttls or none", ""},
			"blocked by guard": {netguard.Policy{}, c, obj{}, "destination not allowed", ""},
		} {
			t.Run(name, func(t *testing.T) {
				_, _, err := run(t, srv, tc.policy, tc.c, tc.params)
				if err == nil || !strings.Contains(err.Error(), tc.want) || sdk.IsRetryable(err) {
					t.Errorf("got %v, want permanent %q", err, tc.want)
				}
				if tc.code != "" && sdk.ErrorCode(err) != tc.code {
					t.Errorf("code %q, want %q (%v)", sdk.ErrorCode(err), tc.code, err)
				}
			})
		}
		// A certificate the node does not trust.
		in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": {{JSON: obj{}}}}, Params: obj{}, Credentials: map[string]sdk.Credential{"imap": c}}
		_, err := sdktest.Run(context.Background(), imapnode.New(loopback, imapnode.Options{}), in)
		if sdk.ErrorCode(err) != "imap_tls" || sdk.IsRetryable(err) {
			t.Errorf("untrusted certificate: %v (%s)", err, sdk.ErrorCode(err))
		}
	})
}
