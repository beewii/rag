package provisioning

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type provisioningReader interface {
	ReadTenant(context.Context, string) (domain.Tenant, error)
	ListProvisioningTenants(context.Context, domain.ReadPage) ([]domain.Tenant, error)
	ReadDomain(context.Context, string, string) (domain.TenantDomain, error)
	ListProvisioningDomains(context.Context, string, domain.ReadPage) ([]domain.TenantDomain, error)
	ReadOrganization(context.Context, string, string) (domain.Organization, error)
	ListProvisioningOrganizations(context.Context, string, domain.ReadPage) ([]domain.Organization, error)
	ReadMember(context.Context, string, string) (domain.Account, error)
	ListProvisioningMembers(context.Context, string, domain.ReadPage) ([]domain.Account, error)
	ReadMembership(context.Context, string, string, string) (domain.OrganizationMembership, error)
	ListProvisioningMemberships(context.Context, string, string, domain.ReadPage) ([]domain.OrganizationMembership, error)
}

type listItem struct {
	Key            map[string]string `json:"key"`
	Representation any               `json:"representation"`
	ETag           string            `json:"etag"`
}

type resourcePage struct {
	Items      []listItem `json:"items"`
	NextCursor *string    `json:"next_cursor"`
}

func (h *handler) registerReads(mux *http.ServeMux) {
	registerWritableResource(h, mux, "/v1/tenants/{tenantID}", "/v1/tenants",
		func(r *http.Request, body tenantRepresentation, condition *domain.WriteCondition) (domain.Tenant, error) {
			return h.tenancy.EnsureTenant(r.Context(), provisioningActor(r), domain.Tenant{ID: r.PathValue("tenantID"), Slug: body.Slug, Name: body.Name, Status: body.Status}, condition)
		},
		func(r *http.Request) (domain.Tenant, error) {
			return h.reads.ReadTenant(r.Context(), r.PathValue("tenantID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.Tenant, error) {
			return h.reads.ListProvisioningTenants(r.Context(), page)
		},
		func(item domain.Tenant) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.ID}, Representation: tenantRepresentation{Slug: item.Slug, Name: item.Name, Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.ID
		},
	)
	registerResource(h, mux, "/v1/tenants/{tenantID}/domains/{hostname}", "/v1/tenants/{tenantID}/domains",
		func(r *http.Request) (domain.TenantDomain, error) {
			return h.reads.ReadDomain(r.Context(), r.PathValue("tenantID"), r.PathValue("hostname"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.TenantDomain, error) {
			return h.reads.ListProvisioningDomains(r.Context(), r.PathValue("tenantID"), page)
		},
		func(item domain.TenantDomain) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "hostname": item.Hostname}, Representation: statusRepresentation{Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.Hostname
		},
	)
	registerWritableResource(h, mux, "/v1/tenants/{tenantID}/organizations/{organizationID}", "/v1/tenants/{tenantID}/organizations",
		func(r *http.Request, body organizationRepresentation, condition *domain.WriteCondition) (domain.Organization, error) {
			return h.tenancy.EnsureOrganization(r.Context(), provisioningActor(r), domain.Organization{ID: r.PathValue("organizationID"), TenantID: r.PathValue("tenantID"), Slug: body.Slug, Name: body.Name, Status: body.Status}, condition)
		},
		func(r *http.Request) (domain.Organization, error) {
			return h.reads.ReadOrganization(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.Organization, error) {
			return h.reads.ListProvisioningOrganizations(r.Context(), r.PathValue("tenantID"), page)
		},
		func(item domain.Organization) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "organization_id": item.ID}, Representation: organizationRepresentation{Slug: item.Slug, Name: item.Name, Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.ID
		},
	)
	registerResource(h, mux, "/v1/tenants/{tenantID}/members/{memberID}", "/v1/tenants/{tenantID}/members",
		func(r *http.Request) (domain.Account, error) {
			return h.reads.ReadMember(r.Context(), r.PathValue("tenantID"), r.PathValue("memberID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.Account, error) {
			return h.reads.ListProvisioningMembers(r.Context(), r.PathValue("tenantID"), page)
		},
		func(item domain.Account) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "member_id": item.UserID}, Representation: memberRepresentation{Identity: representIdentity(item.IdentityIssuer, item.IdentitySubject), Email: item.Email, DisplayName: item.DisplayName, Locale: item.Locale, TenantRole: item.TenantRole, Status: authdomain.AccountStatus(item.Status)}, ETag: resourceETag(item.UpdatedAt)}, item.UserID
		},
	)
	registerWritableResource(h, mux, "/v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}", "/v1/tenants/{tenantID}/organizations/{organizationID}/members",
		func(r *http.Request, body membershipRepresentation, condition *domain.WriteCondition) (domain.OrganizationMembership, error) {
			return h.tenancy.EnsureOrganizationMembership(r.Context(), provisioningActor(r), domain.OrganizationMembership{TenantID: r.PathValue("tenantID"), OrganizationID: r.PathValue("organizationID"), UserID: r.PathValue("memberID"), Role: body.Role, Status: body.Status}, condition)
		},
		func(r *http.Request) (domain.OrganizationMembership, error) {
			return h.reads.ReadMembership(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("memberID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.OrganizationMembership, error) {
			return h.reads.ListProvisioningMemberships(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), page)
		},
		func(item domain.OrganizationMembership) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "organization_id": item.OrganizationID, "member_id": item.UserID}, Representation: membershipRepresentation{Role: item.Role, Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.UserID
		},
	)
}

// Unit and collection routes share transport policy, while services and SQL stay
// typed by resource. Both routes remain behind the listener's middleware chain.
func registerResource[T any](h *handler, mux *http.ServeMux, unitPath, collectionPath string, read func(*http.Request) (T, error), list func(*http.Request, domain.ReadPage) ([]T, error), represent func(T) (listItem, string)) {
	if d, ok := builtinDescriptor(unitPath, collectionPath); ok {
		h.addDescriptor(d)
	}
	mux.HandleFunc("GET "+unitPath, func(w http.ResponseWriter, r *http.Request) {
		if !h.validateRead(w, r) {
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query) != 0 {
			writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
			return
		}
		item, err := read(r)
		if errors.Is(err, domain.ErrNotFound) || errors.Is(err, ErrNotFound) {
			writeError(w, 404, "not_found", "Resource not found.")
			return
		}
		if !h.handleError(w, r, "read_resource", r.PathValue("tenantID"), "", err) {
			return
		}
		result, _ := represent(item)
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, 200, result.Representation)
	})
	mux.HandleFunc("GET "+collectionPath, func(w http.ResponseWriter, r *http.Request) {
		if !h.validateRead(w, r) {
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
			return
		}
		for name, values := range query {
			if (name != "limit" && name != "cursor") || len(values) != 1 {
				writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
				return
			}
		}
		limit := 100
		if values, exists := query["limit"]; exists {
			limit, err = strconv.Atoi(values[0])
			if err != nil || limit < 1 || limit > 1000 {
				writeError(w, 400, "invalid_parameter", "Limit must be an integer between 1 and 1000.")
				return
			}
		}
		if len(h.cursorKey) != 32 {
			writeError(w, 500, "internal_error", "An internal error occurred.")
			return
		}
		cursor := listCursor{Version: 1, Scope: r.URL.Path, Limit: limit, Expires: time.Now().Add(listCursorLifetime).Unix()}
		if values, exists := query["cursor"]; exists {
			cursor, err = decodeListCursor(h.cursorKey, values[0], r.URL.Path, limit, time.Now())
			if errors.Is(err, errExpiredCursor) {
				writeError(w, 410, "cursor_expired", "The cursor has expired.")
				return
			}
			if err != nil {
				writeError(w, 400, "invalid_cursor", "The cursor is invalid.")
				return
			}
		}
		items, err := list(r, domain.ReadPage{After: cursor.After, Limit: limit})
		if !h.handleError(w, r, "list_resources", r.PathValue("tenantID"), "", err) {
			return
		}
		result := resourcePage{Items: make([]listItem, 0, min(len(items), limit))}
		for _, item := range items[:min(len(items), limit)] {
			entry, last := represent(item)
			result.Items = append(result.Items, entry)
			cursor.After = last
		}
		if len(items) > limit {
			next := encodeListCursor(h.cursorKey, cursor)
			result.NextCursor = &next
		}
		writeJSON(w, 200, result)
	})
}

func (h *handler) validateRead(w http.ResponseWriter, r *http.Request) bool {
	if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
		audit.operation = r.Pattern
	}
	if r.Method != http.MethodGet {
		writeError(w, 404, "not_found", "Resource not found.")
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if hostname := r.PathValue("hostname"); hostname != "" {
		normalized, err := domain.NormalizeHostname(hostname)
		if err != nil || normalized == h.baseHostname {
			writeError(w, 400, "invalid_hostname", "The hostname is invalid or reserved.")
			return false
		}
	}
	return true
}
