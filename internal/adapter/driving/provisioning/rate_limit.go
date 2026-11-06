package provisioning

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

type rateBudget struct {
	used  int
	until time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	budgets map[string]rateBudget
	limit   int
	window  time.Duration
	now     func() time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	if limit <= 0 {
		limit = 600
	}
	if window <= 0 {
		window = time.Minute
	}
	return &rateLimiter{budgets: make(map[string]rateBudget), limit: limit, window: window, now: time.Now}
}

func (l *rateLimiter) allow(uri string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	budget := l.budgets[uri]
	if !now.Before(budget.until) {
		budget = rateBudget{until: now.Add(l.window)}
	}
	if budget.used >= l.limit {
		return budget.until.Sub(now)
	}
	budget.used++
	l.budgets[uri] = budget
	return 0
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Authorization runs first: only allowlisted identities can allocate a
		// budget, so the map is bounded by the configured URI allowlist.
		uri := r.Context().Value(clientURIKey).(string)
		if retry := l.allow(uri); retry > 0 {
			seconds := int64(retry / time.Second)
			if retry%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "Request budget exhausted. Retry after the supplied delay.")
			return
		}
		next.ServeHTTP(w, r)
	})
}
