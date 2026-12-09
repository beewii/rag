package provisioning

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"strings"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	webhookcore "github.com/beewii/rag/internal/core/webhook"
)

const maxRequestBody = 1 << 20

type tenancyProvisioner interface {
	EnsureTenant(context.Context, tenantdomain.ProvisioningActor, tenantdomain.Tenant, *tenantdomain.WriteCondition) (tenantdomain.Tenant, error)
	EnsureTenantDomain(context.Context, tenantdomain.ProvisioningActor, tenantdomain.TenantDomain, *tenantdomain.WriteCondition) (tenantdomain.TenantDomain, error)
	EnsureOrganization(context.Context, tenantdomain.ProvisioningActor, tenantdomain.Organization, *tenantdomain.WriteCondition) (tenantdomain.Organization, error)
	EnsureOrganizationMembership(context.Context, tenantdomain.ProvisioningActor, tenantdomain.OrganizationMembership, *tenantdomain.WriteCondition) (tenantdomain.OrganizationMembership, error)
}

type memberProvisioner interface {
	EnsureUser(context.Context, authdomain.ProvisioningActor, authdomain.AccountProvisioning, *authdomain.WriteCondition) (authdomain.User, error)
}

type readinessChecker interface{ Ping(context.Context) error }

type Options struct {
	Lifecycle          lifecycleManager
	Deletions          resourceDeleter
	Ownership          map[string]string
	Resources          []Resource
	ApplicationCommit  string
	Webhooks           webhookSubscriptions
	Changes            changeReader
	EventSource        string
	Reads              provisioningReader
	CursorKey          []byte
	Logger             *slog.Logger
	Readiness          readinessChecker
	Tenancy            tenancyProvisioner
	Teams              teamProvisioner
	Members            memberProvisioner
	BaseHostname       string
	AllowedClientURIs  []string
	ApplicationVersion string
	RateLimitPerURI    int
	RateLimitWindow    time.Duration
}

type handler struct {
	lifecycle          lifecycleManager
	deletions          resourceDeleter
	ownership          map[string]string
	resources          []ResourceDescriptor
	applicationCommit  string
	webhooks           webhookSubscriptions
	changes            changeReader
	eventSource        string
	reads              provisioningReader
	cursorKey          []byte
	logger             *slog.Logger
	readiness          readinessChecker
	tenancy            tenancyProvisioner
	members            memberProvisioner
	baseHostname       string
	allowed            map[string]struct{}
	applicationVersion string
}

type contextKey string

const (
	requestIDKey contextKey = "request-id"
	clientURIKey contextKey = "client-uri"
	auditKey     contextKey = "audit"
)

type auditContext struct{ clientURI, operation string }
type auditResponse struct {
	http.ResponseWriter
	status int
}

func (w *auditResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *auditResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func NewHandler(options Options) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	version := strings.TrimSpace(options.ApplicationVersion)
	if version == "" {
		version = "unknown"
	}
	h := &handler{lifecycle: options.Lifecycle, deletions: options.Deletions, ownership: maps.Clone(options.Ownership), applicationCommit: options.ApplicationCommit, webhooks: options.Webhooks, changes: options.Changes, eventSource: options.EventSource, reads: options.Reads, cursorKey: append([]byte(nil), options.CursorKey...), logger: logger, readiness: options.Readiness, tenancy: options.Tenancy, members: options.Members, baseHostname: strings.ToLower(options.BaseHostname), allowed: allowedURISet(options.AllowedClientURIs), applicationVersion: version}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", h.live)
	mux.HandleFunc("GET /health/ready", h.ready)
	mux.HandleFunc("GET /v1/manifest", h.manifest)
	mux.HandleFunc("GET /v1/events/cursor", h.captureEvents)
	mux.HandleFunc("GET /v1/events", h.listEvents)
	h.registerReads(mux)
	if options.Teams != nil {
		h.registerTeams(mux, options.Teams)
	}
	h.registerWebhooks(mux)
	h.registerLifecycle(mux)
	mux.HandleFunc("DELETE /v1/tenants/{tenantID}/domains/{hostname}", h.requireResourceOwner("tenant_domain", h.deleteResource))
	mux.HandleFunc("DELETE /v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}", h.requireResourceOwner("organization_membership", h.deleteResource))
	mux.HandleFunc("PUT /v1/tenants/{tenantID}/domains/{hostname}", h.requireResourceOwner("tenant_domain", h.domain))
	mux.HandleFunc("PUT /v1/tenants/{tenantID}/members/{memberID}", h.requireResourceOwner("member", h.member))

	for _, resource := range options.Resources {
		h.addDescriptor(resource.descriptor)
		resource.mount(h, mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "Resource not found.")
	})
	limiter := newRateLimiter(options.RateLimitPerURI, options.RateLimitWindow)
	return h.requestContext(h.authorize(limiter.middleware(mux)))
}

