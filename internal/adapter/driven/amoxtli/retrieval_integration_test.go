//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/collectionaccess"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
)

func passageIDs(found []domain.ScoredPassage) []string {
	ids := make([]string, len(found))
	for i, passage := range found {
		ids[i] = passage.DocumentID + "/" + passage.PassageID
	}
	return ids
}

// Fails if either ranking filtered after its limit: the unreadable document
// ranks first in it, so it would take the only place and the readable one
// would be cut, or leak.
func TestHybridSearchFiltersBothRankingsBeforeTheLimit(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		sibling := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		const secretText = "Quasar quasar quasar: the quasar survey of the quasar field."
		unreadable := domain.Document{ID: "secret", Passages: []domain.Passage{{ID: "p1", Text: secretText}}}
		readable := domain.Document{ID: "open", Passages: []domain.Passage{
			{ID: "p1", Text: "A note that mentions a quasar once, among many other words."},
			{ID: "p2", Text: "The second paragraph of the readable note."},
			{ID: "p3", Text: "The third paragraph of the readable note."},
		}}
		for _, document := range []domain.Document{unreadable, readable} {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
				t.Fatal(err)
			}
		}
		if err := fixture.adapter.Replace(ctx, sibling, testProfile, vectored(readable)); err != nil {
			t.Fatal(err)
		}
		dimension := testProfile.Model.Dimension

		// The vector ranking alone: no word of the query is indexed, and its
		// vector is the one of the unreadable passage.
		found, err := fixture.adapter.HybridSearch(ctx, scope, testProfile, "zzyzx", textVector(secretText, dimension), 1, []string{"open"})
		if err != nil || len(found) != 1 || found[0].DocumentID != "open" {
			t.Fatalf("vector ranking = %v, %v, want the readable document in the only place", passageIDs(found), err)
		}
		// The full-text ranking: the unreadable passage matches best, and
		// the vector points elsewhere.
		found, err = fixture.adapter.HybridSearch(ctx, scope, testProfile, "quasar", textVector("unrelated", dimension), 3, []string{"open"})
		if err != nil || len(found) == 0 || found[0].PassageID != "p1" || slices.Contains(passageIDs(found), "secret/p1") {
			t.Fatalf("full-text ranking = %v, %v", passageIDs(found), err)
		}
		// The limit counts passages, several of one document included.
		found, err = fixture.adapter.HybridSearch(ctx, scope, testProfile, "readable note", textVector("unrelated", dimension), 2, []string{"open"})
		if err != nil || len(found) != 2 || found[0].DocumentID != "open" || found[1].DocumentID != "open" || found[0].Score < found[1].Score {
			t.Fatalf("passage limit = %v, %v", passageIDs(found), err)
		}
		// Both documents readable: the unreadable one is first in both
		// rankings.
		found, err = fixture.adapter.HybridSearch(ctx, scope, testProfile, "quasar", textVector(secretText, dimension), 8, []string{"open", "secret"})
		if err != nil || len(found) == 0 || found[0].DocumentID != "secret" {
			t.Fatalf("search of both = %v, %v", passageIDs(found), err)
		}
		// The organization boundary holds whatever the filter names.
		found, err = fixture.adapter.HybridSearch(ctx, sibling, testProfile, "quasar", textVector(secretText, dimension), 8, []string{"secret"})
		if err != nil || len(found) != 0 {
			t.Fatalf("the sibling found %v, %v", passageIDs(found), err)
		}
		// The bound itself can be sent.
		full := make([]string, domain.MaxSearchDocuments-1)
		for i := range full {
			full[i] = fmt.Sprintf("doc-%d", i)
		}
		found, err = fixture.adapter.HybridSearch(ctx, scope, testProfile, "quasar", textVector("unrelated", dimension), 8, append(full, "open"))
		if err != nil || len(found) == 0 || slices.ContainsFunc(found, func(p domain.ScoredPassage) bool { return p.DocumentID != "open" }) {
			t.Fatalf("a full filter = %v, %v", passageIDs(found), err)
		}
		// The keyword search on the same index stays lexical: it embeds
		// nothing, so it works beside the hybrid index.
		if results, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", 10, []string{"open", "secret"}); err != nil || len(results) != 2 {
			t.Fatalf("keyword search = %v, %v", results, err)
		}
	})
}

