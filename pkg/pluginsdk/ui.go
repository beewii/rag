// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"crypto/subtle"
	"net"
	"net/http"
	"time"
)

// listenUI serves ui on a loopback port of the plugin process and returns the
// port. Only requests carrying token reach ui.
func listenUI(ui http.Handler, token string, host HostClient) (uint32, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	server := &http.Server{Handler: requireToken(ui, token, host), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return uint32(listener.Addr().(*net.TCPAddr).Port), nil
}

// requireToken refuses a request without the UI token: any local process can
// reach the loopback port, and only the host knows the token.
func requireToken(next http.Handler, token string, host HostClient) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(HeaderToken)), []byte(token)) != 1 {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		r.Header.Del(HeaderToken)
		ctx := ContextWithHostClient(r.Context(), host)
		ctx = ContextWithRequest(ctx, Request{
			TenantID:       r.Header.Get(HeaderTenantID),
			UserID:         r.Header.Get(HeaderUserID),
			OrganizationID: r.Header.Get(HeaderOrganizationID),
			PrincipalID:    r.Header.Get(HeaderPrincipalID),
			PlatformRole:   r.Header.Get(HeaderPlatformRole),
			Permissions:    parsePermissions(r.Header.Get(HeaderPermissions)),
			Locale:         r.Header.Get(HeaderLocale),
			BasePath:       r.Header.Get(HeaderBasePath),
			RequestID:      r.Header.Get(HeaderRequestID),
			SourceURL:      r.Header.Get(HeaderSourceURL),
			Theme:          r.Header.Get(HeaderTheme),
			Origin:         r.Header.Get(HeaderOrigin),
			BaseOrigin:     r.Header.Get(HeaderBaseOrigin),
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