// allowedURISet builds the client URI SAN allowlist shared by the TLS
// handshake check and the request-time check, so the two can never disagree
// about which value is authorized.
func allowedURISet(values []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if !strings.HasPrefix(strings.ToLower(value), "urn:rag:") {
			allowed[value] = struct{}{}
		}
	}
	return allowed
}

func (h *handler) requestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value string
		if values := r.Header.Values("X-Request-ID"); len(values) == 1 && validRequestID(values[0]) {
			value = values[0]
		} else {
			id := make([]byte, 16)
			if _, err := rand.Read(id); err != nil {
				writeError(w, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
				return
			}
			value = hex.EncodeToString(id)
		}
		w.Header().Set("X-Request-ID", value)
		audit := &auditContext{}
		ctx := context.WithValue(context.WithValue(r.Context(), requestIDKey, value), auditKey, audit)
		recorder := &auditResponse{ResponseWriter: w}
		next.ServeHTTP(recorder, r.WithContext(ctx))
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		operation, tenantID, resourceID := auditFields(r.Method, r.URL.Path)
		if audit.operation != "" {
			operation = audit.operation
		} else if r.Method == http.MethodGet && strings.HasPrefix(operation, "ensure_") {
			operation = "get_" + strings.TrimPrefix(operation, "ensure_")
		}
		if r.Method == http.MethodGet {
			if _, err := tenantdomain.NormalizeID("tenant_id", tenantID); err != nil {
				tenantID = ""
			}
			resourceID = ""
		}
		h.logger.InfoContext(ctx, "provisioning request", "request_id", value, "client_uri_san", audit.clientURI, "operation", operation, "tenant_id", tenantID, "resource_id", resourceID, "status", status, "result", http.StatusText(status))
	})
}

func validRequestID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := range len(value) {
		if c := value[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (h *handler) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.PeerCertificates[0].URIs) != 1 {
			writeError(w, http.StatusForbidden, "client_certificate_rejected", "The client certificate is not authorized.")
			return
		}
		uri := r.TLS.PeerCertificates[0].URIs[0].String()
		if _, ok := h.allowed[uri]; !ok {
			writeError(w, http.StatusForbidden, "client_certificate_rejected", "The client certificate is not authorized.")
			return
		}
		if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
			audit.clientURI = uri
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientURIKey, uri)))
	})
}

func auditFields(method, path string) (string, string, string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 2 && parts[0] == "health" {
		return method + "_health_" + parts[1], "", ""
	}
	if len(parts) < 3 || parts[0] != "v1" || parts[1] != "tenants" {
		return method + "_unknown", "", ""
	}
	tenantID := parts[2]
	switch {
	case len(parts) == 3:
		return "ensure_tenant", tenantID, tenantID
	case len(parts) == 5 && parts[3] == "domains":
		return "ensure_domain", tenantID, parts[4]
	case len(parts) == 5 && parts[3] == "organizations":
		return "ensure_organization", tenantID, parts[4]
	case len(parts) == 5 && parts[3] == "members":
		return "ensure_member", tenantID, parts[4]
	case len(parts) == 7 && parts[3] == "organizations" && parts[5] == "members":
		return "ensure_organization_membership", tenantID, parts[4] + ":" + parts[6]
	case len(parts) == 7 && parts[3] == "organizations" && parts[5] == "teams":
		return "ensure_team", tenantID, parts[6]
	case len(parts) == 9 && parts[3] == "organizations" && parts[5] == "teams" && parts[7] == "members":
		return "ensure_team_membership", tenantID, parts[6] + ":" + parts[8]
	default:
		return method + "_unknown", tenantID, ""
	}
}

