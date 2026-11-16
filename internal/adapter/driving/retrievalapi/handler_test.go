package retrievalapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	search "github.com/beewii/rag/internal/core/search/domain"
)

const (
	testTenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	testOrganization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	testAccount      = "11111111-2222-4333-8444-555555555555"
	testCollection   = "21111111-2222-4333-8444-555555555555"
	validToken       = "header.payload.signature"
	secret           = "confidential-marker"
)

type fakeMembers struct {
	resolveErr error
	resolved   int
}

func (m *fakeMembers) Verify(_ context.Context, raw string) (authdomain.Claims, error) {
	if raw != validToken {
		return authdomain.Claims{}, authdomain.ErrInvalidAccessToken
	}
	return authdomain.Claims{Issuer: "https://idp", Subject: "ada"}, nil
}

func (m *fakeMembers) Resolve(_ context.Context, _ authdomain.Claims, tenantID, organizationID string) (authdomain.APIMember, error) {
	m.resolved++
	if m.resolveErr != nil {
		return authdomain.APIMember{}, m.resolveErr
	}
	return authdomain.APIMember{PrincipalID: "p", TenantID: tenantID, AccountID: testAccount, OrganizationID: organizationID}, nil
}

type fakeCollections struct {
	choices search.Choices
	err     error
}

func (c *fakeCollections) Choices(context.Context, search.Scope, string) (search.Choices, error) {
	return c.choices, c.err
}

type fakeRetriever struct {
	passages []retrieval.Passage
	err      error
	requests []retrieval.Request
}

func (r *fakeRetriever) Retrieve(_ context.Context, _ indexing.Scope, _ string, request retrieval.Request) ([]retrieval.Passage, error) {
	r.requests = append(r.requests, request)
	return r.passages, r.err
}

type harness struct {
	handler     *Handler
	members     *fakeMembers
	collections *fakeCollections
	retriever   *fakeRetriever
	logs        *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{members: &fakeMembers{}, collections: &fakeCollections{}, retriever: &fakeRetriever{}, logs: &bytes.Buffer{}}
	handler, err := New(Options{Members: h.members, Collections: h.collections, Retriever: h.retriever, Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
		RateLimit: 3, RateWindow: time.Minute, MaxBodyBytes: 4096, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = handler
	return h
}

func (h *harness) do(method, path, token, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	h.handler.ServeTenant(recorder, request, testTenant)
	return recorder
}

func collectionsPath(organization string) string {
	return "/api/v1/organizations/" + organization + "/collections"
}

func retrievePath(organization string) string {
	return "/api/v1/organizations/" + organization + "/retrieve"
}

func retrieveBody(query string, limit any) string {
	body := map[string]any{"query": query, "collection_id": testCollection}
	if limit != nil {
		body["limit"] = limit
	}
	encoded, _ := json.Marshal(body)
	return string(encoded)
}

func expectProblem(t *testing.T, name string, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if recorder.Code != status || recorder.Header().Get("Content-Type") != "application/problem+json" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s: %d %q %q, want %d", name, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Header().Get("Cache-Control"), status)
		return
	}
	var body problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Status != status || body.Code != code || body.Title == "" {
		t.Errorf("%s: problem %s, %v", name, recorder.Body.String(), err)
	}
	if strings.Contains(recorder.Body.String(), secret) {
		t.Errorf("%s: problem quotes content: %s", name, recorder.Body.String())
	}
}

func TestListCollectionsReturnsTheReadableOnes(t *testing.T) {
	h := newHarness(t)
	h.collections.choices = search.Choices{
		Sources:     []search.Source{{ID: "s", Name: "Archives"}},
		Collections: []search.Collection{{ID: testCollection, Name: "Contracts"}, {ID: "31111111-2222-4333-8444-555555555555", Name: "Policies"}},
	}
	recorder := h.do(http.MethodGet, collectionsPath(testOrganization), validToken, "")
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", recorder.Code, recorder.Header())
	}
	want := `{"collections":[{"id":"` + testCollection + `","name":"Contracts"},{"id":"31111111-2222-4333-8444-555555555555","name":"Policies"}]}` + "\n"
	if recorder.Body.String() != want {
		t.Fatalf("body = %s", recorder.Body.String())
	}
	h.collections.choices = search.Choices{}
	if body := h.do(http.MethodGet, collectionsPath(testOrganization), validToken, "").Body.String(); body != `{"collections":[]}`+"\n" {
		t.Fatalf("no readable collection = %s", body)
	}
}

