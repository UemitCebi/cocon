// Package emailtest is a minimal SMTP server for tests of email nodes.
package emailtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

// Server is a minimal SMTP server: EHLO, STARTTLS or implicit TLS, AUTH
// PLAIN/LOGIN, MAIL, RCPT, DATA, QUIT.
type Server struct {
	Addr     string         // host:port
	Roots    *x509.CertPool // trusts the server's self-signed certificate
	Implicit bool           // TLS from the first byte
	NoTLS    bool           // never offers STARTTLS
	Mechs    string         // AUTH mechanisms offered after TLS
	RcptCode map[string]int // reply code per recipient address, 0: accepted
	DataCode int            // reply after the message; 0: 250
	Drop     bool           // close the connection instead of answering the message

	mu       sync.Mutex
	messages []Message
}

// Message is a message the server accepted, with its session.
type Message struct {
	From       string   // MAIL FROM
	User, Auth string   // "user:password" and the mechanism, if any
	TLS        bool     // the session was encrypted
	Rcpt       []string // accepted recipients
	Data       string   // the message as sent, CRLF line ends
}

// NewServer starts a server on 127.0.0.1 until the test ends.
func NewServer(t testing.TB, configure func(*Server)) *Server {
	t.Helper()
	cert, roots := selfSigned(t)
	f := &Server{Roots: roots, Mechs: "PLAIN LOGIN", RcptCode: map[string]int{}}
	if configure != nil {
		configure(f)
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f.Addr = ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c, cfg)
		}
	}()
	return f
}

// Messages returns the accepted messages so far.
func (f *Server) Messages() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Message(nil), f.messages...)
}

func (f *Server) serve(c net.Conn, cfg *tls.Config) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	var r Message
	if f.Implicit {
		c = tls.Server(c, cfg)
		r.TLS = true
	}
	tp := textproto.NewConn(c)
	reply := func(s string) { _ = tp.PrintfLine("%s", s) }
	reply("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.Fields(line + " x")[0])
		switch cmd {
		case "EHLO":
			ext := []string{"250-fake"}
			if !r.TLS && !f.NoTLS {
				ext = append(ext, "250-STARTTLS")
			}
			if r.TLS || f.NoTLS {
				ext = append(ext, "250-AUTH "+f.Mechs)
			}
			ext = append(ext, "250 8BITMIME")
			for _, e := range ext {
				reply(e)
			}
		case "STARTTLS":
			reply("220 go ahead")
			c = tls.Server(c, cfg)
			tp = textproto.NewConn(c)
			r.TLS = true
		case "AUTH":
			parts := strings.Fields(line)
			if strings.EqualFold(parts[1], "PLAIN") {
				b, _ := base64.StdEncoding.DecodeString(parts[2])
				fs := strings.Split(string(b), "\x00")
				r.User, r.Auth = fs[1]+":"+fs[2], "PLAIN"
			} else {
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u, _ := tp.ReadLine()
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				p, _ := tp.ReadLine()
				ub, _ := base64.StdEncoding.DecodeString(u)
				pb, _ := base64.StdEncoding.DecodeString(p)
				r.User, r.Auth = string(ub)+":"+string(pb), "LOGIN"
			}
			reply("235 ok")
		case "MAIL":
			r.From = between(line)
			reply("250 ok")
		case "RCPT":
			to := between(line)
			if code := f.RcptCode[to]; code != 0 {
				reply(itoa(code) + " no such user")
				continue
			}
			r.Rcpt = append(r.Rcpt, to)
			reply("250 ok")
		case "DATA":
			reply("354 send it")
			lines, _ := tp.ReadDotLines()
			r.Data = strings.Join(lines, "\r\n")
			if f.Drop {
				return
			}
			if f.DataCode != 0 {
				reply(itoa(f.DataCode) + " rejected")
				continue
			}
			f.mu.Lock()
			f.messages = append(f.messages, r)
			f.mu.Unlock()
			reply("250 queued")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("250 ok")
		}
	}
}

func between(line string) string {
	i, j := strings.Index(line, "<"), strings.Index(line, ">")
	if i < 0 || j < i {
		return ""
	}
	return line[i+1 : j]
}

func itoa(n int) string { return big.NewInt(int64(n)).String() }

func selfSigned(t testing.TB) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
