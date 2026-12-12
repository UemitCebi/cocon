package netguard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestCheck(t *testing.T) {
	var p Policy
	blockedIPs := []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1",
		"fd00::1", "100.64.0.1", "0.0.0.0", "::", "224.0.0.1", "255.255.255.255", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "192.0.2.1", "198.18.0.1"}
	for _, s := range blockedIPs {
		if err := p.Check(netip.MustParseAddr(s)); !IsBlocked(err) {
			t.Errorf("%s allowed", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111", "64:ff9b::808:808"} {
		if err := p.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s blocked: %v", s, err)
		}
	}
	allowed, err := ParseCIDRs(" 10.20.0.0/16, 127.0.0.1 ")
	if err != nil {
		t.Fatal(err)
	}
	p = Policy{Allowed: allowed}
	for _, s := range []string{"10.20.5.5", "127.0.0.1"} {
		if err := p.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s not allowed: %v", s, err)
		}
	}
	if err := p.Check(netip.MustParseAddr("10.21.0.1")); !IsBlocked(err) {
		t.Error("10.21.0.1 allowed")
	}
	if _, err := ParseCIDRs("10.0.0.0/33"); err == nil {
		t.Error("bad CIDR accepted")
	}
}

func get(c *http.Client, url string) error {
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func TestClientBlocksLoopbackAndRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()

	// Default policy: the test server itself (127.0.0.1) is blocked, also by hostname.
	if err := get(NewClient(Policy{}, Options{}), srv.URL); !IsBlocked(err) {
		t.Fatalf("loopback reachable: %v", err)
	}
	host := "http://localhost:" + srv.URL[len("http://127.0.0.1:"):]
	if err := get(NewClient(Policy{}, Options{}), host); !IsBlocked(err) {
		t.Fatalf("localhost reachable: %v", err)
	}
	// Allowing loopback reaches the server, but its redirect to the metadata IP is refused.
	c := NewClient(Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, Options{})
	if err := get(c, srv.URL); err != nil {
		t.Fatalf("allowed loopback: %v", err)
	}
	if err := get(c, srv.URL+"/redirect"); !IsBlocked(err) {
		t.Fatalf("redirect to metadata followed: %v", err)
	}
}
