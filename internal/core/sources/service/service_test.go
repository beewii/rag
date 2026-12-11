package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	sourceID     = "11111111-2222-4333-8444-555555555555"
)

var actor = domain.Actor{UserID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", RequestID: strings.Repeat("0", 32)}

func scope(t *testing.T) domain.Scope {
	t.Helper()
	s, err := domain.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeStore keeps one organization's sources in memory and records calls.
type fakeStore struct {
	sources     map[string]domain.Source
	credentials map[string]credential.Sealed
	calls       []string
	recorded    []domain.TestResult
	err         error
	// loadErr is what LoadCredential returns, such as a deleted owner.
	loadErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{sources: map[string]domain.Source{}, credentials: map[string]credential.Sealed{}}
}

func (f *fakeStore) ReplaceCredential(_ context.Context, _ domain.Scope, _ domain.Actor, id string, version time.Time, sealed credential.Sealed) (domain.Source, error) {
	f.calls = append(f.calls, "replace credential")
	current, ok := f.sources[id]
	if !ok {
		return domain.Source{}, domain.ErrNotFound
	}
	if !current.UpdatedAt.Equal(version) {
		return domain.Source{}, domain.ErrConflict
	}
	f.credentials[id] = sealed
	current.UpdatedAt, current.LastTest = current.UpdatedAt.Add(time.Second), nil
	at := current.UpdatedAt
	current.CredentialSetAt = &at
	f.sources[id] = current
	return current, nil
}

func (f *fakeStore) LoadCredential(_ context.Context, _ domain.Scope, id string) (credential.Sealed, error) {
	f.calls = append(f.calls, "load credential")
	if f.loadErr != nil {
		return credential.Sealed{}, f.loadErr
	}
	sealed, ok := f.credentials[id]
	if !ok {
		return credential.Sealed{}, domain.ErrCredentialMissing
	}
	return sealed, nil
}

func (f *fakeStore) List(_ context.Context, _ domain.Scope) ([]domain.Source, error) {
	f.calls = append(f.calls, "list")
	var items []domain.Source
	for _, item := range f.sources {
		items = append(items, item)
	}
	return items, f.err
}

func (f *fakeStore) Get(_ context.Context, _ domain.Scope, id string) (domain.Source, error) {
	f.calls = append(f.calls, "get")
	item, ok := f.sources[id]
	if !ok {
		return domain.Source{}, domain.ErrNotFound
	}
	return item, nil
}

func (f *fakeStore) Create(_ context.Context, _ domain.Scope, _ domain.Actor, item domain.Source) (domain.Source, error) {
	f.calls = append(f.calls, "create")
	if f.err != nil {
		return domain.Source{}, f.err
	}
	// The first source gets sourceID, the next ones their own identifier.
	item.ID, item.UpdatedAt = sourceID, time.Unix(100, 0)
	if len(f.sources) > 0 {
		item.ID = fmt.Sprintf("11111111-2222-4333-8444-%012d", len(f.sources))
	}
	f.sources[item.ID] = item
	return item, nil
}

func (f *fakeStore) Update(_ context.Context, _ domain.Scope, _ domain.Actor, item domain.Source, version time.Time) (domain.Source, error) {
	f.calls = append(f.calls, "update")
	current, ok := f.sources[item.ID]
	if !ok {
		return domain.Source{}, domain.ErrNotFound
	}
	if !current.UpdatedAt.Equal(version) {
		return domain.Source{}, domain.ErrConflict
	}
	item.UpdatedAt = current.UpdatedAt.Add(time.Second)
	item.LastTest = current.LastTest
	f.sources[item.ID] = item
	return item, nil
}

func (f *fakeStore) Delete(_ context.Context, _ domain.Scope, _ domain.Actor, id string) error {
	f.calls = append(f.calls, "delete")
	delete(f.sources, id)
	return nil
}

func (f *fakeStore) RecordTest(_ context.Context, _ domain.Scope, id string, version time.Time, result domain.TestResult) error {
	f.calls = append(f.calls, "record")
	current, ok := f.sources[id]
	if !ok {
		return domain.ErrNotFound
	}
	if !current.UpdatedAt.Equal(version) {
		return domain.ErrConflict
	}
	f.recorded = append(f.recorded, result)
	current.LastTest = &result
	f.sources[id] = current
	return nil
}

// fakeConnector serves a listing of numbered items and reads their names
// back as content.
type fakeConnector struct {
	outcome  domain.TestOutcome
	items    int
	deadline bool
	// during runs inside Test, as a concurrent request would.
	during func()
	// tests counts the calls of Test; secrets keeps what each received.
	tests   int
	secrets []domain.Credential
}

var _ driven.Connector = (*fakeConnector)(nil)

func (f *fakeConnector) Capabilities() domain.Capabilities { return domain.Capabilities{} }

func (f *fakeConnector) Test(ctx context.Context, _ domain.Scope, _ domain.Source, secret domain.Credential) domain.TestOutcome {
	f.tests++
	f.secrets = append(f.secrets, secret)
	_, f.deadline = ctx.Deadline()
	if f.during != nil {
		f.during()
	}
	return f.outcome
}

func (f *fakeConnector) Discover(ctx context.Context, _ domain.Scope, _ domain.Source, _ domain.Credential, cursor string, limit int) (domain.Page, error) {
	if err := ctx.Err(); err != nil {
		return domain.Page{}, err
	}
	start := 0
	if cursor != "" {
		var err error
		if start, err = strconv.Atoi(cursor); err != nil {
			return domain.Page{}, errors.New("unknown cursor")
		}
	}
	page := domain.Page{}
	for n := start; n < f.items && len(page.Items) < limit; n++ {
		page.Items = append(page.Items, domain.Item{ID: "item-" + strconv.Itoa(n), Name: "item-" + strconv.Itoa(n), Version: "v1"})
	}
	if next := start + len(page.Items); next < f.items {
		page.Next = strconv.Itoa(next)
	}
	return page, nil
}

func (f *fakeConnector) Open(ctx context.Context, _ domain.Scope, _ domain.Source, _ domain.Credential, itemID string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader(itemID)), nil
}

func draft() domain.Source {
	return domain.Source{Provider: domain.ProviderS3, Name: "Archives",
		S3: &domain.S3Location{Endpoint: "https://s3.example.com", Bucket: "archives"}}
}

const canary = "canary-wJalrXUtnFEMI-K7MDENG"

func testKeyring(t *testing.T) *credential.Keyring {
	t.Helper()
	k, err := credential.NewKeyring("test", map[string][]byte{"test": []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func secret() domain.Credential {
	return domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: canary}}
}

func newSources(t *testing.T, store *fakeStore, connector *fakeConnector) *Sources {
	t.Helper()
	sources, err := New(store, testKeyring(t), map[domain.Provider]driven.Connector{domain.ProviderS3: connector}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

// declareWithCredential declares a source and saves its credential.
func declareWithCredential(t *testing.T, sources *Sources) domain.Source {
	t.Helper()
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, draft())
	if err != nil {
		t.Fatal(err)
	}
	updated, err := sources.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, secret())
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func TestNewRefusesAnUnusableConfiguration(t *testing.T) {
	store := newFakeStore()
	if _, err := New(nil, nil, nil, nil, time.Second); err == nil {
		t.Fatal("a nil store was accepted")
	}
	if _, err := New(store, nil, nil, nil, 0); err == nil {
		t.Fatal("a zero test timeout was accepted")
	}
	if _, err := New(store, nil, map[domain.Provider]driven.Connector{"ftp": &fakeConnector{}}, nil, time.Second); err == nil {
		t.Fatal("an unknown provider was accepted")
	}
	if _, err := New(store, nil, map[domain.Provider]driven.Connector{domain.ProviderSMB: nil}, nil, time.Second); err == nil {
		t.Fatal("a nil connector was accepted")
	}
}

func TestProvidersListsTheServedOnes(t *testing.T) {
	sources := newSources(t, newFakeStore(), &fakeConnector{})
	if got := sources.Providers(); !slices.Equal(got, []domain.Provider{domain.ProviderS3}) {
		t.Fatalf("providers = %v", got)
	}
}

func TestDeclareStoresAnActiveNormalizedSource(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	item := draft()
	item.Name, item.State, item.ID = "  Archives ", domain.StateDisabled, "ignored"
	item.LastTest = &domain.TestResult{Outcome: domain.TestSucceeded}
	created, err := sources.Declare(context.Background(), scope(t), actor, item)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != sourceID || created.Name != "Archives" || created.State != domain.StateActive || created.LastTest != nil {
		t.Fatalf("created = %+v", created)
	}
}

func TestDeclareRefusesBeforeTheStore(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	ctx := context.Background()
	if _, err := sources.Declare(ctx, domain.Scope{}, actor, draft()); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("no scope = %v", err)
	}
	if _, err := sources.Declare(ctx, scope(t), domain.Actor{}, draft()); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("no actor = %v", err)
	}
	invalid := draft()
	invalid.S3.Bucket = "No"
	if _, err := sources.Declare(ctx, scope(t), actor, invalid); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("invalid source = %v", err)
	}
	smb := domain.Source{Provider: domain.ProviderSMB, Name: "Share", SMB: &domain.SMBLocation{Host: "files", Share: "docs"}}
	if _, err := sources.Declare(ctx, scope(t), actor, smb); !errors.Is(err, domain.ErrProviderUnavailable) {
		t.Fatalf("unserved provider = %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("refused input reached the store: %v", store.calls)
	}
}

func TestEditKeepsTheProviderAndTheState(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, draft())
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := sources.SetState(ctx, scope(t), actor, created.ID, domain.StateDisabled)
	if err != nil {
		t.Fatal(err)
	}
	change := draft()
	change.ID, change.Name, change.State, change.UpdatedAt = created.ID, "Renamed", domain.StateActive, disabled.UpdatedAt
	edited, err := sources.Edit(ctx, scope(t), actor, change)
	if err != nil {
		t.Fatal(err)
	}
	if edited.Name != "Renamed" || edited.State != domain.StateDisabled {
		t.Fatalf("edited = %+v, want the new name and the disabled state", edited)
	}
	other := domain.Source{ID: created.ID, Provider: domain.ProviderSMB, Name: "Share", SMB: &domain.SMBLocation{Host: "files", Share: "docs"}, UpdatedAt: edited.UpdatedAt}
	if _, err := sources.Edit(ctx, scope(t), actor, other); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("provider change = %v, want ErrInvalidSource", err)
	}
	missing := draft()
	missing.ID, missing.UpdatedAt = "22222222-2222-4333-8444-555555555555", edited.UpdatedAt
	if _, err := sources.Edit(ctx, scope(t), actor, missing); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("absent source = %v, want ErrNotFound", err)
	}
	unversioned := draft()
	unversioned.ID = created.ID
	if _, err := sources.Edit(ctx, scope(t), actor, unversioned); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("edit without a version = %v, want ErrInvalidSource", err)
	}
}

