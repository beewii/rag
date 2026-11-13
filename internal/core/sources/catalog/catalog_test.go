package catalog

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/domain"
)

func entry() Entry {
	return Entry{ProviderID: "reports/2026/Q1 résumé.pdf", Name: "Q1 résumé.pdf", Path: "2026/Q1 résumé.pdf", Size: 2048,
		ModifiedAt: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC), Version: `"9b2cf535f27731c974343645a3985328"`, State: ContentNew}
}

func TestParseContentStateAcceptsTheFourStates(t *testing.T) {
	for _, state := range ContentStates() {
		if parsed, err := ParseContentState(string(state)); err != nil || parsed != state {
			t.Errorf("ParseContentState(%q) = %q, %v", state, parsed, err)
		}
	}
	if len(ContentStates()) != 4 {
		t.Fatalf("states = %v", ContentStates())
	}
	for _, value := range []string{"", "missed", "removed", "New"} {
		if _, err := ParseContentState(value); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("ParseContentState(%q) = %v, want ErrInvalidEntry", value, err)
		}
	}
}

func TestEntryValidateAcceptsWhatProvidersReport(t *testing.T) {
	for name, change := range map[string]func(*Entry){
		"as reported":            func(*Entry) {},
		"no content type":        func(e *Entry) { e.ContentType = "" },
		"no version":             func(e *Entry) { e.Version = "" },
		"a fingerprint":          func(e *Entry) { e.Fingerprint = strings.Repeat("f", MaxFingerprintBytes) },
		"an empty file":          func(e *Entry) { e.Size = 0 },
		"control characters":     func(e *Entry) { e.ProviderID, e.Name, e.Path = "a\tb\x01", "b\x01", "a\tb\x01" },
		"surrounding spaces":     func(e *Entry) { e.ProviderID, e.Name = " spaced ", " spaced " },
		"the longest identifier": func(e *Entry) { e.ProviderID = strings.Repeat("é", MaxProviderIDBytes/2) },
		"the longest path":       func(e *Entry) { e.Path = strings.Repeat("p", MaxPathBytes) },
	} {
		item := entry()
		change(&item)
		if err := item.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if name == "surrounding spaces" && item.ProviderID != " spaced " {
			t.Error("validation changed the provider identifier")
		}
	}
}

func TestEntryValidateRefusesWithoutQuotingAValue(t *testing.T) {
	const secret = "salaries-of-jane-doe"
	for name, change := range map[string]func(*Entry){
		"unknown state":          func(e *Entry) { e.State = "missed" },
		"no provider identifier": func(e *Entry) { e.ProviderID = "" },
		"no name":                func(e *Entry) { e.Name = "" },
		"no path":                func(e *Entry) { e.Path = "" },
		"negative size":          func(e *Entry) { e.Size = -1 },
		"no modification time":   func(e *Entry) { e.ModifiedAt = time.Time{} },
		"long identifier":        func(e *Entry) { e.ProviderID = secret + strings.Repeat("x", MaxProviderIDBytes) },
		"long path":              func(e *Entry) { e.Path = secret + strings.Repeat("x", MaxPathBytes) },
		"long name":              func(e *Entry) { e.Name = secret + strings.Repeat("x", MaxNameBytes) },
		"long content type":      func(e *Entry) { e.ContentType = secret + strings.Repeat("x", MaxContentTypeBytes) },
		"long version":           func(e *Entry) { e.Version = secret + strings.Repeat("x", MaxVersionBytes) },
		"long fingerprint":       func(e *Entry) { e.Fingerprint = secret + strings.Repeat("x", MaxFingerprintBytes) },
		"NUL in a name":          func(e *Entry) { e.Name = secret + "\x00" },
		"invalid UTF-8 path":     func(e *Entry) { e.Path = secret + "\xff" },
	} {
		item := entry()
		change(&item)
		err := item.Validate()
		if !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: %v, want ErrInvalidEntry", name, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error quotes a value: %v", name, err)
		}
	}
}

