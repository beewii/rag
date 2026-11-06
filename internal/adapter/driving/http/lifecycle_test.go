package httpadapter

import (
	"bytes"
	"strings"
	"testing"

	platform "github.com/kvitrvn/go-saas/internal/core/platform/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestDeletedResourcesHideMutationsInDocumentsAndFragments(t *testing.T) {
	account := adminAccountsState{Writable: true, Accounts: []domain.Account{{UserID: httpUserID, Email: "deleted@example.test", Status: domain.StatusDeleted}}}
	org := adminOrganizationsState{Writable: true, Organizations: []domain.Organization{{ID: "00000000-0000-0000-0000-000000000102", Slug: "deleted", Name: "Deleted", Status: domain.StatusDeleted}}}
	platforms := platformState{TenantsWritable: true, DomainsWritable: true, Tenants: []platform.Tenant{{ID: httpTenantID, Domain: "deleted.test", Status: platform.StatusDeleted}}}
	for _, fragment := range []bool{false, true} {
		for _, tc := range []struct {
			name, forbidden string
			render          func(*bytes.Buffer) error
		}{
			{"account", "/admin/accounts/" + httpUserID + "/status", func(b *bytes.Buffer) error {
				if fragment {
					return adminAccountsMain(account).Render(t.Context(), b)
				}
				return adminAccountsPage(account).Render(t.Context(), b)
			}},
			{"organization", "/admin/organizations/deleted/status", func(b *bytes.Buffer) error {
				if fragment {
					return adminOrganizationsMain(org).Render(t.Context(), b)
				}
				return adminOrganizationsPage(org).Render(t.Context(), b)
			}},
			{"platform", "/platform/tenants/" + httpTenantID + "/status", func(b *bytes.Buffer) error {
				if fragment {
					return platformMain(platforms).Render(t.Context(), b)
				}
				return platformPage(platforms).Render(t.Context(), b)
			}},
		} {
			var b bytes.Buffer
			if err := tc.render(&b); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(b.String(), tc.forbidden) || !strings.Contains(b.String(), "deleted") {
				t.Fatalf("%s fragment=%t shows deleted mutation", tc.name, fragment)
			}
		}
	}
}
