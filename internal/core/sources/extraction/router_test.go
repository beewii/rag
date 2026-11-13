package extraction

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

type namedExtractor string

func (namedExtractor) Extract(context.Context, io.Reader, Limits) (Text, error) { return Text{}, nil }

func TestRouterPrefersASpecificContentTypeThenTheExtension(t *testing.T) {
	router := NewRouter(
		Route{Format: "pdf", Extractor: namedExtractor("pdf"), MediaTypes: []string{"application/pdf"}, Extensions: []string{".pdf"}},
		Route{Format: "text", Extractor: namedExtractor("text"), MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}},
		// A route without an extractor is ignored, and a taken type keeps
		// its first route.
		Route{Format: "none", MediaTypes: []string{"text/csv"}},
		Route{Format: "other", Extractor: namedExtractor("other"), MediaTypes: []string{"application/pdf"}},
	)
	for _, tc := range []struct {
		contentType, path string
		want              Format
		found             bool
	}{
		{"application/pdf", "a.txt", "pdf", true},
		{"Text/Plain; charset=utf-8", "a.pdf", "pdf", true},
		{"application/octet-stream", "reports/A.PDF", "pdf", true},
		{"binary/octet-stream", "notes.txt", "text", true},
		{"text/plain; charset=utf-8", "budget.xlsx", "", false},
		{"text/plain", "app.log", "", false},
		{"text/plain", "README", "text", true},
		{"", "notes.txt", "text", true},
		{"not a media type", "notes.txt", "text", true},
		{"text/csv", "table.csv", "", false},
		{"", "archive.tar.gz", "", false},
		{"", "README", "", false},
	} {
		route, found := router.Find(tc.contentType, tc.path)
		if found != tc.found || route.Format != tc.want {
			t.Errorf("Find(%q, %q) = %q, %t, want %q, %t", tc.contentType, tc.path, route.Format, found, tc.want, tc.found)
		}
	}
}

func TestReasonOfClassifiesWithoutTheMessage(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want catalog.ExtractionReason
	}{
		{context.DeadlineExceeded, catalog.ReasonTimeout},
		{fmt.Errorf("read: %w", classified{domain.TestUnreachable}), catalog.ReasonUnreachable},
		{classified{domain.TestAddressRefused}, catalog.ReasonAddressRefused},
		{classified{domain.TestCredentialRefused}, catalog.ReasonCredentialRefused},
		{classified{domain.TestPermissionMissing}, catalog.ReasonPermissionMissing},
		{classified{domain.TestLocationMissing}, catalog.ReasonLocationMissing},
		{classified{domain.TestFailed}, catalog.ReasonFailed},
		{fmt.Errorf("parse: %w", ErrCorrupted), catalog.ReasonCorrupted},
		{ErrTooLarge, catalog.ReasonTooLarge},
		{ErrTooManyPages, catalog.ReasonTooManyPages},
		{ErrOCRUnavailable, catalog.ReasonOCRUnavailable},
		{domain.ErrCredentialMissing, catalog.ReasonCredentialMissing},
		{domain.ErrProviderUnavailable, catalog.ReasonFailed},
		{errors.New("anything"), catalog.ReasonFailed},
	} {
		if got := ReasonOf(tc.err); got != tc.want {
			t.Errorf("ReasonOf(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
