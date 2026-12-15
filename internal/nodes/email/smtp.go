package email

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

const (
	dialTimeout    = 15 * time.Second
	sessionTimeout = 2 * time.Minute
)

// account is an smtp credential.
type account struct {
	host, user, password, tlsMode string
	port                          int
}

func accountOf(c sdk.Credential) (account, error) {
	a := account{host: strings.TrimSpace(c.String("host")), user: c.String("user"), password: c.String("password"),
		tlsMode: strings.ToLower(cmpOr(strings.TrimSpace(c.String("tls")), "starttls"))}
	if a.host == "" {
		return a, sdk.Permanent(errors.New("smtp: host is required"))
	}
	def := map[string]int{"starttls": 587, "implicit": 465, "none": 25}
	p, ok := def[a.tlsMode]
	if !ok {
		return a, sdk.Permanent(fmt.Errorf("smtp: tls must be starttls, implicit or none, got %q", a.tlsMode))
	}
	a.port = p
	if s := strings.TrimSpace(c.String("port")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 65535 {
			return a, sdk.Permanent(fmt.Errorf("smtp: invalid port %q", s))
		}
		a.port = n
	}
	return a, nil
}

// send delivers one message. Errors before the server accepted the data are
// classified by reply code (4xx retryable, 5xx permanent); a failure after
// the data was sent is permanent, because the message may have gone out and
// a retry could send it twice.
func send(ctx context.Context, policy netguard.Policy, roots tlsRoots, a account, m *message, raw []byte) error {
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	addr := net.JoinHostPort(a.host, strconv.Itoa(a.port))
	conn, err := policy.Dialer(dialTimeout).DialContext(ctx, "tcp", addr)
	if err != nil {
		if netguard.IsBlocked(err) {
			return sdk.Permanent(err)
		}
		return sdk.Retryable(fmt.Errorf("smtp: connect %s: %w", addr, err))
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	tlsCfg := &tls.Config{ServerName: a.host, RootCAs: roots.pool, MinVersion: tls.VersionTLS12}
	if a.tlsMode == "implicit" {
		tc := tls.Client(conn, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return sdk.Permanent(fmt.Errorf("smtp: TLS: %w", err))
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, a.host)
	if err != nil {
		return classify("greeting", err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Hello(cmpOr(roots.helo, "cocon.local")); err != nil {
		return classify("EHLO", err)
	}
	if a.tlsMode == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return sdk.Permanent(errors.New("smtp: the server does not offer STARTTLS; set tls to implicit or none"))
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return sdk.Permanent(fmt.Errorf("smtp: STARTTLS: %w", err))
		}
	}
	if a.user != "" {
		_, mechs := c.Extension("AUTH")
		var auth smtp.Auth
		switch {
		case hasMech(mechs, "PLAIN"):
			auth = plainAuth{user: a.user, password: a.password}
		case hasMech(mechs, "LOGIN"):
			auth = loginAuth{user: a.user, password: a.password}
		default:
			return sdk.Permanent(fmt.Errorf("smtp: the server offers no PLAIN or LOGIN authentication (%q)", mechs))
		}
		if a.tlsMode == "none" && !isLoopback(a.host) {
			return sdk.Permanent(errors.New("smtp: refusing to send the password without TLS"))
		}
		if err := c.Auth(auth); err != nil {
			return classify("authentication", err)
		}
	}
	if err := c.Mail(m.from.Address); err != nil {
		return classify("MAIL FROM", err)
	}
	for _, r := range m.recipients() {
		if err := c.Rcpt(r); err != nil {
			return classify("recipient "+r, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return classify("DATA", err)
	}
	if _, err := w.Write(raw); err != nil {
		return sdk.Permanent(fmt.Errorf("smtp: sending the message failed part-way; it was probably not delivered, check before retrying: %w", err))
	}
	if err := w.Close(); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) {
			return classify("message", err)
		}
		return sdk.Permanent(fmt.Errorf("smtp: no answer after sending the message; it may have been delivered, so it is not retried: %w", err))
	}
	_ = c.Quit()
	return nil
}

// tlsRoots are connection options: the CA pool (nil: the system's) and the
// name sent in EHLO.
type tlsRoots struct {
	pool *x509.CertPool
	helo string
}

// classify maps SMTP replies: 4xx retryable, 5xx permanent; network errors
// before the data are retryable.
func classify(step string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		e := fmt.Errorf("smtp: %s: %d %s", step, te.Code, te.Msg)
		if te.Code >= 400 && te.Code < 500 {
			return sdk.Retryable(e)
		}
		return sdk.Permanent(e)
	}
	return sdk.Retryable(fmt.Errorf("smtp: %s: %w", step, err))
}

func hasMech(mechs, want string) bool {
	for m := range strings.FieldsSeq(strings.ToUpper(mechs)) {
		if m == want {
			return true
		}
	}
	return false
}

// plainAuth is AUTH PLAIN (RFC 4616). Unlike smtp.PlainAuth it does not
// check TLS itself; send refuses passwords without TLS beforehand.
type plainAuth struct{ user, password string }

func (a plainAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.password), nil
}
func (a plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

// loginAuth is AUTH LOGIN, which Microsoft 365 and others offer instead of
// PLAIN.
type loginAuth struct{ user, password string }

func (a loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) { return "LOGIN", nil, nil }
func (a loginAuth) Next(challenge []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(challenge))) {
	case "username:", "user name:":
		return []byte(a.user), nil
	case "password:":
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected server challenge %q", challenge)
	}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
