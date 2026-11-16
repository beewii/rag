package retrievalapi

import (
	"sync"
	"time"
)

// limiter allows each key a fixed number of requests per window, in this
// process. A key is a member of a tenant. Expired windows are dropped as
// the map grows, so it holds the members of the current window only.
type limiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	now     func() time.Time
	windows map[string]*fixedWindow
	pruned  time.Time
}

type fixedWindow struct {
	start time.Time
	count int
}

func newLimiter(limit int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{limit: limit, window: window, now: now, windows: map[string]*fixedWindow{}}
}

// allow counts one request of key. When the limit is reached it refuses, and
// returns the whole seconds until the window ends, at least one.
func (l *limiter) allow(key string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.pruned) >= l.window {
		for k, w := range l.windows {
			if now.Sub(w.start) >= l.window {
				delete(l.windows, k)
			}
		}
		l.pruned = now
	}
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= l.window {
		l.windows[key] = &fixedWindow{start: now, count: 1}
		return 0, true
	}
	if w.count >= l.limit {
		remaining := w.start.Add(l.window).Sub(now)
		seconds := int((remaining + time.Second - 1) / time.Second)
		return max(seconds, 1), false
	}
	w.count++
	return 0, true
}
