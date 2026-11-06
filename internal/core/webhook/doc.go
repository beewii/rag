// Package webhook owns subscription validation and bounded notification delivery.
// The publication feed remains the source of truth. The worker stores immutable
// delivery bytes, leases attempts, and acknowledges with a fencing token. It
// never interprets transport payloads or reads another core context. Adapters
// own CloudEvents encoding, secret storage, signing and HTTP policy.
package webhook
