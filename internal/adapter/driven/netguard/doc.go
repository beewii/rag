// Package netguard holds the network policy of source connectors: the
// dialer every connector adapter uses, and an HTTP client built on it.
//
// Connectors dial from the RAG server toward an endpoint an organization
// administrator typed, so the policy judges the address each connection
// actually reaches, after name resolution and normalization, in the Control
// hook of net.Dialer. An IPv6 address that reaches an IPv4 address, mapped,
// IPv4-compatible, 6to4 or behind the NAT64 well-known prefix, is judged as
// that IPv4 address; a local-use NAT64 prefix is refused.
//
// Link-local addresses, which hold the cloud metadata endpoints, unspecified,
// "this network", broadcast and multicast addresses are always refused.
// Private and shared ranges are refused unless the operator lists them in
// RAG_SOURCE_ALLOWED_NETWORKS. Loopback is refused in production, and
// outside production unless listed, which is how local development and
// adapter tests reach a local server.
//
// The HTTP client ignores the proxies of the environment and dials every
// redirect through the same dialer. A refusal wraps ErrAddressRefused in the
// net.OpError of the dial, which names the address: connectors classify it
// before it reaches a log or a response. See
// docs/implementation/02-sources-and-connectors.md.
package netguard
