package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrAddressRefused reports a connection to an address the policy does not
// allow. It names no address, but the net.OpError that wraps it does, so a
// connector classifies the error before it reaches a log or a response.
var ErrAddressRefused = errors.New("connector address refused")

// maxRedirects bounds the redirects a connector HTTP client follows.
const maxRedirects = 5

var (
	// Always refused, whatever the operator lists: link-local, which holds
	// the cloud metadata endpoints, "this network", the IPv4 broadcast, and
	// multicast.
	alwaysRefused = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("255.255.255.255/32"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("ff00::/8"),
	}
	loopback = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	}
	// Refused unless listed: private and shared address ranges.
	private = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("fc00::/7"),
	}
	// Forms that reach the IPv4 address they embed, and are judged as that
	// address: NAT64 with the well-known prefix, 6to4, and the deprecated
	// IPv4-compatible addresses.
	nat64        = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	ipv4Compat   = netip.MustParsePrefix("::/96")
	ipv6Loopback = netip.MustParseAddr("::1")
	// NAT64 with a local-use prefix embeds IPv4 at a position its operator
	// chooses: it is refused.
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
)

// Policy says which addresses connectors may reach. Allowed lists the
// private networks, and outside production the loopback networks, an
// operator opens; it never opens an always-refused address.
type Policy struct {
	Production bool
	Allowed    []netip.Prefix
}

// Check judges one address, after normalization.
func (p Policy) Check(addr netip.Addr) error {
	if !addr.IsValid() {
		return ErrAddressRefused
	}
	addr = embeddedIPv4(addr.WithZone("").Unmap())
	if addr.IsUnspecified() || nat64Local.Contains(addr) || contains(alwaysRefused, addr) {
		return ErrAddressRefused
	}
	if contains(loopback, addr) {
		if p.Production || !contains(p.Allowed, addr) {
			return ErrAddressRefused
		}
		return nil
	}
	if contains(private, addr) && !contains(p.Allowed, addr) {
		return ErrAddressRefused
	}
	return nil
}

// embeddedIPv4 returns the IPv4 address an IPv6 address reaches through
// translation, or the address itself.
func embeddedIPv4(addr netip.Addr) netip.Addr {
	bytes := addr.As16()
	switch {
	case !addr.Is6():
		return addr
	case nat64.Contains(addr), ipv4Compat.Contains(addr) && !addr.IsUnspecified() && addr != ipv6Loopback:
		return netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]})
	case sixToFour.Contains(addr):
		return netip.AddrFrom4([4]byte{bytes[2], bytes[3], bytes[4], bytes[5]})
	}
	return addr
}

func contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Dialer returns a dialer that checks the address of every connection it
// opens, after name resolution and before the connection is made. A check
// of the host name alone would let the answer change in between.
func (p Policy) Dialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			addrPort, err := netip.ParseAddrPort(address)
			if err != nil {
				return ErrAddressRefused
			}
			return p.Check(addrPort.Addr())
		},
	}
}

// HTTPClient returns a client for connectors that speak HTTP. It ignores the
// proxies of the environment, whose address the dialer would check instead of
// the endpoint's, and every redirect dials through the same dialer.
func (p Policy) HTTPClient(timeout time.Duration) *http.Client {
	dialer := p.Dialer(timeout)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext
	transport.DialTLSContext = nil
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("connector stopped after %d redirects", maxRedirects)
			}
			return nil
		},
	}
}
