package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence"
	"github.com/kvitrvn/go-saas/internal/config"
	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	authservice "github.com/kvitrvn/go-saas/internal/core/auth/service"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	tenantservice "github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type ProvisionRequest struct {
	TenantID, TenantSlug, TenantName                   string
	Domain                                             string
	OrganizationID, OrganizationSlug, OrganizationName string
	MemberID, MemberEmail, MemberDisplayName           string
	MemberTenantRole, MemberOrganizationRole           string
}

type ProvisionSummary struct {
	TenantID, TenantSlug, Domain, OrganizationID, OrganizationSlug, MemberID string
}

func newProvisionCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "provision", Short: "Provision control-plane resources", Args: cobra.NoArgs}
	var request ProvisionRequest
	ensure := &cobra.Command{
		Use: "ensure", Short: "Ensure a tenant, domain, organization, and optional initial member", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			memberValues := []string{request.MemberID, request.MemberEmail, request.MemberDisplayName}
			set := 0
			for _, value := range memberValues {
				if strings.TrimSpace(value) != "" {
					set++
				}
			}
			if set != 0 && set != len(memberValues) {
				return errors.New("member ID, email, and display name must be supplied together")
			}
			// The tenancy service validates these too, but checking here keeps
			// a typo from opening a database connection first.
			ids := map[string]string{"tenant_id": request.TenantID, "organization_id": request.OrganizationID}
			if set != 0 {
				ids["member_id"] = request.MemberID
			}
			for field, value := range ids {
				if _, err := tenantdomain.NormalizeID(field, value); err != nil {
					return err
				}
			}
			cfg, err := options.LoadConfig()
			if err != nil {
				return err
			}
			summary, err := options.Provision(cmd.Context(), cfg, request)
			if err != nil {
				return err
			}
			line := fmt.Sprintf("tenant %s (%s), domain %s, organization %s (%s)", summary.TenantID, summary.TenantSlug, summary.Domain, summary.OrganizationID, summary.OrganizationSlug)
			if summary.MemberID != "" {
				line += fmt.Sprintf(", member %s", summary.MemberID)
			}
			_, err = fmt.Fprintln(options.Out, line)
			return err
		},
	}
	ensure.Flags().StringVar(&request.TenantID, "tenant-id", "", "tenant UUID")
	ensure.Flags().StringVar(&request.TenantSlug, "tenant-slug", "", "tenant slug")
	ensure.Flags().StringVar(&request.TenantName, "tenant-name", "", "tenant name")
	ensure.Flags().StringVar(&request.Domain, "domain", "", "tenant hostname")
	ensure.Flags().StringVar(&request.OrganizationID, "organization-id", "", "organization UUID")
	ensure.Flags().StringVar(&request.OrganizationSlug, "organization-slug", "", "organization slug")
	ensure.Flags().StringVar(&request.OrganizationName, "organization-name", "", "organization name")
	ensure.Flags().StringVar(&request.MemberID, "member-id", "", "optional member UUID")
	ensure.Flags().StringVar(&request.MemberEmail, "member-email", "", "optional member email")
	ensure.Flags().StringVar(&request.MemberDisplayName, "member-display-name", "", "optional member display name")
	// The initial member is the tenant's first owner by default: nothing else
	// can appoint one, and without an owner the tenant console is unreachable.
	ensure.Flags().StringVar(&request.MemberTenantRole, "member-tenant-role", string(tenantdomain.TenantRoleOwner), "tenant role for the initial member (owner or member)")
	ensure.Flags().StringVar(&request.MemberOrganizationRole, "member-organization-role", string(tenantdomain.OrganizationRoleOwner), "organization role for the initial member (owner, admin, or member)")
	for _, name := range []string{"tenant-id", "tenant-slug", "tenant-name", "domain", "organization-id", "organization-slug", "organization-name"} {
		_ = ensure.MarkFlagRequired(name)
	}
	root.AddCommand(ensure, newProvisionExportCommand(options), newProvisionDetachCommand(options))
	return root
}

func provision(ctx context.Context, cfg config.Config, request ProvisionRequest) (ProvisionSummary, error) {
	pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return ProvisionSummary{}, err
	}
	defer pool.Close()
	requestID := make([]byte, 16)
	rand.Read(requestID)
	actor := tenantdomain.ProvisioningActor{URI: tenantdomain.ProvisioningCLIActor, RequestID: hex.EncodeToString(requestID)}
	tenancy := tenantservice.New(persistence.NewTenancyStore(pool))
	members, err := authservice.New(authservice.Dependencies{Users: persistence.NewUserStore(pool), Sessions: persistence.NewSessionStore(pool), AuthRequests: persistence.NewAuthRequestStore(pool), Handoffs: persistence.NewHandoffStore(pool)}, cfg.SessionTTL, cfg.AuthRequestTTL, cfg.AuthHandoffTTL)
	if err != nil {
		return ProvisionSummary{}, err
	}
	baseURL, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return ProvisionSummary{}, fmt.Errorf("parse configured base URL: %w", err)
	}
	hostname, err := tenantdomain.NormalizeHostname(request.Domain)
	if err != nil {
		return ProvisionSummary{}, err
	}
	if strings.EqualFold(hostname, baseURL.Hostname()) {
		return ProvisionSummary{}, errors.New("tenant domain must differ from the shared base hostname")
	}
	tenant, err := tenancy.EnsureTenant(ctx, actor, tenantdomain.Tenant{ID: request.TenantID, Slug: request.TenantSlug, Name: request.TenantName, Status: tenantdomain.StatusActive}, nil)
	if err != nil {
		return ProvisionSummary{}, err
	}
	domain, err := tenancy.EnsureTenantDomain(ctx, actor, tenantdomain.TenantDomain{TenantID: request.TenantID, Hostname: hostname, Status: tenantdomain.StatusActive}, nil)
	if err != nil {
		return ProvisionSummary{}, err
	}
	organization, err := tenancy.EnsureOrganization(ctx, actor, tenantdomain.Organization{ID: request.OrganizationID, TenantID: request.TenantID, Slug: request.OrganizationSlug, Name: request.OrganizationName, Status: tenantdomain.StatusActive}, nil)
	if err != nil {
		return ProvisionSummary{}, err
	}
	summary := ProvisionSummary{TenantID: tenant.ID, TenantSlug: tenant.Slug, Domain: domain.Hostname, OrganizationID: organization.ID, OrganizationSlug: organization.Slug}
	if request.MemberID != "" {
		tenantRole, err := tenantdomain.ParseTenantRole(request.MemberTenantRole)
		if err != nil {
			return ProvisionSummary{}, err
		}
		organizationRole, err := tenantdomain.ParseOrganizationRole(request.MemberOrganizationRole)
		if err != nil {
			return ProvisionSummary{}, err
		}
		member, err := members.EnsureUser(ctx, authdomain.ProvisioningActor(actor), authdomain.AccountProvisioning{
			TenantID:    request.TenantID,
			UserID:      request.MemberID,
			Email:       request.MemberEmail,
			DisplayName: request.MemberDisplayName,
			TenantRole:  string(tenantRole),
			Status:      authdomain.AccountActive,
		}, nil)
		if err != nil {
			return ProvisionSummary{}, err
		}
		if _, err := tenancy.EnsureOrganizationMembership(ctx, actor, tenantdomain.OrganizationMembership{TenantID: request.TenantID, OrganizationID: request.OrganizationID, UserID: member.ID, Role: organizationRole, Status: tenantdomain.StatusActive}, nil); err != nil {
			return ProvisionSummary{}, err
		}
		summary.MemberID = member.ID
	}
	return summary, nil
}
