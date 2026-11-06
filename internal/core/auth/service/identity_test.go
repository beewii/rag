package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestProvisionedIdentityValidationPreservesExactProviderKey(t *testing.T) {
	for _, tc := range []struct {
		name, issuer, subject string
		valid                 bool
	}{
		{"exact", "https://Issuer.example/Realm/", "Subject with significant spaces ", true},
		{"subject limit", "https://issuer.example", strings.Repeat("s", 255), true},
		{"long subject", "https://issuer.example", strings.Repeat("s", 256), false},
		{"long issuer", "https://issuer.example/" + strings.Repeat("x", 2048), "subject", false},
		{"missing issuer", "", "subject", false},
		{"missing subject", "https://issuer.example", "", false},
		{"empty subject", "https://issuer.example", "  ", false},
		{"issuer space", "https://issuer.example/with space", "subject", false},
		{"issuer trim", " https://issuer.example", "subject", false},
		{"http", "http://issuer.example", "subject", false},
		{"userinfo", "https://user@issuer.example", "subject", false},
		{"query", "https://issuer.example?x=1", "subject", false},
		{"empty query", "https://issuer.example?", "subject", false},
		{"fragment", "https://issuer.example#", "subject", false},
		{"control", "https://issuer.example", "subject\n", false},
		{"invalid UTF8", "https://issuer.example", "\xff", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, validClaims())
			key := &domain.ExternalIdentity{Issuer: tc.issuer, Subject: tc.subject}
			user, err := f.service.EnsureUser(t.Context(), domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.AccountProvisioning{TenantID: testTenant, UserID: testUser, Email: "contact@example.test", TenantRole: "member", Status: domain.AccountActive, Identity: key}, nil)
			if !tc.valid {
				if !errors.Is(err, ErrInvalidAccount) || f.users.ensured.ID != "" {
					t.Fatalf("invalid key reached persistence: %v", err)
				}
				return
			}
			if err != nil || user.ProvisionedIdentity == nil || *user.ProvisionedIdentity != *key {
				t.Fatalf("provider key changed: %v %v", user.ProvisionedIdentity, err)
			}
		})
	}
}