// Two administrators open the same source; the second submits a form read
// before the first saved. The second edit must not restore what it saw.
func TestStaleEditNeverOverwritesANewerConfiguration(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, draft())
	if err != nil {
		t.Fatal(err)
	}
	first, second := created, created
	location := *first.S3
	location.Bucket = "moved-archives"
	first.S3 = &location
	saved, err := sources.Edit(ctx, scope(t), actor, first)
	if err != nil {
		t.Fatal(err)
	}
	second.Name = "Renamed"
	if _, err := sources.Edit(ctx, scope(t), actor, second); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale edit = %v, want ErrConflict", err)
	}
	if kept := store.sources[created.ID]; kept.S3.Bucket != "moved-archives" || kept.Name != saved.Name {
		t.Fatalf("kept = %+v %+v, want the first edit", kept, *kept.S3)
	}
}

func TestSetStateRefusesAnUnknownState(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	if _, err := sources.SetState(context.Background(), scope(t), actor, sourceID, "paused"); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("unknown state = %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("refused input reached the store: %v", store.calls)
	}
}

func TestRemoveValidatesItsInput(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	if err := sources.Remove(context.Background(), scope(t), actor, "not-a-uuid"); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("invalid identifier = %v", err)
	}
	if err := sources.Remove(context.Background(), scope(t), actor, sourceID); err != nil {
		t.Fatalf("absent source = %v", err)
	}
	if !slices.Equal(store.calls, []string{"delete"}) {
		t.Fatalf("calls = %v", store.calls)
	}
}

