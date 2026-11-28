package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeSlug(t *testing.T) {
	for input, want := range map[string]string{" Demo-1 ": "demo-1", "a": "a", strings.Repeat("a", 63): strings.Repeat("a", 63)} {
		got, err := NormalizeSlug(input)
		if err != nil || got != want {
			t.Errorf("NormalizeSlug(%q)=%q,%v", input, got, err)
		}
	}
	for _, input := range []string{"", "-demo", "demo-", "demo_name", strings.Repeat("a", 64)} {
		if _, err := NormalizeSlug(input); err == nil {
			t.Errorf("NormalizeSlug(%q) accepted", input)
		}
	}
}

func TestNormalizeName(t *testing.T) {
	got, err := NormalizeName("name", "  Demo tenant  ")
	if err != nil || got != "Demo tenant" {
		t.Fatalf("name=%q error=%v", got, err)
	}
	for _, input := range []string{"", "bad\nname", strings.Repeat("x", 201)} {
		if _, err := NormalizeName("name", input); err == nil {
			t.Errorf("name %q accepted", input)
		}
	}
}

func TestNormalizeHostname(t *testing.T) {
	for input, want := range map[string]string{"Demo.Localhost": "demo.localhost", "tenant.example.com": "tenant.example.com"} {
		got, err := NormalizeHostname(input)
		if err != nil || got != want {
			t.Errorf("hostname %q=%q,%v", input, got, err)
		}
	}
	for _, input := range []string{"https://demo.localhost", "demo.localhost:8080", "demo.localhost/", "demo.localhost.", "127.0.0.1", "ténant.example"} {
		if _, err := NormalizeHostname(input); err == nil {
			t.Errorf("hostname %q accepted", input)
		}
	}
}

func TestStatusValidationReturnsTypedError(t *testing.T) {
	_, err := ParseStatus("deleted")
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "status" {
		t.Fatalf("error=%v", err)
	}
}

func TestRoleParsingReturnsTypedErrors(t *testing.T) {
	for input, want := range map[string]TenantRole{" owner ": TenantRoleOwner, "member": TenantRoleMember} {
		if got, err := ParseTenantRole(input); err != nil || got != want {
			t.Errorf("tenant role %q=%q,%v", input, got, err)
		}
	}
	_, err := ParseTenantRole("admin")
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "tenant_role" {
		t.Fatalf("tenant role error=%v", err)
	}
	for input, want := range map[string]OrganizationRole{"owner": OrganizationRoleOwner, " admin ": OrganizationRoleAdmin, "member": OrganizationRoleMember} {
		if got, err := ParseOrganizationRole(input); err != nil || got != want {
			t.Errorf("organization role %q=%q,%v", input, got, err)
		}
	}
	_, err = ParseOrganizationRole("superuser")
	if !errors.As(err, &validation) || validation.Field != "role" {
		t.Fatalf("organization role error=%v", err)
	}
}

// Both tables are asserted in full. The separation between the two axes is the
// invariant the whole model rests on: a tenant role never opens an
// organization, and an organization role never supervises the tenant.
func TestPermissionTablesSeparateTheTwoScopes(t *testing.T) {
	every := []Permission{
		PermissionManageOrganizations,
		PermissionManageAccounts,
		PermissionViewAuditLog,
		PermissionManageOrganizationMembers,
		PermissionManageOrganizationOwners,
		PermissionManageTeams,
		PermissionManageSources,
		PermissionManageCollections,
		PermissionManagePlugins,
	}
	tenantGrants := map[TenantRole]map[Permission]bool{
		TenantRoleOwner: {
			PermissionManageOrganizations: true,
			PermissionManageAccounts:      true,
			PermissionViewAuditLog:        true,
			PermissionManagePlugins:       true,
		},
		TenantRoleMember: {},
	}
	for role, granted := range tenantGrants {
		for _, permission := range every {
			if got := role.Permits(permission); got != granted[permission] {
				t.Errorf("tenant role %q permits %q = %v, want %v", role, permission, got, granted[permission])
			}
		}
	}
	organizationGrants := map[OrganizationRole]map[Permission]bool{
		OrganizationRoleOwner: {
			PermissionManageOrganizationMembers: true,
			PermissionManageOrganizationOwners:  true,
			PermissionManageTeams:               true,
			PermissionManageSources:             true,
			PermissionManageCollections:         true,
		},
		OrganizationRoleAdmin:  {PermissionManageOrganizationMembers: true, PermissionManageTeams: true, PermissionManageSources: true, PermissionManageCollections: true},
		OrganizationRoleMember: {},
	}
	for role, granted := range organizationGrants {
		for _, permission := range every {
			if got := role.Permits(permission); got != granted[permission] {
				t.Errorf("organization role %q permits %q = %v, want %v", role, permission, got, granted[permission])
			}
		}
	}
}

// An unrecognized role reaches Permits whenever a stored value escapes the
// database check constraint, and it must grant nothing.
func TestUnknownRolesGrantNothing(t *testing.T) {
	for _, permission := range []Permission{PermissionManageOrganizations, PermissionManageOrganizationMembers} {
		if TenantRole("root").Permits(permission) || OrganizationRole("root").Permits(permission) {
			t.Errorf("unknown role granted %q", permission)
		}
	}
}

func TestRoleCataloguesCannotMutateAuthorization(t *testing.T) {
	tenants, organizations := TenantRoles(), OrganizationRoles()
	tenants[0].Permissions[0] = PermissionManageOrganizationMembers
	tenants[1].Name = TenantRoleOwner
	organizations[0].Permissions[0] = PermissionManageAccounts
	if !TenantRoleOwner.Permits(PermissionManageOrganizations) || TenantRoleOwner.Permits(PermissionManageOrganizationMembers) || OrganizationRoleOwner.Permits(PermissionManageAccounts) {
		t.Fatal("catalogue mutation changed authorization")
	}
	for _, role := range TenantRoles() {
		if _, err := ParseTenantRole(string(role.Name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range OrganizationRoles() {
		if _, err := ParseOrganizationRole(string(role.Name)); err != nil {
			t.Fatal(err)
		}
	}
}