type tenantRepresentation struct {
	Slug   string              `json:"slug"`
	Name   string              `json:"name"`
	Status tenantdomain.Status `json:"status"`
}
type statusRepresentation struct {
	Status tenantdomain.Status `json:"status"`
}
type organizationRepresentation struct {
	Slug   string              `json:"slug"`
	Name   string              `json:"name"`
	Status tenantdomain.Status `json:"status"`
}

// Roles are required rather than defaulted. An idempotent PUT converges every
// mutable field, so an omitted role would silently demote an owner on the next
// reconciliation.
type memberRepresentation struct {
	Identity    *identityRepresentation  `json:"identity,omitempty"`
	Email       string                   `json:"email"`
	DisplayName string                   `json:"display_name,omitempty"`
	Locale      string                   `json:"locale,omitempty"`
	TenantRole  tenantdomain.TenantRole  `json:"tenant_role"`
	Status      authdomain.AccountStatus `json:"status"`
}

type identityRepresentation struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

func representIdentity(issuer, subject string) *identityRepresentation {
	if issuer == "" {
		return nil
	}
	return &identityRepresentation{Issuer: issuer, Subject: subject}
}

type membershipRepresentation struct {
	Role   tenantdomain.OrganizationRole `json:"role"`
	Status tenantdomain.Status           `json:"status"`
}

func (h *handler) domain(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantID")
	var body statusRepresentation
	if !decode(w, r, &body) {
		return
	}
	hostname, err := tenantdomain.NormalizeHostname(r.PathValue("hostname"))
	if err != nil || hostname == h.baseHostname {
		writeError(w, http.StatusBadRequest, "invalid_hostname", "The hostname is invalid or reserved.")
		return
	}
	condition, ok := readWriteCondition(w, r)
	if !ok {
		return
	}
	result, err := h.tenancy.EnsureTenantDomain(r.Context(), provisioningActor(r), tenantdomain.TenantDomain{TenantID: tenantID, Hostname: hostname, Status: body.Status}, condition)
	if !h.handleError(w, r, "ensure_domain", tenantID, hostname, err) {
		return
	}
	w.Header().Set("ETag", resourceETag(result.UpdatedAt))
	writeJSON(w, http.StatusOK, statusRepresentation{Status: result.Status})
}

func (h *handler) member(w http.ResponseWriter, r *http.Request) {
	tenantID, memberID := r.PathValue("tenantID"), r.PathValue("memberID")
	// An omitted display name or locale clears it; an explicit null must be
	// rejected.
	body := struct {
		Identity    **identityRepresentation `json:"identity"`
		Email       string                   `json:"email"`
		DisplayName *string                  `json:"display_name"`
		Locale      *string                  `json:"locale"`
		TenantRole  tenantdomain.TenantRole  `json:"tenant_role"`
		Status      authdomain.AccountStatus `json:"status"`
	}{DisplayName: new(string), Locale: new(string), Identity: new(*identityRepresentation)}
	if !decode(w, r, &body) {
		return
	}
	if body.DisplayName == nil || body.Locale == nil || body.Identity == nil {
		writeError(w, http.StatusBadRequest, "invalid_representation", "The resource representation is invalid.")
		return
	}
	// The tenant role belongs to the tenancy vocabulary even though it is stored
	// on the account, so it is validated here rather than inside the auth
	// context, which carries it verbatim.
	tenantRole, err := tenantdomain.ParseTenantRole(string(body.TenantRole))
	if !h.handleError(w, r, "ensure_member", tenantID, memberID, err) {
		return
	}
	condition, ok := readWriteCondition(w, r)
	if !ok {
		return
	}
	var identity *authdomain.ExternalIdentity
	if *body.Identity != nil {
		identity = &authdomain.ExternalIdentity{Issuer: (*body.Identity).Issuer, Subject: (*body.Identity).Subject}
	}
	result, err := h.members.EnsureUser(r.Context(), authdomain.ProvisioningActor(provisioningActor(r)), authdomain.AccountProvisioning{
		Identity:    identity,
		TenantID:    tenantID,
		UserID:      memberID,
		Email:       body.Email,
		DisplayName: *body.DisplayName,
		Locale:      *body.Locale,
		TenantRole:  string(tenantRole),
		Status:      body.Status,
	}, (*authdomain.WriteCondition)(condition))
	if !h.handleError(w, r, "ensure_member", tenantID, memberID, err) {
		return
	}
	status := authdomain.AccountActive
	if result.Disabled {
		status = authdomain.AccountSuspended
	}
	w.Header().Set("ETag", resourceETag(result.UpdatedAt))
	var responseIdentity *identityRepresentation
	if result.ProvisionedIdentity != nil {
		responseIdentity = representIdentity(result.ProvisionedIdentity.Issuer, result.ProvisionedIdentity.Subject)
	}
	writeJSON(w, http.StatusOK, memberRepresentation{Identity: responseIdentity, Email: result.Email, DisplayName: result.DisplayName, Locale: result.Locale, TenantRole: tenantdomain.TenantRole(result.TenantRole), Status: status})
}

