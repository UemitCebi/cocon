// Package imaptest runs an in-process IMAP server (go-imap's in-memory
// backend) for tests of IMAP code: one listener with implicit TLS and one
// plain listener that offers STARTTLS, with a certificate for 127.0.0.1.
package imaptest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// Server describes a running server.
type Server struct {
	Host      string // 127.0.0.1
	TLSPort   int    // implicit TLS
	PlainPort int    // plain, STARTTLS offered
	User      string
	Password  string
	// RootCAs trusts the server's certificate.
	RootCAs *x509.CertPool
	user    *imapmemserver.User
}

// Start runs the server until the test ends; INBOX exists.
func Start(t *testing.T) *Server {
	t.Helper()
	cert, pool := certificate(t)
	s := &Server{Host: "127.0.0.1", User: "invoices@example.com", Password: "imap-secret", RootCAs: pool}
	mem := imapmemserver.New()
	s.user = imapmemserver.NewUser(s.User, s.Password)
	if err := s.user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(s.user)
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig:    tlsCfg,
		InsecureAuth: true, // the plain listener allows LOGIN without TLS (tls "none")
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}},
		Logger:       log.New(io.Discard, "", 0),
	})
	lc := net.ListenConfig{}
	plain, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.PlainPort = plain.Addr().(*net.TCPAddr).Port
	s.TLSPort = raw.Addr().(*net.TCPAddr).Port
	go func() { _ = srv.Serve(plain) }()
	go func() { _ = srv.Serve(tls.NewListener(raw, tlsCfg)) }()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}

// Append adds a raw RFC 5322 message (LF line endings are converted) to a
// mailbox and returns its UID.
func (s *Server) Append(t *testing.T, mailbox, raw string) imap.UID {
	t.Helper()
	raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\n", "\r\n")
	data, err := s.user.Append(mailbox, literal{strings.NewReader(raw), int64(len(raw))}, &imap.AppendOptions{Time: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return data.UID
}

// Recreate deletes and re-creates a mailbox, which gives it a new
// UIDVALIDITY and empties it.
func (s *Server) Recreate(t *testing.T, mailbox string) {
	t.Helper()
	if err := s.user.Delete(mailbox); err != nil {
		t.Fatal(err)
	}
	if err := s.user.Create(mailbox, nil); err != nil {
		t.Fatal(err)
	}
}

type literal struct {
	io.Reader
	n int64
}

func (l literal) Size() int64 { return l.n }

func certificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "imaptest"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
