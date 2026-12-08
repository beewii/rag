package httpadapter

import (
	"net/http"
	"strings"
)

// routeMux is a ServeMux that records the first path segment of every
// pattern the host registers, so a plugin never claims a segment the host
// routes, whatever the shape of the routes below it.
type routeMux struct {
	*http.ServeMux
	segments map[string]bool
}

func newRouteMux() *routeMux {
	return &routeMux{ServeMux: http.NewServeMux(), segments: map[string]bool{}}
}

func (m *routeMux) Handle(pattern string, handler http.Handler) {
	m.record(pattern)
	m.ServeMux.Handle(pattern, handler)
}

func (m *routeMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.record(pattern)
	m.ServeMux.HandleFunc(pattern, handler)
}

// record keeps the first segment of pattern, such as auth for
// "GET /auth/complete". The root and the catch-all name none; a wildcard
// first segment, which would cover every path, is kept as "{".
func (m *routeMux) record(pattern string) {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		pattern = path
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/"), "/")
	switch {
	case first == "" || first == "{$}":
	case strings.HasPrefix(first, "{"):
		m.segments["{"] = true
	default:
		m.segments[first] = true
	}
}

// routes reports whether the host registered a pattern under the first
// segment of path.
func (m *routeMux) routes(path string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return m.segments["{"] || m.segments[first]
}
