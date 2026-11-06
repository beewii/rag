package provisioning

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// ResourceDescriptor describes the transport exposed by one registration.
// Ownership is the current writer authority, not an adoption capability.
type ResourceDescriptor struct {
	Type           string   `json:"type"`
	UnitPath       string   `json:"unit_path"`
	CollectionPath string   `json:"collection_path"`
	Keys           []string `json:"keys"`
	Ownership      string   `json:"ownership"`
	EventTypes     []string `json:"event_types"`
}

// These transport values are translated by the product's driving adapter into
// its own context's inputs. Core code never imports this package.
type Actor struct{ URI, RequestID string }
type WriteCondition = domain.WriteCondition
type ReadPage = domain.ReadPage
type ResourceItem = listItem

var (
	ErrNotFound              = errors.New("resource not found")
	ErrParentNotFound        = errors.New("parent resource not found")
	ErrInvalidRepresentation = errors.New("invalid resource representation")
	ErrConflict              = errors.New("resource conflict")
	ErrPreconditionFailed    = errors.New("resource precondition failed")
)

// ResourceOperations keeps bodies and service results typed. List returns at
// most Limit+1 rows in immutable key order. Represent returns that ordering key.
// MapError translates context-owned errors to the transport errors above.
type ResourceOperations[B, T any] struct {
	Ensure    func(*http.Request, Actor, B, *WriteCondition) (T, error)
	Read      func(*http.Request) (T, error)
	List      func(*http.Request, ReadPage) ([]T, error)
	Represent func(T) (ResourceItem, string)
	MapError  func(error) error
}

// Resource is an immutable registration assembled at the composition root.
// Its routes always run inside the control plane's middleware and pagination.
type Resource struct {
	descriptor ResourceDescriptor
	mount      func(*handler, *http.ServeMux)
}

var resourceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var resourcePath = regexp.MustCompile(`^/v1/tenants/\{tenantID\}(?:/[a-z][a-z0-9-]*|/\{[a-zA-Z][a-zA-Z0-9]*\})+$`)
var resourceVariable = regexp.MustCompile(`^\{[a-zA-Z][a-zA-Z0-9]*\}$`)

func NewResource[B, T any](d ResourceDescriptor, ops ResourceOperations[B, T]) (Resource, error) {
	if !resourceName.MatchString(d.Type) || (d.Ownership != "control_plane" && d.Ownership != "local") || len(d.Keys) == 0 || len(d.EventTypes) == 0 ||
		!strings.HasPrefix(d.CollectionPath, "/v1/tenants/{tenantID}/") || !strings.HasPrefix(d.UnitPath, d.CollectionPath+"/{") ||
		!resourcePath.MatchString(d.CollectionPath) || !resourceVariable.MatchString(strings.TrimPrefix(d.UnitPath, d.CollectionPath+"/")) {
		return Resource{}, errors.New("invalid resource descriptor")
	}
	if _, builtin := builtinDescriptor(d.UnitPath, d.CollectionPath); builtin {
		return Resource{}, errors.New("reserved resource path")
	}
	for _, name := range []string{"tenant", "tenant_domain", "organization", "account", "member", "organization_membership", "team", "team_membership", "webhook_subscription"} {
		if d.Type == name {
			return Resource{}, errors.New("reserved resource type")
		}
	}
	variables := map[string]bool{}
	for _, segment := range strings.Split(d.UnitPath, "/") {
		if strings.HasPrefix(segment, "{") {
			if variables[segment] {
				return Resource{}, errors.New("duplicate path variable")
			}
			variables[segment] = true
		}
	}
	if len(variables) != len(d.Keys) {
		return Resource{}, errors.New("resource keys must match path variables")
	}
	if ops.Ensure == nil || ops.Read == nil || ops.List == nil || ops.Represent == nil {
		return Resource{}, errors.New("incomplete resource operations")
	}
	seen := map[string]bool{}
	for _, key := range d.Keys {
		if !resourceName.MatchString(key) || seen[key] {
			return Resource{}, errors.New("invalid resource keys")
		}
		seen[key] = true
	}
	if !seen["tenant_id"] {
		return Resource{}, errors.New("resource requires tenant_id")
	}
	seen = map[string]bool{}
	for _, event := range d.EventTypes {
		if !strings.HasPrefix(event, d.Type+".") || !strings.HasSuffix(event, ".v1") || !resourceName.MatchString(strings.TrimSuffix(strings.TrimPrefix(event, d.Type+"."), ".v1")) || seen[event] {
			return Resource{}, errors.New("invalid resource event types")
		}
		seen[event] = true
	}
	d.Keys, d.EventTypes = slices.Clone(d.Keys), slices.Clone(d.EventTypes)
	mapError := func(err error) error {
		if err != nil && ops.MapError != nil {
			return ops.MapError(err)
		}
		return err
	}
	return Resource{descriptor: d, mount: func(h *handler, mux *http.ServeMux) {
		registerWritableResource(h, mux, d.UnitPath, d.CollectionPath,
			func(r *http.Request, body B, condition *domain.WriteCondition) (T, error) {
				actor := provisioningActor(r)
				v, err := ops.Ensure(r, Actor{URI: actor.URI, RequestID: actor.RequestID}, body, condition)
				return v, mapError(err)
			},
			func(r *http.Request) (T, error) { v, err := ops.Read(r); return v, mapError(err) },
			func(r *http.Request, p domain.ReadPage) ([]T, error) {
				v, err := ops.List(r, p)
				return v, mapError(err)
			}, ops.Represent)
	}}, nil
}

func registerWritableResource[B, T any](h *handler, mux *http.ServeMux, unitPath, collectionPath string,
	ensure func(*http.Request, B, *domain.WriteCondition) (T, error),
	read func(*http.Request) (T, error), list func(*http.Request, domain.ReadPage) ([]T, error), represent func(T) (listItem, string)) {
	registerResource(h, mux, unitPath, collectionPath, read, list, represent)
	var resourceType string
	for _, d := range h.resources {
		if d.UnitPath == unitPath {
			resourceType = d.Type
			break
		}
	}
	mux.HandleFunc("PUT "+unitPath, h.requireResourceOwner(resourceType, putResource(h, ensure, represent)))
}

func putResource[B, T any](h *handler, ensure func(*http.Request, B, *domain.WriteCondition) (T, error), represent func(T) (listItem, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
			audit.operation = r.Pattern
		}
		var body *B
		if !decode(w, r, &body) {
			return
		}
		if body == nil {
			writeError(w, 400, "invalid_representation", "The resource representation is invalid.")
			return
		}
		condition, ok := readWriteCondition(w, r)
		if !ok {
			return
		}
		item, err := ensure(r, *body, condition)
		if !h.handleError(w, r, r.Pattern, r.PathValue("tenantID"), "", err) {
			return
		}
		result, _ := represent(item)
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, 200, result.Representation)
	}
}

func (h *handler) addDescriptor(d ResourceDescriptor) {
	for _, existing := range h.resources {
		if existing.Type == d.Type {
			panic(fmt.Sprintf("duplicate provisioning resource %q", d.Type))
		}
	}
	if owner, ok := h.ownership[d.Type]; ok {
		d.Ownership = owner
	}
	d.Keys, d.EventTypes = slices.Clone(d.Keys), slices.Clone(d.EventTypes)
	h.resources = append(h.resources, d)
}