func TestTestConnectionKeepsTheClassifiedOutcome(t *testing.T) {
	store := newFakeStore()
	connector := &fakeConnector{outcome: domain.TestCredentialRefused}
	sources := newSources(t, store, connector)
	ctx := context.Background()
	created := declareWithCredential(t, sources)
	result, err := sources.TestConnection(ctx, scope(t), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != domain.TestCredentialRefused || result.TestedAt.IsZero() || !connector.deadline {
		t.Fatalf("result = %+v, test bounded=%t", result, connector.deadline)
	}
	if stored := store.sources[created.ID].LastTest; stored == nil || *stored != result {
		t.Fatalf("stored result = %+v", stored)
	}

	// An outcome outside the closed set is kept as a failure.
	connector.outcome = "timeout"
	if result, err := sources.TestConnection(ctx, scope(t), created.ID); err != nil || result.Outcome != domain.TestFailed {
		t.Fatalf("unclassified outcome = %+v, %v", result, err)
	}
}

func TestTestConnectionOfASourceEditedMeanwhileIsAConflict(t *testing.T) {
	store := newFakeStore()
	connector := &fakeConnector{outcome: domain.TestSucceeded}
	sources := newSources(t, store, connector)
	ctx := context.Background()
	created := declareWithCredential(t, sources)
	connector.during = func() {
		change := draft()
		change.ID, change.Name, change.UpdatedAt = created.ID, "Edited meanwhile", created.UpdatedAt
		if _, err := sources.Edit(ctx, scope(t), actor, change); err != nil {
			t.Error(err)
		}
	}
	if _, err := sources.TestConnection(ctx, scope(t), created.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("test across an edit = %v, want ErrConflict", err)
	}
	if store.sources[created.ID].LastTest != nil {
		t.Fatal("a result of the previous configuration was kept")
	}
}

func TestTestConnectionRecordsAfterTheRequestEnds(t *testing.T) {
	store := newFakeStore()
	ctx, cancel := context.WithCancel(context.Background())
	connector := &fakeConnector{outcome: domain.TestUnreachable, during: cancel}
	sources := newSources(t, store, connector)
	created := declareWithCredential(t, sources)
	if _, err := sources.TestConnection(ctx, scope(t), created.ID); err != nil {
		t.Fatalf("test of a canceled request: %v", err)
	}
	if len(store.recorded) != 1 {
		t.Fatal("the result of a canceled request was dropped")
	}
}

// The port contract, exercised on the fake: pagination with an opaque cursor,
// a bounded page, and a stream the caller closes.
func TestFakeConnectorSatisfiesTheContract(t *testing.T) {
	connector := &fakeConnector{items: 5}
	ctx := context.Background()
	var ids []string
	cursor := ""
	for {
		page, err := connector.Discover(ctx, domain.Scope{}, draft(), secret(), cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) > 2 {
			t.Fatalf("page of %d items, limit 2", len(page.Items))
		}
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(ids) != 5 {
		t.Fatalf("discovered %v", ids)
	}
	reader, err := connector.Open(ctx, domain.Scope{}, draft(), secret(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(reader)
	if err != nil || string(content) != ids[0] || reader.Close() != nil {
		t.Fatalf("content = %q, %v", content, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := connector.Open(canceled, domain.Scope{}, draft(), secret(), ids[0]); !errors.Is(err, context.Canceled) {
		t.Fatalf("open with a canceled context = %v", err)
	}
	if connector.Capabilities() != (domain.Capabilities{}) {
		t.Fatal("the fake declares no optional capability")
	}
}

func TestSetCredentialSealsForItsSource(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, draft())
	if err != nil {
		t.Fatal(err)
	}
	updated, err := sources.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, secret())
	if err != nil {
		t.Fatal(err)
	}
	if updated.CredentialSetAt == nil || !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated = %+v, want a credential date and a new version", updated)
	}
	sealed := store.credentials[created.ID]
	if sealed.KeyID != "test" || strings.Contains(string(sealed.Ciphertext), canary) {
		t.Fatalf("stored record = %+v", sealed)
	}
	if opened, err := testKeyring(t).Open(scope(t), created.ID, sealed); err != nil || opened.S3.SecretAccessKey != canary {
		t.Fatalf("the record does not open for its source: %v", err)
	}
	if _, err := sources.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, secret()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("credential on a stale version = %v, want ErrConflict", err)
	}
}

func TestSetCredentialRefusesBeforeTheStore(t *testing.T) {
	store := newFakeStore()
	sources := newSources(t, store, &fakeConnector{})
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, draft())
	if err != nil {
		t.Fatal(err)
	}
	store.calls = nil
	smb := domain.Credential{Provider: domain.ProviderSMB, SMB: &domain.SMBCredential{Username: "reader", Password: canary}}
	if _, err := sources.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, smb); !errors.Is(err, domain.ErrInvalidCredential) || strings.Contains(err.Error(), canary) {
		t.Fatalf("credential of another provider = %v", err)
	}
	if _, err := sources.SetCredential(ctx, scope(t), actor, created.ID, time.Time{}, secret()); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("credential without a version = %v", err)
	}
	for _, call := range store.calls {
		if call == "replace credential" {
			t.Fatal("a refused credential reached the store")
		}
	}

	keyless, err := New(store, nil, map[domain.Provider]driven.Connector{domain.ProviderS3: &fakeConnector{}}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if keyless.CredentialsAvailable() || !sources.CredentialsAvailable() {
		t.Fatalf("CredentialsAvailable() = %v without a key and %v with one", keyless.CredentialsAvailable(), sources.CredentialsAvailable())
	}
	if _, err := keyless.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, secret()); !errors.Is(err, domain.ErrCredentialUnavailable) {
		t.Fatalf("credential without a key = %v", err)
	}
	if _, err := keyless.TestConnection(ctx, scope(t), created.ID); !errors.Is(err, domain.ErrCredentialUnavailable) {
		t.Fatalf("test without a key = %v", err)
	}
	if _, err := keyless.Declare(ctx, scope(t), actor, func() domain.Source { d := draft(); d.Name = "Keyless"; return d }()); err != nil {
		t.Fatalf("sources work without a key: %v", err)
	}
}

