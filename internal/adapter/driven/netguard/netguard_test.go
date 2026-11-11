package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func prefixes(t *testing.T, values ...string) []netip.Prefix {
	t.Helper()
	var parsed []netip.Prefix
	for _, value := range values {
		parsed = append(parsed, netip.MustParsePrefix(value))
	}
	return parsed
}

func TestCheckJudgesTheNormalizedAddress(t *testing.T) {
	// A listing as wide as the whole address space opens neither the
	// always-refused ranges nor, in production, loopback.
	everything := prefixes(t, "0.0.0.0/0", "::/0")
	cases := []struct {
		address string
		// allowed by an empty development policy, a development policy that
		// lists everything, and a production policy that lists everything
		empty, listed, production bool
	}{
		{"169.254.169.254", false, false, false},
		{"fe80::1", false, false, false},
		{"fe80::1%eth0", false, false, false},
		{"::ffff:169.254.169.254", false, false, false},
		{"64:ff9b::a9fe:a9fe", false, false, false},
		{"2002:a9fe:a9fe::1", false, false, false},
		{"::a9fe:a9fe", false, false, false},
		{"64:ff9b:1::a9fe:a9fe", false, false, false},
		{"::7f00:1", false, true, false},
		{"2002:7f00:1::", false, true, false},
		{"2002:a01:203::", false, true, true},
		{"2002:cb00:710a::", true, true, true},
		{"0.0.0.0", false, false, false},
		{"0.1.2.3", false, false, false},
		{"::", false, false, false},
		{"255.255.255.255", false, false, false},
		{"224.0.0.1", false, false, false},
		{"ff02::1", false, false, false},
		{"127.0.0.1", false, true, false},
		{"::1", false, true, false},
		{"::ffff:127.0.0.1", false, true, false},
		{"10.1.2.3", false, true, true},
		{"::ffff:10.1.2.3", false, true, true},
		{"64:ff9b::a01:203", false, true, true},
		{"172.16.0.1", false, true, true},
		{"172.31.255.255", false, true, true},
		{"192.168.1.1", false, true, true},
		{"100.64.0.1", false, true, true},
		{"fd00::10", false, true, true},
		{"203.0.113.10", true, true, true},
		{"172.32.0.1", true, true, true},
		{"2001:db8::1", true, true, true},
	}
	policies := map[string]Policy{
		"empty":      {},
		"listed":     {Allowed: everything},
		"production": {Production: true, Allowed: everything},
	}
	for _, c := range cases {
		addr := netip.MustParseAddr(c.address)
		for name, policy := range policies {
			want := map[string]bool{"empty": c.empty, "listed": c.listed, "production": c.production}[name]
			err := policy.Check(addr)
			if want && err != nil {
				t.Errorf("%s policy refuses %s: %v", name, c.address, err)
			}
			if !want && !errors.Is(err, ErrAddressRefused) {
				t.Errorf("%s policy allows %s", name, c.address)
			}
		}
	}
	if err := (Policy{}).Check(netip.Addr{}); !errors.Is(err, ErrAddressRefused) {
		t.Fatal("an invalid address was allowed")
	}
}

func TestListingOpensOnlyTheListedNetwork(t *testing.T) {
	policy := Policy{Allowed: prefixes(t, "10.20.0.0/16", "127.0.0.1/32")}
	for address, allowed := range map[string]bool{"10.20.3.4": true, "10.21.0.1": false, "127.0.0.1": true, "127.0.0.2": false, "192.168.0.1": false} {
		if err := policy.Check(netip.MustParseAddr(address)); (err == nil) != allowed {
			t.Errorf("%s allowed=%t, want %t", address, err == nil, allowed)
		}
	}
}

func listen(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

// The dialer judges the address it connects to, so a host name is judged by
// what it resolves to.
func TestDialerChecksEveryConnection(t *testing.T) {
	address := listen(t)
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	development := Policy{Allowed: prefixes(t, "127.0.0.0/8", "::1/128")}
	conn, err := development.Dialer(time.Second).DialContext(ctx, "tcp", "localhost:"+port)
	if err != nil {
		t.Fatalf("listed loopback outside production: %v", err)
	}
	_ = conn.Close()
	for name, policy := range map[string]Policy{
		"unlisted loopback":      {},
		"loopback in production": {Production: true, Allowed: development.Allowed},
	} {
		if _, err := policy.Dialer(time.Second).DialContext(ctx, "tcp", "localhost:"+port); !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s: dial = %v, want ErrAddressRefused", name, err)
		}
	}
	// The refusal happens before any packet is sent.
	if _, err := development.Dialer(time.Second).DialContext(ctx, "tcp", "169.254.169.254:80"); !errors.Is(err, ErrAddressRefused) {
		t.Fatalf("metadata endpoint: dial = %v, want ErrAddressRefused", err)
	}
}

func TestHTTPClientIgnoresProxiesAndGuardsRedirects(t *testing.T) {
	var reached int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	loop := httptest.NewServer(nil)
	loop.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loop.URL, http.StatusFound)
	})
	t.Cleanup(loop.Close)

	// A proxy from the environment would be dialed instead of the endpoint;
	// this one does not exist, so using it fails the request.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	client := Policy{Allowed: prefixes(t, "127.0.0.0/8")}.HTTPClient(time.Second)
	response, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("direct request: %v", err)
	}
	_ = response.Body.Close()
	if reached != 1 {
		t.Fatalf("target reached %d times, want once and directly", reached)
	}

	if _, err := client.Get(redirect.URL + "?to=http://169.254.169.254/latest/meta-data/"); !errors.Is(err, ErrAddressRefused) {
		t.Fatalf("redirect to the metadata endpoint = %v, want ErrAddressRefused", err)
	}
	if _, err := client.Get(loop.URL); err == nil {
		t.Fatal("an endless redirect loop was followed")
	}
}
