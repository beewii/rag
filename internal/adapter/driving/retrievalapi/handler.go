package retrievalapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	search "github.com/beewii/rag/internal/core/search/domain"
)

// Members authenticates a request: Verify checks the bearer token, Resolve
// finds the active member it stands for in the organization of the tenant.
type Members interface {
	Verify(ctx context.Context, raw string) (authdomain.Claims, error)
	Resolve(ctx context.Context, claims authdomain.Claims, tenantID, organizationID string) (authdomain.APIMember, error)
}

// Collections lists the collections a member may read, through the
// effective access service.
type Collections interface {
	Choices(ctx context.Context, scope search.Scope, accountID string) (search.Choices, error)
}

// Retriever returns the passages of one collection a member may read.
type Retriever interface {
	Retrieve(ctx context.Context, scope indexing.Scope, accountID string, request retrieval.Request) ([]retrieval.Passage, error)
}

type Options struct {
	Members     Members
	Collections Collections
	Retriever   Retriever
	Logger      *slog.Logger
	// RateLimit requests per RateWindow are allowed to each member of a
	// tenant, counted in this process.
	RateLimit  int
	RateWindow time.Duration
	// MaxBodyBytes bounds the body of a retrieval request.
	MaxBodyBytes int64
	// Timeout bounds the work of one request, below the write timeout of
	// the server; its expiry answers unavailable.
	Timeout time.Duration
}

// Handler serves the retrieval API under /api/v1 on tenant hosts.
type Handler struct {
	members     Members
	collections Collections
	retriever   Retriever
	logger      *slog.Logger
	limiter     *limiter
	maxBody     int64
	timeout     time.Duration
}

func New(options Options) (*Handler, error) {
	if options.Members == nil || options.Collections == nil || options.Retriever == nil {
		return nil, errors.New("the retrieval API needs members, collections and a retriever")
	}
	if options.RateLimit <= 0 || options.RateWindow <= 0 || options.MaxBodyBytes <= 0 || options.Timeout <= 0 {
		return nil, errors.New("the retrieval API needs a rate limit, a window, a body bound and a timeout")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		members: options.Members, collections: options.Collections, retriever: options.Retriever, logger: logger,
		limiter: newLimiter(options.RateLimit, options.RateWindow, time.Now), maxBody: options.MaxBodyBytes, timeout: options.Timeout,
	}, nil
}

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const organizationsPrefix = "/api/v1/organizations/"

// ServeTenant serves a request whose path starts with /api/ on the host of
// the tenant. An empty tenant, the base origin or a host that names no
// active tenant, answers not_found.
func (h *Handler) ServeTenant(w http.ResponseWriter, r *http.Request, tenantID string) {
	w.Header().Set("Cache-Control", "no-store")
	route := "unknown"
	defer func() {
		if recovered := recover(); recovered != nil {
			// The recovered value may hold request content: only the
			// stack is logged.
			h.logger.ErrorContext(r.Context(), "retrieval API panic", "route", route, "stack", string(debug.Stack()))
			writeProblem(w, problemInternal)
		}
	}()
	if tenantID == "" {
		writeProblem(w, problemNotFound)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, organizationsPrefix)
	parts := strings.Split(rest, "/")
	if !ok || len(parts) != 2 {
		writeProblem(w, problemNotFound)
		return
	}
	organizationID, action := parts[0], parts[1]
	switch action {
	case "collections":
		route = "collections"
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeProblem(w, problemMethodNotAllowed)
			return
		}
	case "retrieve":
		route = "retrieve"
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeProblem(w, problemMethodNotAllowed)
			return
		}
	default:
		writeProblem(w, problemNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	member, ok := h.authenticate(ctx, w, r, tenantID, organizationID, route)
	if !ok {
		return
	}
	if route == "collections" {
		h.listCollections(ctx, w, member)
		return
	}
	h.retrieve(ctx, w, r, member)
}

// Fail answers a request whose host could not be resolved.
func (h *Handler) Fail(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeProblem(w, problemInternal)
}

// authenticate verifies the bearer token, bounds the requests of the member
// it names, and resolves that member in the organization, in this order: a
// request over the limit costs no database access.
func (h *Handler) authenticate(ctx context.Context, w http.ResponseWriter, r *http.Request, tenantID, organizationID, route string) (authdomain.APIMember, bool) {
	raw, ok := bearerToken(r)
	if !ok {
		writeProblem(w, problemUnauthorized)
		return authdomain.APIMember{}, false
	}
	claims, err := h.members.Verify(ctx, raw)
	if err != nil {
		writeProblem(w, problemUnauthorized)
		return authdomain.APIMember{}, false
	}
	if !canonicalID.MatchString(organizationID) {
		writeProblem(w, problemInvalidQuery)
		return authdomain.APIMember{}, false
	}
	if wait, allowed := h.limiter.allow(tenantID + "\x00" + claims.Issuer + "\x00" + claims.Subject); !allowed {
		w.Header().Set("Retry-After", fmt.Sprint(wait))
		writeProblem(w, problemRateLimited)
		return authdomain.APIMember{}, false
	}
	member, err := h.members.Resolve(ctx, claims, tenantID, organizationID)
	if errors.Is(err, authdomain.ErrAPIMemberRefused) {
		writeProblem(w, problemForbidden)
		return authdomain.APIMember{}, false
	}
	if err != nil {
		h.fail(ctx, w, route, "resolve the member", err)
		return authdomain.APIMember{}, false
	}
	return member, true
}

// bearerToken reads the one Authorization header, of the Bearer scheme.
func bearerToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

type collectionJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type collectionsJSON struct {
	Collections []collectionJSON `json:"collections"`
}