// Fails if the vector ranking went through the HNSW index: the nearest
// chunks of the tenant schema are all unreadable, so a scan that collects its
// candidates and filters them afterwards returns too few or none. Sequential
// scans and sorts are made unattractive, which leads the planner to the HNSW
// index unless plain index scans are off; the query matches no word, so the
// vector ranking is alone.
func TestHybridSearchFindsAReadablePassageBehindManyNearerOnes(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		dimension := testProfile.Model.Dimension
		query := textVector("the query", dimension)
		for i := range 200 {
			vector := slices.Clone(query)
			vector[i%dimension] += 0.001 * float32(i+1)
			document := domain.Document{ID: fmt.Sprintf("near-%03d", i), Passages: []domain.Passage{{ID: "p1", Text: fmt.Sprintf("Unreadable passage %d.", i), Vector: vector}}}
			if err := fixture.adapter.Replace(ctx, scope, testProfile, document); err != nil {
				t.Fatal(err)
			}
		}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(domain.Document{ID: "far", Passages: []domain.Passage{{ID: "p1", Text: "The readable passage."}}})); err != nil {
			t.Fatal(err)
		}
		base := fixture.adapter.base.Copy()
		base.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		base.ConnConfig.RuntimeParams["enable_sort"] = "off"
		indexed, err := New(base, fixture.app)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(indexed.Close)
		found, err := indexed.HybridSearch(ctx, scope, testProfile, "zzyzx", query, 1, []string{"far"})
		if err != nil || len(found) != 1 || found[0].DocumentID != "far" {
			t.Fatalf("found %v, %v, want the readable passage", passageIDs(found), err)
		}
	})
}

// Fails if each ranking only went as deep as the limit: the passage second
// in both rankings fuses best, yet a depth of one would only see the first
// of each.
func TestHybridSearchFusesCandidatesBeyondTheLimit(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		dimension := testProfile.Model.Dimension
		query := textVector("the query", dimension)
		near := func(distance float32) []float32 {
			vector := slices.Clone(query)
			vector[0] += distance
			return vector
		}
		documents := []domain.Document{
			// First in the full-text ranking, far in the vector one.
			{ID: "words", Passages: []domain.Passage{{ID: "p1", Text: "Quasar quasar quasar: the quasar survey of the quasar field.", Vector: textVector("elsewhere", dimension)}}},
			// First in the vector ranking, absent from the full-text one.
			{ID: "vector", Passages: []domain.Passage{{ID: "p1", Text: "A passage without the word.", Vector: query}}},
			// Second in both.
			{ID: "both", Passages: []domain.Passage{{ID: "p1", Text: "A note that mentions a quasar once, among many other words.", Vector: near(0.01)}}},
		}
		for i := range 6 {
			documents = append(documents, domain.Document{ID: fmt.Sprintf("filler-%d", i), Passages: []domain.Passage{{ID: "p1", Text: fmt.Sprintf("Filler passage number %d.", i), Vector: near(0.5 + float32(i))}}})
		}
		ids := make([]string, len(documents))
		for i, document := range documents {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, document); err != nil {
				t.Fatal(err)
			}
			ids[i] = document.ID
		}
		found, err := fixture.adapter.HybridSearch(ctx, scope, testProfile, "quasar", query, 1, ids)
		if err != nil || len(found) != 1 || found[0].DocumentID != "both" {
			t.Fatalf("found %v, %v, want the passage second in both rankings", passageIDs(found), err)
		}
	})
}

// Fails if the fusion ignored the weights of the profile: at equal weights a
// passage first and third in the rankings beats one second in both, by a
// hair, while a heavier vector ranking puts the second one first.
func TestHybridSearchFollowsTheFusionWeightsOfTheProfile(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		french, ok := domain.LookupProfile("bekko-a25m-fr-384-v1")
		if !ok {
			t.Fatal("the French profile is not defined")
		}
		query := textVector("the query", testProfile.Model.Dimension)
		near := func(distance float32) []float32 {
			vector := slices.Clone(query)
			vector[0] += distance
			return vector
		}
		documents := []domain.Document{
			{ID: "words", Passages: []domain.Passage{{ID: "p1", Text: "Quasar quasar quasar: the quasar survey of the quasar field.", Vector: near(0.02)}}},
			{ID: "both", Passages: []domain.Passage{{ID: "p1", Text: "A note that mentions a quasar once, among many other words.", Vector: near(0.01)}}},
			{ID: "vector", Passages: []domain.Passage{{ID: "p1", Text: "A passage without the word.", Vector: query}}},
		}
		for _, tc := range []struct {
			profile domain.Profile
			first   string
		}{{testProfile, "words"}, {french, "both"}} {
			for _, document := range documents {
				if err := fixture.adapter.Replace(ctx, scope, tc.profile, document); err != nil {
					t.Fatal(err)
				}
			}
			found, err := fixture.adapter.HybridSearch(ctx, scope, tc.profile, "quasar", query, 3, []string{"words", "both", "vector"})
			if err != nil || len(found) != 3 || found[0].DocumentID != tc.first {
				t.Fatalf("%s: found %v, %v, want %s first", tc.profile.ID(), passageIDs(found), err, tc.first)
			}
		}
	})
}

