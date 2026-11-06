// Package github is the direct GitHub OAuth adapter for authentication.
//
// It uses Goth's GitHub profile integration without Gothic's global provider
// registry or cookie sessions. The application owns state, PKCE, callback
// validation, and PostgreSQL sessions. A primary verified email is fetched
// explicitly before claims mark the address as verified, and access tokens are
// discarded after the claims value is built.
// GitHub OAuth does not support OIDC back-channel logout; verification returns
// the explicit unsupported error without contacting GitHub.
package github