// The connector receives the credential of the source it dials, and nothing
// is dialed when the credential cannot be used.
func TestTestConnectionHandsTheConnectorItsOwnCredential(t *testing.T) {
	store := newFakeStore()
	connector := &fakeConnector{outcome: domain.TestSucceeded}
	sources := newSources(t, store, connector)
	ctx := context.Background()
	created := declareWithCredential(t, sources)
	if _, err := sources.TestConnection(ctx, scope(t), created.ID); err != nil {
		t.Fatal(err)
	}
	if connector.tests != 1 || connector.secrets[0].S3 == nil || connector.secrets[0].S3.SecretAccessKey != canary {
		t.Fatalf("the connector got %d tests with %v", connector.tests, connector.secrets)
	}

	other, err := sources.Declare(ctx, scope(t), actor, func() domain.Source { d := draft(); d.Name = "Without credential"; return d }())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		prepare func()
		want    error
	}{
		"missing credential": {func() {}, domain.ErrCredentialMissing},
		"deleted owner":      {func() { store.loadErr = domain.ErrOwnerDeleted }, domain.ErrOwnerDeleted},
		"record of another source": {func() {
			store.loadErr = nil
			store.credentials[other.ID] = store.credentials[created.ID]
		}, domain.ErrCredentialUnreadable},
	}
	for _, name := range []string{"missing credential", "deleted owner", "record of another source"} {
		c := cases[name]
		c.prepare()
		before := connector.tests
		_, err := sources.TestConnection(ctx, scope(t), other.ID)
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), canary) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if connector.tests != before {
			t.Errorf("%s: the connector was dialed", name)
		}
	}
}
