package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/auth/domain"
)

type fakeVerifier struct {
	claims domain.Claims
	err    error
}

func (v fakeVerifier) VerifyAccessToken(context.Context, string) (domain.Claims, error) {
	return v.claims, v.err
}

type fakeAPIMembers struct {
	asked  []string
	member domain.APIMember
	err    error
}

func (s *fakeAPIMembers) ResolveAPIMember(_ context.Context, claims domain.Claims, tenantID, organizationID string, _ time.Time) (domain.APIMember, error) {
	s.asked = append(s.asked, claims.Subject+"/"+tenantID+"/"+organizationID)
	return s.member, s.err
}

const (
	apiTenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	apiOrganization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
)

func TestAPIMembersVerifyHidesTheReason(t *testing.T) {
	claims := domain.Claims{Issuer: "https://idp", Subject: "sub"}
	members, err := NewAPIMembers(fakeVerifier{claims: claims}, &fakeAPIMembers{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := members.Verify(context.Background(), "token"); err != nil || got.Subject != "sub" {
		t.Fatalf("valid token = %+v, %v", got, err)
	}
	members, _ = NewAPIMembers(fakeVerifier{err: errors.New("signature of token xyz is invalid")}, &fakeAPIMembers{})
	if _, err := members.Verify(context.Background(), "token"); err != domain.ErrInvalidAccessToken {
		t.Fatalf("invalid token = %v", err)
	}
	// Without the generic OpenID Connect provider every token is refused.
	members, _ = NewAPIMembers(nil, &fakeAPIMembers{})
	if _, err := members.Verify(context.Background(), "token"); err != domain.ErrInvalidAccessToken {
		t.Fatalf("no verifier = %v", err)
	}
	if _, err := NewAPIMembers(nil, nil); err == nil {
		t.Fatal("API members without a store were built")
	}
}

func TestAPIMembersResolveForwardsTheTenantAndOrganization(t *testing.T) {
	store := &fakeAPIMembers{member: domain.APIMember{PrincipalID: "p", TenantID: apiTenant, AccountID: "a", OrganizationID: apiOrganization}}
	members, _ := NewAPIMembers(nil, store)
	claims := domain.Claims{Issuer: "https://idp", Subject: "sub"}
	got, err := members.Resolve(context.Background(), claims, apiTenant, apiOrganization)
	if err != nil || got.AccountID != "a" || len(store.asked) != 1 || store.asked[0] != "sub/"+apiTenant+"/"+apiOrganization {
		t.Fatalf("resolved %+v, %v, asked %v", got, err, store.asked)
	}
	for name, tc := range map[string]struct {
		claims               domain.Claims
		tenant, organization string
	}{
		"malformed organization": {claims: claims, tenant: apiTenant, organization: "home"},
		"uppercase organization": {claims: claims, tenant: apiTenant, organization: "7C1D2E3F-4A5B-4C6D-8E7F-901A2B3C4D5E"},
		"no tenant":              {claims: claims, organization: apiOrganization},
		"no subject":             {claims: domain.Claims{Issuer: "https://idp"}, tenant: apiTenant, organization: apiOrganization},
	} {
		if _, err := members.Resolve(context.Background(), tc.claims, tc.tenant, tc.organization); err != domain.ErrAPIMemberRefused {
			t.Errorf("%s = %v", name, err)
		}
	}
	if len(store.asked) != 1 {
		t.Fatalf("the store was asked %v", store.asked)
	}
	failure := errors.New("database unavailable")
	members, _ = NewAPIMembers(nil, &fakeAPIMembers{err: failure})
	if _, err := members.Resolve(context.Background(), claims, apiTenant, apiOrganization); !errors.Is(err, failure) {
		t.Fatalf("store failure = %v", err)
	}
}