func TestRetrieveReturnsThePassagesWithTheirReferences(t *testing.T) {
	h := newHarness(t)
	h.retriever.passages = []retrieval.Passage{{
		Text: "The travel policy.", Score: 0.031,
		Document:   retrieval.Document{ID: "d1", Name: "travel.md", Path: "policies/travel.md", Source: retrieval.Source{ID: "s1", Name: "Archives"}},
		Collection: retrieval.Collection{ID: testCollection, Name: "Policies"},
	}}
	recorder := h.do(http.MethodPost, retrievePath(testOrganization), validToken, retrieveBody("travel policy", nil))
	want := `{"passages":[{"text":"The travel policy.","score":0.031,"document":{"id":"d1","name":"travel.md","path":"policies/travel.md"},"source":{"id":"s1","name":"Archives"},"collection":{"id":"` + testCollection + `","name":"Policies"}}]}` + "\n"
	if recorder.Code != http.StatusOK || recorder.Body.String() != want || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", recorder.Code, recorder.Body.String())
	}
	// An omitted limit is the default.
	if got := h.retriever.requests[0]; got.Limit != indexing.DefaultRetrievalLimit || got.Query != "travel policy" || got.CollectionID != testCollection {
		t.Fatalf("request = %+v", got)
	}
	// No match is not an error.
	h.retriever.passages = nil
	if recorder := h.do(http.MethodPost, retrievePath(testOrganization), validToken, retrieveBody("travel", 8)); recorder.Code != http.StatusOK || recorder.Body.String() != `{"passages":[]}`+"\n" {
		t.Fatalf("no match = %d %s", recorder.Code, recorder.Body.String())
	}
	if got := h.retriever.requests[1].Limit; got != 8 {
		t.Fatalf("limit = %d", got)
	}
}

func TestRetrieveValidatesTheRequest(t *testing.T) {
	long := strings.Repeat("é", indexing.MaxRetrievalQueryLength)
	words := strings.TrimSpace(strings.Repeat("word ", indexing.MaxQueryWords+5))
	for name, tc := range map[string]struct {
		body  string
		valid bool
	}{
		"2000 code points":       {body: retrieveBody(long, nil), valid: true},
		"more than 16 words":     {body: retrieveBody(words, nil), valid: true},
		"limit 1":                {body: retrieveBody("travel", 1), valid: true},
		"limit 8":                {body: retrieveBody("travel", 8), valid: true},
		"2001 code points":       {body: retrieveBody(long+"é", nil)},
		"limit 0":                {body: retrieveBody("travel", 0)},
		"limit 9":                {body: retrieveBody("travel", 9)},
		"a fractional limit":     {body: retrieveBody("travel", 1.5)},
		"a control character":    {body: retrieveBody(secret+"\x00", nil)},
		"no letter or digit":     {body: retrieveBody("?!", nil)},
		"a blank query":          {body: retrieveBody("  ", nil)},
		"no query":               {body: `{"collection_id":"` + testCollection + `"}`},
		"no collection":          {body: `{"query":"travel"}`},
		"a malformed collection": {body: `{"query":"travel","collection_id":"contracts"}`},
		"an unknown member":      {body: `{"query":"travel","collection_id":"` + testCollection + `","extra":1}`},
		"trailing data":          {body: retrieveBody("travel", nil) + `{}`},
		"not JSON":               {body: `query=travel`},
		"a wrong type":           {body: `{"query":7,"collection_id":"` + testCollection + `"}`},
		"invalid UTF-8":          {body: `{"query":"` + secret + "\xff" + `","collection_id":"` + testCollection + `"}`},
		"an oversized body":      {body: retrieveBody(strings.Repeat("a", 5000), nil)},
		"an empty body":          {body: ``},
	} {
		h := newHarness(t)
		recorder := h.do(http.MethodPost, retrievePath(testOrganization), validToken, tc.body)
		if tc.valid {
			if recorder.Code != http.StatusOK {
				t.Errorf("%s: %d %s", name, recorder.Code, recorder.Body.String())
			}
			continue
		}
		expectProblem(t, name, recorder, http.StatusBadRequest, "invalid_query")
		if len(h.retriever.requests) != 0 {
			t.Errorf("%s reached the retrieval service", name)
		}
	}
}

func TestEveryErrorHasItsCodeAndStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		token, path, method, body string
		resolveErr, retrieveErr   error
		status                    int
		code                      string
	}{
		"no token":                 {path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), status: 401, code: "unauthorized"},
		"an invalid token":         {token: secret, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), status: 401, code: "unauthorized"},
		"a refused member":         {token: validToken, path: collectionsPath(testOrganization), method: http.MethodGet, resolveErr: authdomain.ErrAPIMemberRefused, status: 403, code: "forbidden"},
		"a malformed organization": {token: validToken, path: collectionsPath("home"), method: http.MethodGet, status: 400, code: "invalid_query"},
		"an unknown collection":    {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: fmt.Errorf("%w: %s", indexing.ErrUnknownCollection, secret), status: 404, code: "collection_not_found"},
		"too many documents":       {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: indexing.ErrTooManyDocuments, status: 422, code: "too_many_documents"},
		"embedding down":           {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: fmt.Errorf("%w: %s", indexing.ErrEmbeddingUnavailable, secret), status: 503, code: "unavailable"},
		"no embedder":              {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: indexing.ErrEmbeddingMisconfigured, status: 503, code: "unavailable"},
		"index down":               {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: indexing.ErrStorageUnavailable, status: 503, code: "unavailable"},
		"a deadline":               {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: context.DeadlineExceeded, status: 503, code: "unavailable"},
		"another failure":          {token: validToken, path: retrievePath(testOrganization), method: http.MethodPost, body: retrieveBody("travel", nil), retrieveErr: errors.New("the retrieval failed"), status: 500, code: "internal"},
		"a store failure":          {token: validToken, path: collectionsPath(testOrganization), method: http.MethodGet, resolveErr: errors.New("database down"), status: 500, code: "internal"},
		"an unknown resource":      {token: validToken, path: "/api/v1/organizations/" + testOrganization + "/search", method: http.MethodGet, status: 404, code: "not_found"},
		"another version":          {token: validToken, path: "/api/v2/organizations/" + testOrganization + "/collections", method: http.MethodGet, status: 404, code: "not_found"},
		"a wrong method":           {token: validToken, path: retrievePath(testOrganization), method: http.MethodGet, status: 405, code: "method_not_allowed"},
	} {
		h := newHarness(t)
		h.members.resolveErr, h.retriever.err = tc.resolveErr, tc.retrieveErr
		recorder := h.do(tc.method, tc.path, tc.token, tc.body)
		expectProblem(t, name, recorder, tc.status, tc.code)
		if tc.status == 401 && recorder.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: WWW-Authenticate = %q", name, recorder.Header().Get("WWW-Authenticate"))
		}
		if strings.Contains(h.logs.String(), secret) {
			t.Errorf("%s: logs quote content: %s", name, h.logs.String())
		}
	}
}

func TestTheBaseOriginAndUnknownHostsServeNoRoute(t *testing.T) {
	h := newHarness(t)
	recorder := httptest.NewRecorder()
	h.handler.ServeTenant(recorder, httptest.NewRequest(http.MethodGet, collectionsPath(testOrganization), nil), "")
	expectProblem(t, "no tenant", recorder, http.StatusNotFound, "not_found")
	recorder = httptest.NewRecorder()
	h.handler.Fail(recorder, httptest.NewRequest(http.MethodGet, collectionsPath(testOrganization), nil))
	expectProblem(t, "host failure", recorder, http.StatusInternalServerError, "internal")
	if h.members.resolved != 0 {
		t.Fatal("a member was resolved")
	}
}

