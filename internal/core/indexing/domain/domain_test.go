package domain

import (
	"errors"
	"strings"
	"testing"
)

const (
	tenantID       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organizationID = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
)

func TestNewScope(t *testing.T) {
	tests := []struct {
		name                 string
		tenant, organization string
		valid                bool
	}{
		{name: "canonical", tenant: tenantID, organization: organizationID, valid: true},
		{name: "empty tenant", organization: organizationID},
		{name: "empty organization", tenant: tenantID},
		{name: "upper case", tenant: strings.ToUpper(tenantID), organization: organizationID},
		{name: "no hyphens", tenant: strings.ReplaceAll(tenantID, "-", ""), organization: organizationID},
		{name: "trailing text", tenant: tenantID, organization: organizationID + "/x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scope, err := NewScope(tc.tenant, tc.organization)
			if !tc.valid {
				if !errors.Is(err, ErrInvalidScope) {
					t.Fatalf("error = %v, want ErrInvalidScope", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scope.TenantID() != tc.tenant || scope.OrganizationID() != tc.organization {
				t.Fatalf("scope = %+v", scope)
			}
			if err := scope.Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestZeroScopeIsInvalid(t *testing.T) {
	if err := (Scope{}).Validate(); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("error = %v, want ErrInvalidScope", err)
	}
}

func TestDocumentValidate(t *testing.T) {
	const secret = "confidential passage text"
	valid := Document{ID: "doc-1", Passages: []Passage{{ID: "p1", Text: secret}, {ID: "p2", Text: "other"}}}
	tests := []struct {
		name     string
		document Document
		valid    bool
	}{
		{name: "valid", document: valid, valid: true},
		{name: "empty identifier", document: Document{Passages: valid.Passages}},
		{name: "identifier with a slash", document: Document{ID: "a/b", Passages: valid.Passages}},
		{name: "identifier too long", document: Document{ID: strings.Repeat("a", 201), Passages: valid.Passages}},
		{name: "no passage", document: Document{ID: "doc-1"}},
		{name: "invalid passage identifier", document: Document{ID: "doc-1", Passages: []Passage{{ID: "p 1", Text: secret}}}},
		{name: "duplicate passage identifier", document: Document{ID: "doc-1", Passages: []Passage{{ID: "p1", Text: secret}, {ID: "p1", Text: secret}}}},
		{name: "blank passage", document: Document{ID: "doc-1", Passages: []Passage{{ID: "p1", Text: " \n\t"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.document.Validate()
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidDocument) {
				t.Fatalf("error = %v, want ErrInvalidDocument", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks passage text: %v", err)
			}
		})
	}
}

func TestValidateSearch(t *testing.T) {
	tests := []struct {
		name  string
		query string
		limit int
		valid bool
	}{
		{name: "valid", query: "aurora", limit: 10, valid: true},
		{name: "upper bound", query: "aurora", limit: MaxSearchLimit, valid: true},
		{name: "blank query", query: "  ", limit: 10},
		{name: "zero limit", query: "aurora"},
		{name: "negative limit", query: "aurora", limit: -1},
		{name: "limit above the bound", query: "aurora", limit: MaxSearchLimit + 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSearch(tc.query, tc.limit)
			if tc.valid != (err == nil) {
				t.Fatalf("error = %v, valid = %t", err, tc.valid)
			}
			if !tc.valid && !errors.Is(err, ErrInvalidSearch) {
				t.Fatalf("error = %v, want ErrInvalidSearch", err)
			}
		})
	}
}

func TestValidateSearchDocumentsRefusesAnEmptyOrOversizedFilter(t *testing.T) {
	if err := ValidateSearchDocuments([]string{"a1111111-2222-4333-8444-555555555555"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSearchDocuments(nil); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("empty filter = %v", err)
	}
	if err := ValidateSearchDocuments([]string{"not an identifier"}); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("malformed filter = %v", err)
	}
	if err := ValidateSearchDocuments(make([]string, MaxSearchDocuments+1)); !errors.Is(err, ErrTooManyDocuments) {
		t.Fatalf("oversized filter = %v", err)
	}
}

func TestValidateSearchBoundsTheQuery(t *testing.T) {
	for name, query := range map[string]string{
		"full length": strings.Repeat("é", MaxQueryLength),
		"full words":  strings.TrimSpace(strings.Repeat("word ", MaxQueryWords)),
		"operators":   `"annual report" -draft & (q1 | q2)`,
	} {
		if err := ValidateSearch(query, 10); err != nil {
			t.Errorf("%s = %v", name, err)
		}
	}
	const secret = "confidential-marker"
	for name, query := range map[string]string{
		"too long":        strings.Repeat("é", MaxQueryLength+1),
		"too many words":  strings.Repeat("w ", MaxQueryWords+1),
		"invalid UTF-8":   secret + "\xff",
		"control":         secret + "\x00",
		"separators only": `"" & | ( )`,
		"blank":           " \t",
	} {
		err := ValidateSearch(query, 10)
		if !errors.Is(err, ErrInvalidSearch) {
			t.Errorf("%s = %v", name, err)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s quotes the query: %v", name, err)
		}
	}
}