func TestValidatePageBoundsAndDeduplicates(t *testing.T) {
	page := make([]Entry, domain.MaxPageLength)
	for i := range page {
		page[i] = entry()
		page[i].ProviderID = fmt.Sprintf("file-%d", i)
	}
	if err := ValidatePage(page); err != nil {
		t.Fatalf("full page: %v", err)
	}
	invalid := append([]Entry(nil), page[:2]...)
	invalid[1].Size = -1
	duplicate := append([]Entry(nil), page[:2]...)
	duplicate[1].ProviderID = duplicate[0].ProviderID
	for name, entries := range map[string][]Entry{
		"empty":       nil,
		"too long":    append(append([]Entry(nil), page...), entry()),
		"invalid":     invalid,
		"a duplicate": duplicate,
	} {
		if err := ValidatePage(entries); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: %v, want ErrInvalidEntry", name, err)
		}
	}
}

func TestValidateProviderIDs(t *testing.T) {
	if err := ValidateProviderIDs([]string{"a", " b "}); err != nil {
		t.Fatal(err)
	}
	for name, ids := range map[string][]string{
		"none":     nil,
		"too many": make([]string, domain.MaxPageLength+1),
		"empty":    {"a", ""},
		"too long": {strings.Repeat("x", MaxProviderIDBytes+1)},
		"NUL":      {"a\x00"},
	} {
		if err := ValidateProviderIDs(ids); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: %v, want ErrInvalidEntry", name, err)
		}
	}
}

func TestListRequestValidate(t *testing.T) {
	changed, missed := ContentChanged, true
	for _, request := range []ListRequest{
		{Limit: 1},
		{Limit: domain.MaxPageLength, After: "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"},
		{Limit: 50, Filter: Filter{State: &changed, Missed: &missed}},
	} {
		if err := request.Validate(); err != nil {
			t.Errorf("%+v: %v", request, err)
		}
	}
	unknown := ContentState("removed")
	for name, request := range map[string]ListRequest{
		"no limit":        {},
		"limit too high":  {Limit: domain.MaxPageLength + 1},
		"a path cursor":   {Limit: 10, After: "reports/2026"},
		"upper-case UUID": {Limit: 10, After: "7C1D2E3F-4A5B-4C6D-8E7F-901A2B3C4D5E"},
		"unknown state":   {Limit: 10, Filter: Filter{State: &unknown}},
	} {
		err := request.Validate()
		if !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: %v, want ErrInvalidEntry", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "reports/2026") {
			t.Errorf("%s: the error quotes the cursor", name)
		}
	}
}

func TestExtractionOutcomesValidate(t *testing.T) {
	for _, tc := range []struct {
		outcome Extraction
		valid   bool
	}{
		{Extraction{State: ExtractionPending}, true},
		{Extraction{State: ExtractionExtracted}, true},
		{Extraction{State: ExtractionExtracted, OCR: true}, true},
		{Extraction{State: ExtractionUnsupported, Reason: ReasonUnsupportedFormat}, true},
		{Extraction{State: ExtractionFailed, Reason: ReasonTooLarge}, true},
		{Extraction{State: "skipped"}, false},
		{Extraction{State: ExtractionFailed}, false},
		{Extraction{State: ExtractionExtracted, Reason: ReasonTimeout}, false},
		{Extraction{State: ExtractionFailed, Reason: "provider said no"}, false},
		{Extraction{State: ExtractionFailed, Reason: ReasonCorrupted, OCR: true}, false},
		{Extraction{State: ExtractionPending, OCR: true}, false},
	} {
		if err := tc.outcome.Validate(); (err == nil) != tc.valid {
			t.Errorf("%+v: err = %v, want valid %t", tc.outcome, err, tc.valid)
		}
	}
	if len(ExtractionStates()) != 4 || len(ExtractionReasons()) != 14 {
		t.Fatalf("states = %v, reasons = %v", ExtractionStates(), ExtractionReasons())
	}
}