func TestBearerTokenNeedsOneHeaderOfItsScheme(t *testing.T) {
	for name, values := range map[string][]string{
		"basic":       {"Basic " + validToken},
		"two headers": {"Bearer " + validToken, "Bearer " + validToken},
		"no token":    {"Bearer "},
		"no scheme":   {validToken},
	} {
		request := httptest.NewRequest(http.MethodGet, collectionsPath(testOrganization), nil)
		for _, value := range values {
			request.Header.Add("Authorization", value)
		}
		if _, ok := bearerToken(request); ok {
			t.Errorf("%s accepted", name)
		}
	}
	request := httptest.NewRequest(http.MethodGet, collectionsPath(testOrganization), nil)
	request.Header.Set("Authorization", "bearer "+validToken)
	if token, ok := bearerToken(request); !ok || token != validToken {
		t.Fatalf("lower-case scheme = %q, %v", token, ok)
	}
}

func TestTheRateLimitCountsEachMemberBeforeTheDatabase(t *testing.T) {
	h := newHarness(t)
	for range 3 {
		if recorder := h.do(http.MethodGet, collectionsPath(testOrganization), validToken, ""); recorder.Code != http.StatusOK {
			t.Fatalf("within the limit: %d", recorder.Code)
		}
	}
	recorder := h.do(http.MethodGet, collectionsPath(testOrganization), validToken, "")
	expectProblem(t, "over the limit", recorder, http.StatusTooManyRequests, "rate_limited")
	if retry := recorder.Header().Get("Retry-After"); retry == "" || retry == "0" {
		t.Fatalf("Retry-After = %q", retry)
	}
	if h.members.resolved != 3 {
		t.Fatalf("a request over the limit was resolved: %d", h.members.resolved)
	}
}

func TestLimiterWindows(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	limiter := newLimiter(2, time.Minute, func() time.Time { return now })
	for range 2 {
		if _, ok := limiter.allow("ada"); !ok {
			t.Fatal("refused within the limit")
		}
	}
	now = now.Add(20*time.Second + 500*time.Millisecond)
	if wait, ok := limiter.allow("ada"); ok || wait != 40 {
		t.Fatalf("over the limit = %d, %v", wait, ok)
	}
	if _, ok := limiter.allow("bob"); !ok {
		t.Fatal("another member shares the budget")
	}
	now = now.Add(40 * time.Second)
	if _, ok := limiter.allow("ada"); !ok {
		t.Fatal("a new window is still refused")
	}
	now = now.Add(2 * time.Minute)
	limiter.allow("eve")
	if _, ok := limiter.windows["bob"]; ok {
		t.Fatal("an expired window is kept")
	}
}

func TestAPanicAnswersAProblemWithoutItsValue(t *testing.T) {
	h := newHarness(t)
	handler, _ := New(Options{Members: h.members, Collections: panicking{}, Retriever: h.retriever, Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
		RateLimit: 3, RateWindow: time.Minute, MaxBodyBytes: 4096, Timeout: time.Second})
	request := httptest.NewRequest(http.MethodGet, collectionsPath(testOrganization), nil)
	request.Header.Set("Authorization", "Bearer "+validToken)
	recorder := httptest.NewRecorder()
	handler.ServeTenant(recorder, request, testTenant)
	expectProblem(t, "panic", recorder, http.StatusInternalServerError, "internal")
	if strings.Contains(h.logs.String(), secret) {
		t.Fatalf("logs quote the panic: %s", h.logs.String())
	}
}

type panicking struct{}

func (panicking) Choices(context.Context, search.Scope, string) (search.Choices, error) {
	panic(secret)
}

func TestNewNeedsItsPortsAndBounds(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("an API without ports was built")
	}
	if _, err := New(Options{Members: &fakeMembers{}, Collections: &fakeCollections{}, Retriever: &fakeRetriever{}}); err == nil {
		t.Fatal("an API without bounds was built")
	}
}