func (h *handler) live(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "live"})
}
func (h *handler) ready(w http.ResponseWriter, r *http.Request) {
	if h.readiness == nil || h.readiness.Ping(r.Context()) != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The JSON representation is invalid.")
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request must contain exactly one JSON value.")
		return false
	}
	return true
}

func (h *handler) handleError(w http.ResponseWriter, r *http.Request, operation, tenantID, resourceID string, err error) bool {
	if err == nil {
		return true
	}
	status, code, message := http.StatusInternalServerError, "internal_error", "An internal error occurred."
	var validation *tenantdomain.ValidationError
	switch {
	case errors.Is(err, tenantdomain.ErrDeleted):
		status, code, message = http.StatusGone, "resource_deleted", "The resource or its parent is pending deletion."
	case errors.Is(err, ErrPreconditionFailed), errors.Is(err, tenantdomain.ErrPreconditionFailed), errors.Is(err, authdomain.ErrPreconditionFailed), errors.Is(err, webhookcore.ErrPrecondition):
		status, code, message = http.StatusPreconditionFailed, "precondition_failed", "The resource no longer matches the condition."

	case errors.Is(err, ErrInvalidRepresentation), errors.As(err, &validation), errors.Is(err, authservice.ErrInvalidAccount), errors.Is(err, webhookcore.ErrInvalid):
		status, code, message = http.StatusBadRequest, "invalid_representation", "The resource representation is invalid."
	case errors.Is(err, ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", "Resource not found."
	case errors.Is(err, ErrParentNotFound), errors.Is(err, tenantdomain.ErrNotFound), errors.Is(err, authdomain.ErrNotFound):
		status, code, message = http.StatusNotFound, "parent_not_found", "A parent resource does not exist."
	case errors.Is(err, ErrConflict), errors.Is(err, tenantdomain.ErrConflict), errors.Is(err, authdomain.ErrAlreadyExists):
		status, code, message = http.StatusConflict, "conflict", "The resource conflicts with existing data."
	case errors.Is(err, authdomain.ErrIdentityConflict):
		status, code, message = http.StatusConflict, "identity_conflict", "The account is linked to another identity."
	case errors.Is(err, authdomain.ErrPrincipalConflict):
		status, code, message = http.StatusConflict, "principal_conflict", "The identity already has an account in this tenant."
	case errors.Is(err, tenantdomain.ErrLastOwner):
		status, code, message = http.StatusConflict, "last_owner", "The last active owner cannot be removed."
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		status, code, message = http.StatusConflict, "member_limit", "The tenant has reached its active member limit."
	default:
		h.logger.ErrorContext(r.Context(), "provisioning operation failed", "request_id", r.Context().Value(requestIDKey), "client_uri_san", r.Context().Value(clientURIKey), "operation", operation, "tenant_id", tenantID, "resource_id", resourceID, "error_type", fmt.Sprintf("%T", err))
	}
	writeError(w, status, code, message)
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func provisioningActor(r *http.Request) tenantdomain.ProvisioningActor {
	return tenantdomain.ProvisioningActor{URI: r.Context().Value(clientURIKey).(string), RequestID: r.Context().Value(requestIDKey).(string)}
}
