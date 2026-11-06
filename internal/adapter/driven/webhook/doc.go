// Package webhook delivers immutable CloudEvents using Standard Webhooks HMAC
// signatures. HTTPS certificates are verified, redirects and ambient proxies
// are disabled, and request duration and response bytes are bounded. Errors
// expose fixed codes only, never destination URLs, response bodies or secrets.
package webhook
