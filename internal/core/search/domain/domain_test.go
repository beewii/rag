package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
)

func TestNewScopeAcceptsCanonicalUUIDsOnly(t *testing.T) {
	scope, err := NewScope(tenant, organization)
	if err != nil || scope.TenantID() != tenant || scope.OrganizationID() != organization || scope.Validate() != nil {
		t.Fatalf("scope = %+v, %v", scope, err)
	}
	for _, pair := range [][2]string{{"", organization}, {tenant, ""}, {strings.ToUpper(tenant), organization}} {
		if _, err := NewScope(pair[0], pair[1]); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("NewScope(%q, %q) = %v", pair[0], pair[1], err)
		}
	}
	if err := (Scope{}).Validate(); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if err := ValidateAccount("account"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("malformed account = %v", err)
	}
}

func TestRequestValidateTrimsAndBoundsEveryField(t *testing.T) {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	later := day.Add(time.Hour)
	request, err := Request{Filter: Filter{Contains: "  report ", ContentType: " application/pdf ", SourceID: organization, CollectionID: tenant, ModifiedFrom: &day, ModifiedTo: &day}, After: tenant}.Validate()
	if err != nil || request.Filter.Contains != "report" || request.Filter.ContentType != "application/pdf" {
		t.Fatalf("request = %+v, %v", request, err)
	}
	for name, filter := range map[string]Filter{
		"empty":        {},
		"from only":    {ModifiedFrom: &day},
		"to only":      {ModifiedTo: &later},
		"full text":    {Contains: strings.Repeat("é", MaxContainsLength)},
		"full type":    {ContentType: strings.Repeat("a", MaxContentTypeLength)},
		"literal mark": {Contains: `%_\`},
	} {
		if _, err := (Request{Filter: filter}).Validate(); err != nil {
			t.Errorf("%s = %v", name, err)
		}
	}
	const secret = "confidential-marker"
	for name, request := range map[string]Request{
		"text too long":        {Filter: Filter{Contains: strings.Repeat("a", MaxContainsLength+1)}},
		"control in text":      {Filter: Filter{Contains: secret + "\x00"}},
		"invalid UTF-8":        {Filter: Filter{Contains: secret + "\xff"}},
		"type too long":        {Filter: Filter{ContentType: strings.Repeat("a", MaxContentTypeLength+1)}},
		"control in type":      {Filter: Filter{ContentType: "text/\nplain"}},
		"malformed source":     {Filter: Filter{SourceID: secret}},
		"uppercase source":     {Filter: Filter{SourceID: strings.ToUpper(tenant)}},
		"malformed collection": {Filter: Filter{CollectionID: secret}},
		"malformed cursor":     {After: secret},
		"reversed range":       {Filter: Filter{ModifiedFrom: &later, ModifiedTo: &day}},
	} {
		_, err := request.Validate()
		if !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("%s = %v, want ErrInvalidFilter", name, err)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s quotes its value: %v", name, err)
		}
	}
}

func TestRequestValidateBoundsTheKeywords(t *testing.T) {
	request, err := Request{Keywords: "  annual report  "}.Validate()
	if err != nil || request.Keywords != "annual report" {
		t.Fatalf("request = %+v, %v", request, err)
	}
	// White space is a separator, tab included.
	if _, err := (Request{Keywords: "annual\treport"}).Validate(); err != nil {
		t.Fatalf("a tab = %v", err)
	}
	if _, err := (Request{Keywords: strings.Repeat("é", MaxKeywordsLength), Filter: Filter{Contains: "legal"}}).Validate(); err != nil {
		t.Fatalf("full keywords with a filter = %v", err)
	}
	const secret = "confidential-marker"
	for name, request := range map[string]Request{
		"too long":        {Keywords: strings.Repeat("a", MaxKeywordsLength+1)},
		"too many words":  {Keywords: strings.Repeat("w ", MaxKeywordsWords+1)},
		"invalid UTF-8":   {Keywords: secret + "\xff"},
		"control":         {Keywords: secret + "\x00"},
		"separators only": {Keywords: `"" & |`},
		"with a cursor":   {Keywords: secret, After: tenant},
	} {
		_, err := request.Validate()
		if !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("%s = %v", name, err)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s quotes its value: %v", name, err)
		}
	}
	if (Filter{CollectionID: tenant}).Filtered() || !(Filter{ContentType: "text/plain"}).Filtered() {
		t.Fatal("Filtered counts the collection or misses a field")
	}
}
