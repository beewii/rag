// Package oidc is the driven adapter used for Google and generic OpenID
// Connect providers. It implements the auth driven.IdentityProvider port.
//
// Everything protocol-specific stays here: discovery, the authorization
// request with PKCE and a nonce, the bounded code exchange, strict ID token
// signature/audience/authorized-party verification, and the RP-initiated
// logout URL. An ID token may name other audiences beside this client; it
// then needs this client as its authorized party (azp). The core receives a
// domain.Claims value that has already been verified, so pointing the
// application at another discovery-based provider is a configuration change.
//
// The adapter is discovery-based. Any provider that publishes
// /.well-known/openid-configuration and issues ID tokens works as is; a plain
// OAuth 2.0 service without a discovery document needs its own adapter behind
// the same port.
//
// No token is persisted. The access token is discarded after the exchange and
// the raw ID token never leaves this package.
// Back-channel verification also requires a logout event, no nonce, a subject,
// jti and bounded iat/exp. The five-minute lifetime and age, one-minute future
// skew and sole audience are the local profile. sid does not narrow the
// principal-wide scope. Raw logout tokens never leave verification as data.
//
// VerifyAccessToken checks the delegated access tokens of the retrieval API
// with a second verifier of the same discovered provider, which skips the
// client check: a signed JWT of the issuer, with the algorithms of its ID
// tokens, an exp not past, a subject of 1 to 255 bytes without a control
// character, and an audience that contains Config.APIAudience among any
// others. It returns identity claims only, never the platform permissions,
// and refuses with one error that names no failed check.
package oidc