// queryEmbedder stands for indecis-serve: it answers a query with the vector
// bound to it, else a vector derived from its text, and records each call.
type queryEmbedder struct {
	mu      sync.Mutex
	vectors map[string][]float32
	models  []domain.EmbeddingModel
	queries []string
	err     error
}

func (e *queryEmbedder) Embed(_ context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.models, e.queries = append(e.models, model), append(e.queries, texts...)
	if e.err != nil {
		return domain.Embeddings{}, e.err
	}
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		if vector, ok := e.vectors[text]; ok {
			vectors[i] = vector
		} else {
			vectors[i] = textVector(text, model.Dimension)
		}
	}
	return domain.Embeddings{Vectors: vectors}, nil
}

func (e *queryEmbedder) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queries)
}

// retrievalFixture retrieves through the whole chain: effective access, the
// Searcher with its embedder, this index adapter, the metadata store and the
// retrieval service.
type retrievalFixture struct {
	*keywordFixture
	embedder  *queryEmbedder
	retrieval *retrieval.Service
}

func eachRetrievalCluster(t *testing.T, test func(t *testing.T, f *retrievalFixture)) {
	eachCluster(t, func(t *testing.T, base *indexFixture) {
		access, err := collectionservice.NewAccess(persistence.NewCollectionStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		indexAccess, err := collectionaccess.New(access)
		if err != nil {
			t.Fatal(err)
		}
		embedder := &queryEmbedder{vectors: map[string][]float32{}}
		searcher, err := reindex.NewSearcher(persistence.NewReindexStore(base.app), base.adapter, indexAccess, embedder, []domain.Profile{testProfile})
		if err != nil {
			t.Fatal(err)
		}
		service, err := retrieval.New(searcher, persistence.NewRetrievalStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		test(t, &retrievalFixture{keywordFixture: &keywordFixture{indexFixture: base}, embedder: embedder, retrieval: service})
	})
}

func (f *retrievalFixture) retrieve(t *testing.T, org keywordOrganization, account, collection, query string, limit int) ([]retrieval.Passage, error) {
	t.Helper()
	return f.retrieval.Retrieve(context.Background(), org.scope, account, retrieval.Request{Query: query, CollectionID: collection, Limit: limit})
}

func retrievedPaths(found []retrieval.Passage) []string {
	paths := make([]string, len(found))
	for i, passage := range found {
		paths[i] = passage.Document.Path
	}
	return paths
}

const (
	catsText     = "Les chats dorment toute la journée sur le canapé du salon pendant que les enfants jouent dehors."
	protocolText = "The zephyrine protocol governs how the archive is opened."
	budgetText   = "The committee approved the quarterly budgets after a long discussion."
)

func TestRetrievalFindsByMeaningAndByExactTerm(t *testing.T) {
	eachRetrievalCluster(t, func(t *testing.T, f *retrievalFixture) {
		org := f.organization(t, f.newTenant(t))
		ids := f.index(t, org,
			keywordDocument{path: "fr/chats.txt", contentType: "text/plain", passages: []string{catsText}},
			keywordDocument{path: "en/protocol.txt", contentType: "text/plain", passages: []string{protocolText}},
			keywordDocument{path: "en/budget.txt", contentType: "text/plain", passages: []string{budgetText}},
		)
		dimension := testProfile.Model.Dimension

		// By meaning: no word in common, the vector of the query is close
		// to the passage about cats.
		const meaning = "Where do the felines nap all afternoon?"
		f.embedder.vectors[meaning] = textVector(catsText, dimension)
		found, err := f.retrieve(t, org, org.reader, org.collection, "  "+meaning+"\n", 1)
		if err != nil || len(found) != 1 || found[0].Document.Path != "fr/chats.txt" {
			t.Fatalf("by meaning = %v, %v", retrievedPaths(found), err)
		}
		// The passage carries its text and its references.
		first := found[0]
		if first.Text != catsText || first.Score <= 0 || first.Document.ID != ids["fr/chats.txt"] || first.Document.Name != "chats.txt" ||
			first.Document.Source.ID != org.source || first.Document.Source.Name != "Archives" ||
			first.Collection.ID != org.collection || first.Collection.Name != "Contracts" {
			t.Fatalf("passage = %+v", first)
		}
		// The trimmed query was embedded with the model of the profile.
		if f.embedder.models[0] != testProfile.Model || f.embedder.queries[0] != meaning {
			t.Fatalf("embedded %q with %v", f.embedder.queries[0], f.embedder.models[0])
		}

		// By exact term: the vector points to another passage, the word
		// is only in the protocol.
		f.embedder.vectors["zephyrine"] = textVector(budgetText, dimension)
		found, err = f.retrieve(t, org, org.reader, org.collection, "zephyrine", 2)
		if err != nil || !slices.Contains(retrievedPaths(found), "en/protocol.txt") {
			t.Fatalf("by exact term = %v, %v", retrievedPaths(found), err)
		}

		// A long natural-language query, beyond the keyword search bound,
		// and the default limit.
		long := "Could you please tell me, in a few words and with as much detail as the documents allow, " +
			"what the committee decided about the quarterly budgets after the long discussion?"
		if len(strings.Fields(long)) <= domain.MaxQueryWords {
			t.Fatalf("the long query holds only %d words", len(strings.Fields(long)))
		}
		found, err = f.retrieve(t, org, org.reader, org.collection, long, 0)
		if err != nil || len(found) != 3 || !slices.Contains(retrievedPaths(found), "en/budget.txt") {
			t.Fatalf("long query = %v, %v", retrievedPaths(found), err)
		}
		for i := 1; i < len(found); i++ {
			if found[i-1].Score < found[i].Score {
				t.Fatalf("passages out of order: %+v", found)
			}
		}
	})
}

func TestRetrievalOfAnEmptyOrUnreadableCollectionAsksNoModel(t *testing.T) {
	eachRetrievalCluster(t, func(t *testing.T, f *retrievalFixture) {
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		sibling := f.organization(t, tenantID)
		f.index(t, sibling, keywordDocument{path: "sibling.txt", contentType: "text/plain", passages: []string{protocolText}})

		// A readable collection with no document returns nothing.
		found, err := f.retrieve(t, org, org.reader, org.collection, "zephyrine", 6)
		if err != nil || found == nil || len(found) != 0 {
			t.Fatalf("empty collection = %#v, %v", found, err)
		}
		// A collection the member may not read, of another organization or
		// unknown, is not found, never the rest of the readable set.
		for name, collection := range map[string]string{"another organization": sibling.collection, "unknown": randomUUID(t)} {
			if found, err := f.retrieve(t, org, org.reader, collection, "zephyrine", 6); !errors.Is(err, domain.ErrUnknownCollection) || found != nil {
				t.Errorf("%s = %v, %v", name, found, err)
			}
		}
		if calls := f.embedder.calls(); calls != 0 {
			t.Fatalf("the embedding service was asked %d times", calls)
		}
		// An embedding service that cannot be reached is an explicit error.
		f.index(t, org, keywordDocument{path: "open.txt", contentType: "text/plain", passages: []string{protocolText}})
		f.embedder.err = fmt.Errorf("%w: connection refused", domain.ErrEmbeddingUnavailable)
		if found, err := f.retrieve(t, org, org.reader, org.collection, "zephyrine", 6); !errors.Is(err, domain.ErrEmbeddingUnavailable) || found != nil {
			t.Fatalf("embedding unavailable = %v, %v", found, err)
		}
	})
}

func TestRetrievalFindsNothingOutsideEffectiveAccess(t *testing.T) {
	eachRetrievalCluster(t, func(t *testing.T, f *retrievalFixture) {
		ctx := context.Background()
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		sibling := f.organization(t, tenantID)
		otherTenant := f.organization(t, f.newTenant(t))
		f.index(t, org,
			keywordDocument{path: "open.txt", contentType: "text/plain", passages: []string{protocolText}},
			keywordDocument{path: "closed.txt", contentType: "text/plain", passages: []string{"The zephyrine protocol, in no collection."}, unlinked: true},
		)
		exec := func(tenant, statement string, args ...any) {
			t.Helper()
			if err := f.asTenant(tenant, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, statement, args...)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		found, err := f.retrieve(t, org, org.reader, org.collection, "zephyrine", 8)
		if err != nil || !slices.Equal(retrievedPaths(found), []string{"open.txt"}) {
			t.Fatalf("the reader found %v, %v", retrievedPaths(found), err)
		}

		// An administrator of the organization without a grant reads
		// nothing.
		admin := randomUUID(t)
		exec(tenantID, `INSERT INTO users (id, tenant_id, email) VALUES ($1, $2, $3)`, admin, tenantID, admin+"@example.test")
		exec(tenantID, `INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role) VALUES ($1, $2, $3, 'admin')`, tenantID, org.scope.OrganizationID(), admin)
		t.Cleanup(func() {
			_ = f.asTenant(tenantID, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `DELETE FROM organization_memberships WHERE user_id = $1`, admin)
				if err == nil {
					_, err = tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, admin)
				}
				return err
			})
		})
		for name, account := range map[string]string{
			"a member without a grant":   org.stranger,
			"an administrator":           admin,
			"a member of the sibling":    sibling.reader,
			"a member of another tenant": otherTenant.reader,
		} {
			if found, err := f.retrieve(t, org, account, org.collection, "zephyrine", 8); !errors.Is(err, domain.ErrUnknownCollection) || found != nil {
				t.Errorf("%s = %v, %v", name, retrievedPaths(found), err)
			}
		}

		// A team grant reads while the team membership holds, and stops at
		// the next request once it is removed.
		team := randomUUID(t)
		exec(tenantID, `INSERT INTO teams (id, tenant_id, organization_id, slug, name) VALUES ($1, $2, $3, 'legal', 'Legal')`, team, tenantID, org.scope.OrganizationID())
		exec(tenantID, `INSERT INTO team_memberships (tenant_id, organization_id, team_id, user_id) VALUES ($1, $2, $3, $4)`, tenantID, org.scope.OrganizationID(), team, org.stranger)
		exec(tenantID, `INSERT INTO collection_grants (tenant_id, organization_id, collection_id, team_id) VALUES ($1, $2, $3, $4)`, tenantID, org.scope.OrganizationID(), org.collection, team)
		t.Cleanup(func() {
			_ = f.asTenant(tenantID, func(tx pgx.Tx) error {
				for _, statement := range []string{`DELETE FROM collection_grants WHERE team_id = $1`, `DELETE FROM team_memberships WHERE team_id = $1`, `DELETE FROM teams WHERE id = $1`} {
					if _, err := tx.Exec(ctx, statement, team); err != nil {
						return err
					}
				}
				return nil
			})
		})
		if found, err := f.retrieve(t, org, org.stranger, org.collection, "zephyrine", 8); err != nil || !slices.Equal(retrievedPaths(found), []string{"open.txt"}) {
			t.Fatalf("a team member found %v, %v", retrievedPaths(found), err)
		}
		exec(tenantID, `DELETE FROM team_memberships WHERE team_id = $1`, team)
		if found, err := f.retrieve(t, org, org.stranger, org.collection, "zephyrine", 8); !errors.Is(err, domain.ErrUnknownCollection) || found != nil {
			t.Fatalf("a removed team membership = %v, %v", retrievedPaths(found), err)
		}

		// A suspended organization is searched by nobody.
		exec(tenantID, `UPDATE organizations SET disabled_at = now() WHERE id = $1`, org.scope.OrganizationID())
		if found, err := f.retrieve(t, org, org.reader, org.collection, "zephyrine", 8); !errors.Is(err, domain.ErrUnknownCollection) || found != nil {
			t.Fatalf("a suspended organization = %v, %v", retrievedPaths(found), err)
		}
		exec(tenantID, `UPDATE organizations SET disabled_at = NULL WHERE id = $1`, org.scope.OrganizationID())

		// A revoked grant takes effect on the next request.
		exec(tenantID, `DELETE FROM collection_grants WHERE organization_id = $1 AND user_id = $2`, org.scope.OrganizationID(), org.reader)
		if found, err := f.retrieve(t, org, org.reader, org.collection, "zephyrine", 8); !errors.Is(err, domain.ErrUnknownCollection) || found != nil {
			t.Fatalf("a revoked grant = %v, %v", retrievedPaths(found), err)
		}
		// Only the first retrieval and the team member's reached the
		// embedding service.
		if calls := f.embedder.calls(); calls != 2 {
			t.Fatalf("the embedding service was asked %d times", calls)
		}
	})
}
