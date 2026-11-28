package domain

import (
	"errors"
	"strings"
	"testing"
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
	for _, pair := range [][2]string{{"", organization}, {tenant, ""}, {strings.ToUpper(tenant), organization}, {tenant, organization + " "}} {
		if _, err := NewScope(pair[0], pair[1]); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("NewScope(%q, %q) = %v, want ErrInvalidScope", pair[0], pair[1], err)
		}
	}
	if err := (Scope{}).Validate(); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("zero scope = %v, want ErrInvalidScope", err)
	}
}

func TestActorNeedsAMemberAndARequest(t *testing.T) {
	valid := Actor{UserID: organization, RequestID: strings.Repeat("a", 32)}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []Actor{{RequestID: valid.RequestID}, {UserID: valid.UserID}, {UserID: valid.UserID, RequestID: strings.Repeat("A", 32)}} {
		if err := actor.Validate(); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("actor %+v = %v, want ErrInvalidScope", actor, err)
		}
	}
}

func TestValidateIDAcceptsCanonicalUUIDsOnly(t *testing.T) {
	if err := ValidateID(organization); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "collection", strings.ToUpper(organization)} {
		if err := ValidateID(id); !errors.Is(err, ErrInvalidCollection) {
			t.Errorf("ValidateID(%q) = %v, want ErrInvalidCollection", id, err)
		}
	}
}

func TestNormalizeTrimsTheNameAndTheDescription(t *testing.T) {
	item, err := Normalize(Collection{Name: "  Contracts  ", Description: "\r\n Signed contracts\r\nof 2026 \n"})
	if err != nil {
		t.Fatal(err)
	}
	if item.Name != "Contracts" || item.Description != "Signed contracts\nof 2026" {
		t.Fatalf("item = %+v", item)
	}
	if item, err := Normalize(Collection{Name: strings.Repeat("é", MaxNameLength), Description: strings.Repeat("é", MaxDescriptionLength)}); err != nil || item.Description == "" {
		t.Fatalf("bounds counted in characters: %+v, %v", item, err)
	}
}

func TestNormalizeRefusesBrokenFieldsWithoutQuotingThem(t *testing.T) {
	const secret = "Secret-Project"
	for name, item := range map[string]Collection{
		"empty name":           {Name: "   "},
		"long name":            {Name: strings.Repeat("a", MaxNameLength+1)},
		"control in name":      {Name: secret + "\x00"},
		"line break in name":   {Name: secret + "\nnext"},
		"invalid UTF-8 name":   {Name: secret + "\xff"},
		"long description":     {Name: secret, Description: strings.Repeat("a", MaxDescriptionLength+1)},
		"control in describe":  {Name: secret, Description: secret + "\x07 end"},
		"invalid UTF-8 detail": {Name: secret, Description: secret + "\xff"},
	} {
		_, err := Normalize(item)
		if !errors.Is(err, ErrInvalidCollection) {
			t.Errorf("%s: err = %v, want ErrInvalidCollection", name, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error %q quotes a value", name, err)
		}
	}
}

func TestNormalizeSelectionSortsAndDeduplicates(t *testing.T) {
	first, second := "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	selection, err := NormalizeSelection([]string{second, first, second})
	if err != nil || len(selection) != 2 || selection[0] != first || selection[1] != second {
		t.Fatalf("selection = %v, %v", selection, err)
	}
	full := make([]string, MaxSelection)
	for i := range full {
		full[i] = first
	}
	if _, err := NormalizeSelection(full); err != nil {
		t.Fatalf("a full selection = %v", err)
	}
	for name, ids := range map[string][]string{
		"empty":     nil,
		"too many":  append(full, second),
		"malformed": {first, "document"},
		"uppercase": {strings.ToUpper(tenant)},
	} {
		if _, err := NormalizeSelection(ids); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s = %v, want ErrInvalidSelection", name, err)
		}
	}
}

func TestDocumentQueryBoundsItsFields(t *testing.T) {
	query, err := DocumentQuery{SourceID: organization, Contains: "  report ", After: tenant, Limit: MaxPageLength}.Validate()
	if err != nil || query.Contains != "report" {
		t.Fatalf("query = %+v, %v", query, err)
	}
	if _, err := (DocumentQuery{Contains: strings.Repeat("é", MaxContainsLength), Limit: 1}).Validate(); err != nil {
		t.Fatalf("a full filter = %v", err)
	}
	for name, query := range map[string]DocumentQuery{
		"no limit":         {},
		"limit too high":   {Limit: MaxPageLength + 1},
		"malformed source": {SourceID: "source", Limit: 1},
		"malformed cursor": {After: strings.ToUpper(tenant), Limit: 1},
		"filter too long":  {Contains: strings.Repeat("a", MaxContainsLength+1), Limit: 1},
		"control in text":  {Contains: "a\nb", Limit: 1},
	} {
		if _, err := query.Validate(); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s = %v, want ErrInvalidSelection", name, err)
		}
	}
}

func TestValidateSubjectAcceptsAKnownKindAndACanonicalUUID(t *testing.T) {
	for _, kind := range []SubjectKind{SubjectMember, SubjectTeam} {
		if err := ValidateSubject(kind, organization); err != nil {
			t.Fatalf("%s = %v", kind, err)
		}
	}
	for name, tc := range map[string]struct {
		kind SubjectKind
		id   string
	}{
		"unknown kind": {"organization", organization},
		"empty kind":   {"", organization},
		"malformed":    {SubjectTeam, "team"},
		"uppercase":    {SubjectMember, strings.ToUpper(tenant)},
	} {
		if err := ValidateSubject(tc.kind, tc.id); !errors.Is(err, ErrInvalidGrant) {
			t.Errorf("%s = %v, want ErrInvalidGrant", name, err)
		}
	}
	if err := ValidateAccount("account"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("malformed account = %v", err)
	}
	// Three bound parameters per value must stay below the PostgreSQL limit.
	if 3*MaxReadableEntries >= 65535 {
		t.Fatalf("MaxReadableEntries = %d exceeds the parameter limit", MaxReadableEntries)
	}
}