func (h *Handler) listCollections(ctx context.Context, w http.ResponseWriter, member authdomain.APIMember) {
	scope, err := search.NewScope(member.TenantID, member.OrganizationID)
	if err != nil {
		h.fail(ctx, w, "collections", "build the scope", err)
		return
	}
	choices, err := h.collections.Choices(ctx, scope, member.AccountID)
	if err != nil {
		h.fail(ctx, w, "collections", "list the readable collections", err)
		return
	}
	body := collectionsJSON{Collections: make([]collectionJSON, 0, len(choices.Collections))}
	for _, collection := range choices.Collections {
		body.Collections = append(body.Collections, collectionJSON{ID: collection.ID, Name: collection.Name})
	}
	writeJSON(w, body)
}

type retrieveRequest struct {
	Query        *string `json:"query"`
	CollectionID *string `json:"collection_id"`
	Limit        *int    `json:"limit"`
}

type passageJSON struct {
	Text       string         `json:"text"`
	Score      float64        `json:"score"`
	Document   documentJSON   `json:"document"`
	Source     collectionJSON `json:"source"`
	Collection collectionJSON `json:"collection"`
}

type documentJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

type passagesJSON struct {
	Passages []passageJSON `json:"passages"`
}

func (h *Handler) retrieve(ctx context.Context, w http.ResponseWriter, r *http.Request, member authdomain.APIMember) {
	request, ok := h.decode(w, r)
	if !ok {
		writeProblem(w, problemInvalidQuery)
		return
	}
	scope, err := indexing.NewScope(member.TenantID, member.OrganizationID)
	if err != nil {
		h.fail(ctx, w, "retrieve", "build the scope", err)
		return
	}
	found, err := h.retriever.Retrieve(ctx, scope, member.AccountID, request)
	switch {
	case err == nil:
	case errors.Is(err, indexing.ErrUnknownCollection):
		writeProblem(w, problemCollectionNotFound)
		return
	case errors.Is(err, indexing.ErrInvalidSearch), errors.Is(err, indexing.ErrEmbeddingRefused):
		writeProblem(w, problemInvalidQuery)
		return
	case errors.Is(err, indexing.ErrTooManyDocuments):
		writeProblem(w, problemTooManyDocuments)
		return
	case errors.Is(err, indexing.ErrEmbeddingUnavailable), errors.Is(err, indexing.ErrEmbeddingMisconfigured),
		errors.Is(err, indexing.ErrStorageUnavailable), errors.Is(err, context.DeadlineExceeded):
		// The retrieval error carries a fixed message; its class names the
		// failing component.
		h.logger.WarnContext(ctx, "retrieval API unavailable", "route", "retrieve", "class", unavailableClass(err))
		writeProblem(w, problemUnavailable)
		return
	default:
		h.fail(ctx, w, "retrieve", "retrieve passages", err)
		return
	}
	body := passagesJSON{Passages: make([]passageJSON, 0, len(found))}
	for _, passage := range found {
		body.Passages = append(body.Passages, passageJSON{
			Text:       passage.Text,
			Score:      passage.Score,
			Document:   documentJSON{ID: passage.Document.ID, Name: passage.Document.Name, Path: passage.Document.Path},
			Source:     collectionJSON{ID: passage.Document.Source.ID, Name: passage.Document.Source.Name},
			Collection: collectionJSON{ID: passage.Collection.ID, Name: passage.Collection.Name},
		})
	}
	writeJSON(w, body)
}

// decode reads one JSON object of the request body, within the body bound,
// in valid UTF-8, which encoding/json would otherwise mend, with known
// members only. collection_id is required and a canonical identifier, an
// explicit limit is 1 to MaxRetrievalLimit, and the query is checked with the
// retrieval bounds; an omitted limit is the default.
func (h *Handler) decode(w http.ResponseWriter, r *http.Request) (retrieval.Request, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBody))
	if err != nil || !utf8.Valid(data) {
		return retrieval.Request{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var body retrieveRequest
	if err := decoder.Decode(&body); err != nil {
		return retrieval.Request{}, false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return retrieval.Request{}, false
	}
	if body.Query == nil || body.CollectionID == nil || !canonicalID.MatchString(*body.CollectionID) {
		return retrieval.Request{}, false
	}
	limit := indexing.DefaultRetrievalLimit
	if body.Limit != nil {
		limit = *body.Limit
	}
	if _, err := indexing.ValidateRetrieval(*body.Query, limit); err != nil {
		return retrieval.Request{}, false
	}
	return retrieval.Request{Query: *body.Query, CollectionID: *body.CollectionID, Limit: limit}, true
}

func (h *Handler) fail(ctx context.Context, w http.ResponseWriter, route, action string, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		h.logger.WarnContext(ctx, "retrieval API unavailable", "route", route, "class", "deadline")
		writeProblem(w, problemUnavailable)
		return
	}
	// Member and collection errors name no content; a retrieval error has
	// a fixed message.
	h.logger.ErrorContext(ctx, "retrieval API failed", "route", route, "action", action, "error", err)
	writeProblem(w, problemInternal)
}

func unavailableClass(err error) string {
	switch {
	case errors.Is(err, indexing.ErrEmbeddingUnavailable):
		return "embedding_unavailable"
	case errors.Is(err, indexing.ErrEmbeddingMisconfigured):
		return "embedding_misconfigured"
	case errors.Is(err, indexing.ErrStorageUnavailable):
		return "storage_unavailable"
	default:
		return "deadline"
	}
}

// writeJSON encodes the body before the status, so an encoding failure is
// still a problem.
func writeJSON(w http.ResponseWriter, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		writeProblem(w, problemInternal)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(encoded, '\n'))
}
