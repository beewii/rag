package reindex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

type fakeStore struct {
	target        int
	organizations []Organization
	calls         []string
	complete      bool
	serving       int
	failOn        string
}

func (s *fakeStore) SetTarget(_ context.Context, storage int) error { s.target = storage; return nil }
func (s *fakeStore) Organizations(context.Context) ([]Organization, error) {
	return s.organizations, nil
}

func (s *fakeStore) call(name string, scope domain.Scope) error {
	s.calls = append(s.calls, name+" "+scope.OrganizationID()[:1])
	if name == s.failOn {
		return errors.New("store unavailable")
	}
	return nil
}

func (s *fakeStore) Start(_ context.Context, scope domain.Scope, storage int) error {
	return s.call(fmt.Sprintf("start %d", storage), scope)
}
func (s *fakeStore) Cancel(_ context.Context, scope domain.Scope) error {
	return s.call("cancel", scope)
}
func (s *fakeStore) Requeue(_ context.Context, scope domain.Scope, _ time.Duration) error {
	return s.call("requeue", scope)
}
func (s *fakeStore) Switch(_ context.Context, scope domain.Scope) (bool, error) {
	return s.complete, s.call("switch", scope)
}
func (s *fakeStore) Serving(context.Context, domain.Scope) (int, error) { return s.serving, nil }
func (s *fakeStore) Progress(context.Context, domain.Scope) (Progress, error) {
	return Progress{}, nil
}
func (s *fakeStore) Reindex(_ context.Context, scope domain.Scope, sourceID string) error {
	return s.call("reindex "+sourceID, scope)
}

type searchIndex struct {
	domain.Profile
	searched  []int
	documents []string
	limit     int
	results   []domain.SearchResult
	texts     []domain.PassageText
	// read records the profile and the passages of each passage read.
	read    []int
	readRef []domain.PassageRef
	// hybrid records the profile of each hybrid search, and the query,
	// vector, limit and documents of the last one.
	hybrid          []int
	hybridQuery     string
	hybridEmbedding []float32
	hybridLimit     int
	hybridDocuments []string
	passages        []domain.ScoredPassage
	hybridErr       error
}

func (i *searchIndex) HybridSearch(_ context.Context, _ domain.Scope, profile domain.Profile, query string, embedding []float32, limit int, documents []string) ([]domain.ScoredPassage, error) {
	i.hybrid = append(i.hybrid, profile.Storage)
	i.hybridQuery, i.hybridEmbedding, i.hybridLimit, i.hybridDocuments = query, embedding, limit, documents
	return i.passages, i.hybridErr
}

func (i *searchIndex) Passages(_ context.Context, _ domain.Scope, profile domain.Profile, refs []domain.PassageRef) ([]domain.PassageText, error) {
	i.read, i.readRef = append(i.read, profile.Storage), refs
	return i.texts, nil
}

func (i *searchIndex) Replace(context.Context, domain.Scope, domain.Profile, domain.Document) error {
	return nil
}
func (i *searchIndex) Delete(context.Context, domain.Scope, domain.Profile, string) error { return nil }
func (i *searchIndex) Apply(context.Context, domain.Scope, domain.Profile, domain.Fence, domain.Document) error {
	return nil
}
func (i *searchIndex) Search(_ context.Context, _ domain.Scope, profile domain.Profile, _ string, limit int, documents []string) ([]domain.SearchResult, error) {
	i.searched, i.documents, i.limit = append(i.searched, profile.Storage), documents, limit
	return i.results, nil
}

var first, _ = domain.LookupProfile("bekko-a25m-384-v1")

func profile(storage int) domain.Profile {
	p := first
	p.Name, p.Storage = fmt.Sprintf("p%d", storage), storage
	return p
}

func scope(t *testing.T, organization string) domain.Scope {
	t.Helper()
	s, err := domain.NewScope("0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10", organization)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newService(t *testing.T, store Store, index *searchIndex, target int) *Service {
	t.Helper()
	service, err := NewService(store, index, []domain.Profile{profile(1), profile(2), profile(3)}, profile(target), time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestReconcileFollowsTheTarget(t *testing.T) {
	a, b, c, d := "a1111111-2222-4333-8444-555555555555", "b1111111-2222-4333-8444-555555555555", "c1111111-2222-4333-8444-555555555555", "d1111111-2222-4333-8444-555555555555"
	store := &fakeStore{organizations: []Organization{
		{Scope: scope(t, a), State: State{Serving: 2}},              // serves the target: nothing to do
		{Scope: scope(t, b), State: State{Serving: 2, Building: 1}}, // serves the target again: cancel
		{Scope: scope(t, c), State: State{Serving: 1}},              // serves another: start
		{Scope: scope(t, d), State: State{Serving: 1, Building: 3}}, // builds a third: replace it
	}}
	service := newService(t, store, &searchIndex{}, 2)
	if err := service.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.target != 2 {
		t.Fatalf("target recorded = %d, want 2", store.target)
	}
	if got := strings.Join(store.calls, ","); got != "cancel b,start 2 c,start 2 d" {
		t.Fatalf("calls = %s", got)
	}
}

func TestReconcileSwitchesACompleteBuildOnly(t *testing.T) {
	a := "a1111111-2222-4333-8444-555555555555"
	store := &fakeStore{organizations: []Organization{{Scope: scope(t, a), State: State{Serving: 1, Building: 2}}}}
	service := newService(t, store, &searchIndex{}, 2)
	// A build in progress is requeued and checked, and started again never.
	for range 2 {
		if err := service.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(store.calls, ","); got != "requeue a,switch a,requeue a,switch a" {
		t.Fatalf("calls = %s", got)
	}
}

func TestReconcileGoesOnAfterAFailedOrganization(t *testing.T) {
	a, b := "a1111111-2222-4333-8444-555555555555", "b1111111-2222-4333-8444-555555555555"
	store := &fakeStore{failOn: "start 2", organizations: []Organization{
		{Scope: scope(t, a), State: State{Serving: 1}},
		{Scope: scope(t, b), State: State{Serving: 2, Building: 1}},
	}}
	err := newService(t, store, &searchIndex{}, 2).Reconcile(context.Background())
	if err == nil || !strings.Contains(err.Error(), a) {
		t.Fatalf("Reconcile() = %v, want the failure of %s", err, a)
	}
	if got := strings.Join(store.calls, ","); got != "start 2 a,cancel b" {
		t.Fatalf("calls = %s", got)
	}
}

func TestNewServiceNeedsItsTarget(t *testing.T) {
	if _, err := NewService(&fakeStore{}, &searchIndex{}, []domain.Profile{profile(1)}, profile(2), time.Hour, nil); err == nil {
		t.Fatal("a target outside the profiles in use was accepted")
	}
}
