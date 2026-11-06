package httpadapter

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const authRateLimitWindow = time.Minute

// authRateLimiter counts per scope rather than per process. A scope is one
// tenant, or the shared base origin, so a single tenant under attack
// cannot exhaust the sign-in budget of the other tenants sharing the instance.
type authRateLimiter struct {
	mu             sync.Mutex
	perClientLimit int
	globalLimit    int
	windowEnds     time.Time
	scopeCounts    map[string]int
	clientCounts   map[string]int
	trustedProxies []netip.Prefix
	now            func() time.Time
}

func newAuthRateLimiter(perClientLimit, globalLimit int, trustedProxies []netip.Prefix) *authRateLimiter {
	return &authRateLimiter{
		perClientLimit: perClientLimit,
		globalLimit:    globalLimit,
		trustedProxies: trustedProxies,
		scopeCounts:    make(map[string]int),
		clientCounts:   make(map[string]int),
		now:            time.Now,
	}
}

func (l *authRateLimiter) allow(scope, client string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if l.windowEnds.IsZero() || !now.Before(l.windowEnds) {
		l.windowEnds = now.Add(authRateLimitWindow)
		clear(l.scopeCounts)
		clear(l.clientCounts)
	}
	retryAfter := l.windowEnds.Sub(now)
	// The separator cannot appear in a hostname, an IP, or a UUID, so no two
	// scope and client pairs can collide into the same counter.
	key := scope + "\x00" + client
	if l.scopeCounts[scope] >= l.globalLimit || l.clientCounts[key] >= l.perClientLimit {
		return false, retryAfter
	}
	l.scopeCounts[scope]++
	l.clientCounts[key]++
	return true, 0
}

func (l *authRateLimiter) middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		allowed, retryAfter := l.allow(tenantFromRequest(r).ID, l.clientAddress(r))
		if !allowed {
			seconds := int((retryAfter + time.Second - 1) / time.Second)
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

// clientAddress keys the limiter by socket peer unless that peer is a trusted
// proxy. X-Forwarded-For is then read right to left, skipping trusted hops,
// because only the entries appended by trusted proxies are reliable: anything
// further left is whatever the client chose to send. When the chain yields no
// untrusted hop, the key falls back to the socket peer, never to an entry the
// client may have written.
func (l *authRateLimiter) clientAddress(r *http.Request) string {
	peerValue := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peerValue = host
	}
	peer, err := netip.ParseAddr(peerValue)
	if err != nil || !l.trusted(peer) {
		return peerValue
	}
	peerValue = peer.Unmap().String()
	forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(forwarded) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(forwarded[i]))
		if err != nil {
			// A missing header, or garbage a trusted proxy would never append.
			return peerValue
		}
		if hop = hop.Unmap(); !l.trusted(hop) {
			return hop.String()
		}
	}
	return peerValue
}

func (l *authRateLimiter) trusted(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range l.trustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
