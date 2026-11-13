package extraction

import (
	"mime"
	"path"
	"strings"
)

// Format names the extractor of a document in logs and routing.
type Format string

// Route is one format: its extractor, and the media types and extensions it
// is recognized by.
type Route struct {
	Format     Format
	Extractor  Extractor
	MediaTypes []string
	// Extensions include their dot, as ".pdf".
	Extensions []string
}

// Router finds the extractor of a document from the content type its
// provider reports, then from the extension of its path.
type Router struct {
	byMediaType map[string]Route
	byExtension map[string]Route
}

// NewRouter registers routes, matched without case. A media type or an
// extension claimed twice keeps the first route.
func NewRouter(routes ...Route) *Router {
	r := &Router{byMediaType: map[string]Route{}, byExtension: map[string]Route{}}
	for _, route := range routes {
		if route.Extractor == nil {
			continue
		}
		for _, mediaType := range route.MediaTypes {
			key := strings.ToLower(mediaType)
			if _, taken := r.byMediaType[key]; !taken {
				r.byMediaType[key] = route
			}
		}
		for _, extension := range route.Extensions {
			key := strings.ToLower(extension)
			if _, taken := r.byExtension[key]; !taken {
				r.byExtension[key] = route
			}
		}
	}
	return r
}

// Find returns the route of a document. Parameters of the content type are
// ignored; a missing or generic type falls back to the extension.
func (r *Router) Find(contentType, documentPath string) (Route, bool) {
	if mediaType, _, err := mime.ParseMediaType(contentType); err == nil {
		if route, ok := r.byMediaType[strings.ToLower(mediaType)]; ok {
			return route, true
		}
	}
	route, ok := r.byExtension[strings.ToLower(path.Ext(documentPath))]
	return route, ok
}
