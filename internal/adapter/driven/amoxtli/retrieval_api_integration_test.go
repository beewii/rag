//go:build integration

package amoxtli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/collectionaccess"
	"github.com/beewii/rag/internal/adapter/driven/indexsearch"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/adapter/driving/retrievalapi"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	searchservice "github.com/beewii/rag/internal/core/search/service"
)

const apiIssuer = "https://idp.test"

// tokenVerifier stands for the OpenID Connect provider: a token is the
// identifier of the account it was issued for, with its verified email.
type tokenVerifier struct{}

func (tokenVerifier) VerifyAccessToken(_ context.Context, raw string) (authdomain.Claims, error) {
	if raw == "" || strings.Contains(raw, " ") {
		return authdomain.Claims{}, authdomain.ErrInvalidAccessToken
	}
	return authdomain.Claims{Issuer: apiIssuer, Subject: raw, Email: raw + "@example.test", EmailVerified: true}, nil
}

type apiFixture struct {
	*retrievalFixture
	api  *retrievalapi.Handler
	logs *bytes.Buffer
}

func eachAPICluster(t *testing.T, test func(t *testing.T, f *apiFixture)) {
	eachRetrievalCluster(t, func(t *testing.T, base *retrievalFixture) {
		access, err := collectionservice.NewAccess(persistence.NewCollectionStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		indexAccess, err := collectionaccess.New(access)
		if err != nil {
			t.Fatal(err)
		}
		searchAccess, err := collectionaccess.NewSearch(access)
		if err != nil {
			t.Fatal(err)
		}
		searcher, err := reindex.NewSearcher(persistence.NewReindexStore(base.app), base.adapter, indexAccess, base.embedder, []domain.Profile{testProfile})
		if err != nil {
			t.Fatal(err)
		}
		keywords, err := indexsearch.New(searcher)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := searchservice.New(searchAccess, persistence.NewSearchStore(base.app), keywords)
		if err != nil {
			t.Fatal(err)
		}
		retriever, err := retrieval.New(searcher, persistence.NewRetrievalStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		members, err := authservice.NewAPIMembers(tokenVerifier{}, persistence.NewUserStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		logs := &bytes.Buffer{}
		api, err := retrievalapi.New(retrievalapi.Options{Members: members, Collections: catalog, Retriever: retriever, Logger: slog.New(slog.NewTextHandler(logs, nil)),
			RateLimit: 100, RateWindow: time.Minute, MaxBodyBytes: 64 << 10, Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		test(t, &apiFixture{retrievalFixture: base, api: api, logs: logs})
	})
}

func (f *apiFixture) call(org keywordOrganization, account, method, action, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/api/v1/organizations/"+org.scope.OrganizationID()+"/"+action, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+account)
	recorder := httptest.NewRecorder()
	f.api.ServeTenant(recorder, request, org.scope.TenantID())
	return recorder
}

func retrieveJSON(collection, query string) string {
	body, _ := json.Marshal(map[string]any{"query": query, "collection_id": collection})
	return string(body)
}

func code(recorder *httptest.ResponseRecorder) string {
	var problem struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &problem)
	return fmt.Sprintf("%d %s", recorder.Code, problem.Code)
}

func TestRetrievalAPIServesOnlyWhatTheMemberMayRead(t *testing.T) {
	eachAPICluster(t, func(t *testing.T, f *apiFixture) {
		ctx := context.Background()
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		sibling := f.organization(t, tenantID)
		otherTenant := f.organization(t, f.newTenant(t))
		const secretQuery = "zephyrine confidential query"
		f.index(t, org,
			keywordDocument{path: "open.txt", contentType: "text/plain", passages: []string{protocolText}},
			keywordDocument{path: "closed.txt", contentType: "text/plain", passages: []string{"The zephyrine protocol, in no collection."}, unlinked: true},
		)
		t.Cleanup(func() {
			_ = f.asTenant(tenantID, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE users SET principal_id = NULL WHERE tenant_id = $1`, tenantID)
				return err
			})
		})

		// The reader lists its collection and retrieves from it; its account
		// is attached by the first request.
		recorder := f.call(org, org.reader, http.MethodGet, "collections", "")
		if recorder.Code != http.StatusOK || recorder.Body.String() != `{"collections":[{"id":"`+org.collection+`","name":"Contracts"}]}`+"\n" || recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("collections = %d %s", recorder.Code, recorder.Body.String())
		}
		recorder = f.call(org, org.reader, http.MethodPost, "retrieve", retrieveJSON(org.collection, secretQuery))
		var found struct {
			Passages []struct {
				Text     string `json:"text"`
				Document struct {
					Path string `json:"path"`
				} `json:"document"`
				Source struct {
					Name string `json:"name"`
				} `json:"source"`
			} `json:"passages"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &found); err != nil || recorder.Code != http.StatusOK || len(found.Passages) != 1 ||
			found.Passages[0].Document.Path != "open.txt" || found.Passages[0].Text != protocolText || found.Passages[0].Source.Name != "Archives" {
			t.Fatalf("retrieve = %d %s", recorder.Code, recorder.Body.String())
		}

		// A member without a grant reads no collection; others are refused.
		if recorder := f.call(org, org.stranger, http.MethodGet, "collections", ""); recorder.Body.String() != `{"collections":[]}`+"\n" {
			t.Fatalf("a member without a grant listed %s", recorder.Body.String())
		}
		for name, tc := range map[string]struct {
			account, method, action, body, want string
		}{
			"a member without a grant":    {account: org.stranger, method: http.MethodPost, action: "retrieve", body: retrieveJSON(org.collection, secretQuery), want: "404 collection_not_found"},
			"a collection of the sibling": {account: org.reader, method: http.MethodPost, action: "retrieve", body: retrieveJSON(sibling.collection, secretQuery), want: "404 collection_not_found"},
			"a member of the sibling":     {account: sibling.reader, method: http.MethodGet, action: "collections", want: "403 forbidden"},
			"a member of another tenant":  {account: otherTenant.reader, method: http.MethodGet, action: "collections", want: "403 forbidden"},
			"an invalid token":            {account: "not a token", method: http.MethodGet, action: "collections", want: "401 unauthorized"},
			"a query of no letter":        {account: org.reader, method: http.MethodPost, action: "retrieve", body: retrieveJSON(org.collection, "?!"), want: "400 invalid_query"},
		} {
			if got := code(f.call(org, tc.account, tc.method, tc.action, tc.body)); got != tc.want {
				t.Errorf("%s = %s, want %s", name, got, tc.want)
			}
		}

		// A readable collection with no indexed document answers no passage.
		empty := f.organization(t, tenantID)
		if recorder := f.call(empty, empty.reader, http.MethodPost, "retrieve", retrieveJSON(empty.collection, secretQuery)); recorder.Code != http.StatusOK || recorder.Body.String() != `{"passages":[]}`+"\n" {
			t.Fatalf("empty collection = %d %s", recorder.Code, recorder.Body.String())
		}

		// An embedding service that cannot be reached is unavailable, never
		// an empty success.
		f.embedder.err = fmt.Errorf("%w: refused for %s", domain.ErrEmbeddingUnavailable, secretQuery)
		if got := code(f.call(org, org.reader, http.MethodPost, "retrieve", retrieveJSON(org.collection, secretQuery))); got != "503 unavailable" {
			t.Fatalf("embedding down = %s", got)
		}
		f.embedder.err = nil

		// A revoked grant is refused at the next request.
		if err := f.asTenant(tenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM collection_grants WHERE organization_id = $1`, org.scope.OrganizationID())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := code(f.call(org, org.reader, http.MethodPost, "retrieve", retrieveJSON(org.collection, secretQuery))); got != "404 collection_not_found" {
			t.Fatalf("revoked grant = %s", got)
		}

		// No log line carries the query, a passage, a path or a token.
		for _, marker := range []string{secretQuery, "zephyrine", "open.txt", org.reader} {
			if strings.Contains(f.logs.String(), marker) {
				t.Fatalf("logs quote %q: %s", marker, f.logs.String())
			}
		}
	})
}
