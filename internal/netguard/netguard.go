// Package netguard provides the HTTP client for all outbound requests made by
// nodes (SPEC §11, ADR 0018). It refuses connections to internal and special
// address ranges unless an installation explicitly allows them. The check runs
// on the IP actually being dialed (after DNS resolution, for every redirect),
// so DNS rebinding and redirects to internal hosts are covered.
package netguard

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrBlocked is wrapped by every refused connection.
var ErrBlocked = errors.New("netguard: destination not allowed")

// Policy configures which destinations are reachable.
type Policy struct {
	// Allowed are ranges reachable even though they are blocked by default
	// (e.g. 10.20.0.0/16 for an internal API of a self-hosted installation).
	Allowed []netip.Prefix
}

// ParseCIDRs parses a comma-separated list of CIDRs (single IPs are allowed).
func ParseCIDRs(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			a, err := netip.ParseAddr(part)
			if err != nil {
				return nil, fmt.Errorf("netguard: %q is not an IP or CIDR", part)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("netguard: %q is not a CIDR", part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// blocked lists special-purpose ranges beyond what netip's predicates cover
// (RFC 6890 and friends).
var blocked = mustPrefixes(
	"0.0.0.0/8",       // "this network"
	"100.64.0.0/10",   // carrier-grade NAT, often cluster-internal
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"240.0.0.0/4",     // reserved, incl. broadcast
	"100::/64",        // discard
	"2001:db8::/32",   // documentation
	"64:ff9b:1::/48",  // local-use NAT64
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Check reports whether ip may be dialed under p, with the reason if not.
func (p Policy) Check(ip netip.Addr) error {
	ip = ip.Unmap()
	for _, a := range p.Allowed {
		if a.Contains(ip) {
			return nil
		}
	}
	reason := ""
	switch {
	case !ip.IsValid():
		reason = "invalid address"
	case ip.IsLoopback():
		reason = "loopback"
	case ip.IsPrivate():
		reason = "private network"
	case ip.IsLinkLocalUnicast():
		reason = "link-local (includes cloud metadata endpoints)"
	case ip.IsUnspecified():
		reason = "unspecified address"
	case ip.IsMulticast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		reason = "multicast"
	default:
		for _, b := range blocked {
			if b.Contains(ip) {
				reason = "special-purpose range " + b.String()
				break
			}
		}
		if reason == "" && ip.Is6() && netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
			// NAT64: check the embedded IPv4 address.
			b := ip.As16()
			return p.Check(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		}
	}
	if reason == "" {
		return nil
	}
	return fmt.Errorf("%w: %s is %s; an administrator can allow it with COCON_HTTP_ALLOWED_CIDRS", ErrBlocked, ip, reason)
}

// Options tune the client.
type Options struct {
	DialTimeout  time.Duration // default 10s
	MaxRedirects int           // default 10; negative disables redirects
}

// Dialer returns a dialer that enforces p on the resolved IP of every
// connection. Use it for non-HTTP protocols (e.g. Postgres via pgx DialFunc).
func (p Policy) Dialer(timeout time.Duration) *net.Dialer {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrBlocked, err)
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrBlocked, err)
			}
			return p.Check(ip)
		},
	}
}

// NewClient returns an HTTP client that enforces p on every connection.
// Proxies from the environment are ignored: a proxy would hide the real
// destination from the check.
func NewClient(p Policy, o Options) *http.Client {
	if o.DialTimeout <= 0 {
		o.DialTimeout = 10 * time.Second
	}
	if o.MaxRedirects == 0 {
		o.MaxRedirects = 10
	}
	dialer := p.Dialer(o.DialTimeout)
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if o.MaxRedirects < 0 || len(via) > o.MaxRedirects {
				return http.ErrUseLastResponse
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("%w: redirect to scheme %q", ErrBlocked, req.URL.Scheme)
			}
			return nil
		},
	}
}

// IsBlocked reports whether err was caused by the policy.
func IsBlocked(err error) bool { return errors.Is(err, ErrBlocked) }
