// Package service holds the use cases of sources: declare, list, edit, enable
// or disable, remove, and test the connection of a source.
package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// Sources runs the use cases of one deployment. It checks no permission: the
// driving adapter has already proven that the actor manages the sources of
// the organization in the scope.
type Sources struct {
	store       driven.Store
	keyring     *credential.Keyring
	connectors  map[domain.Provider]driven.Connector
	plugins     driven.PluginConnectors
	testTimeout time.Duration
	now         func() time.Time
}

// New builds the use cases over a store, the credential keyring, and the
// connectors of the providers the deployment serves. A nil keyring is a
// deployment without a credential key: sources still work, and saving or
// using a credential is ErrCredentialUnavailable. plugins lists what the
// connector plugins offer; it comes with the connector of plugin sources,
// and both are absent from a deployment without plugins. A connection test
// lasts at most testTimeout.
func New(store driven.Store, keyring *credential.Keyring, connectors map[domain.Provider]driven.Connector, plugins driven.PluginConnectors, testTimeout time.Duration) (*Sources, error) {
	if store == nil {
		return nil, errors.New("sources need a store")
	}
	if testTimeout <= 0 {
		return nil, errors.New("sources need a positive connection test timeout")
	}
	served := make(map[domain.Provider]driven.Connector, len(connectors))
	for provider, connector := range connectors {
		if _, err := domain.ParseProvider(string(provider)); err != nil || connector == nil {
			return nil, fmt.Errorf("sources: no usable connector for provider %q", provider)
		}
		served[provider] = connector
	}
	if _, ok := served[domain.ProviderPlugin]; ok != (plugins != nil) {
		return nil, errors.New("sources: the connector of plugin sources and the listing of connector plugins come together")
	}
	return &Sources{store: store, keyring: keyring, connectors: served, plugins: plugins, testTimeout: testTimeout, now: time.Now}, nil
}

// PluginConnectors lists the connector plugins that serve the organization
// and the locations each offers it. It is empty in a deployment without
// plugins.
func (s *Sources) PluginConnectors(ctx context.Context, scope domain.Scope) ([]domain.PluginConnector, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if s.plugins == nil {
		return nil, nil
	}
	connectors, err := s.plugins.PluginConnectors(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list connector plugins: %w", err)
	}
	return connectors, nil
}

// offered replaces the plugin location of item with the one its plugin
// offers the organization under the same reference, label included. Only
// that plugin is asked. A location it does not offer is ErrInvalidSource: a
// source never names a place its plugin did not issue for the organization.
// A plugin that cannot be asked is ErrProviderUnavailable.
func (s *Sources) offered(ctx context.Context, scope domain.Scope, item domain.Source) (domain.Source, error) {
	if item.Provider != domain.ProviderPlugin || item.Plugin == nil {
		return item, nil
	}
	if s.plugins == nil {
		return domain.Source{}, domain.ErrProviderUnavailable
	}
	locations, err := s.plugins.PluginLocations(ctx, scope, item.Plugin.Plugin)
	if err != nil {
		return domain.Source{}, fmt.Errorf("list plugin locations: %w", err)
	}
	for _, location := range locations {
		if location.Reference == item.Plugin.Reference {
			item.Plugin = &location
			return item, nil
		}
	}
	return domain.Source{}, fmt.Errorf("%w: its plugin does not offer this location", domain.ErrInvalidSource)
}

// Providers lists the providers a source can be declared for, in a stable
// order.
func (s *Sources) Providers() []domain.Provider {
	var providers []domain.Provider
	for _, provider := range domain.Providers() {
		if _, ok := s.connectors[provider]; ok {
			providers = append(providers, provider)
		}
	}
	return providers
}

// CredentialsAvailable reports whether the deployment holds a credential key,
// without which no credential can be saved or used.
func (s *Sources) CredentialsAvailable() bool { return s.keyring != nil }

func (s *Sources) List(ctx context.Context, scope domain.Scope) ([]domain.Source, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	items, err := s.store.List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	return items, nil
}

func (s *Sources) Source(ctx context.Context, scope domain.Scope, id string) (domain.Source, error) {
	if err := scope.Validate(); err != nil {
		return domain.Source{}, err
	}
	if err := domain.ValidateID(id); err != nil {
		return domain.Source{}, err
	}
	item, err := s.store.Get(ctx, scope, id)
	if err != nil {
		return domain.Source{}, fmt.Errorf("read source: %w", err)
	}
	return item, nil
}

// Declare stores a new active source. Its identifier, state, test result and
// version come from the store, whatever the draft holds. A plugin source
// names the plugin and the reference of a location the plugin offers the
// organization, whose label the plugin gives.
func (s *Sources) Declare(ctx context.Context, scope domain.Scope, actor domain.Actor, draft domain.Source) (domain.Source, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Source{}, err
	}
	draft.ID, draft.State, draft.LastTest, draft.UpdatedAt = "", domain.StateActive, nil, time.Time{}
	draft, err := s.offered(ctx, scope, draft)
	if err != nil {
		return domain.Source{}, err
	}
	item, err := domain.Normalize(draft)
	if err != nil {
		return domain.Source{}, err
	}
	if _, ok := s.connectors[item.Provider]; !ok {
		return domain.Source{}, domain.ErrProviderUnavailable
	}
	created, err := s.store.Create(ctx, scope, actor, item)
	if err != nil {
		return domain.Source{}, fmt.Errorf("declare source: %w", err)
	}
	return created, nil
}

// Edit replaces the name and the location of a source, keeping its provider
// and its state. A plugin source takes a location its plugin offers. change.UpdatedAt is the version the edit is based on, the one
// the person saw: a source changed since is ErrConflict, so a stale form never
// overwrites a newer configuration.
func (s *Sources) Edit(ctx context.Context, scope domain.Scope, actor domain.Actor, change domain.Source) (domain.Source, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Source{}, err
	}
	if err := domain.ValidateID(change.ID); err != nil {
		return domain.Source{}, err
	}
	if change.UpdatedAt.IsZero() {
		return domain.Source{}, fmt.Errorf("%w: an edit names the version it is based on", domain.ErrInvalidSource)
	}
	current, err := s.store.Get(ctx, scope, change.ID)
	if err != nil {
		return domain.Source{}, fmt.Errorf("edit source: %w", err)
	}
	if change.Provider != current.Provider {
		return domain.Source{}, fmt.Errorf("%w: the provider of a source never changes", domain.ErrInvalidSource)
	}
	if current.Plugin != nil && change.Plugin != nil && change.Plugin.Plugin == current.Plugin.Plugin && change.Plugin.Reference == current.Plugin.Reference {
		// A kept location needs no answer from its plugin, so a source
		// whose plugin is away can still be renamed.
		kept := *current.Plugin
		change.Plugin = &kept
	} else if change, err = s.offered(ctx, scope, change); err != nil {
		return domain.Source{}, err
	}
	version := change.UpdatedAt
	change.State, change.LastTest = current.State, nil
	return s.update(ctx, scope, actor, change, version, "edit source")
}

// SetState enables or disables a source, keeping its configuration. A source
// changed by another request since it was read here is ErrConflict.
func (s *Sources) SetState(ctx context.Context, scope domain.Scope, actor domain.Actor, id string, state domain.State) (domain.Source, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Source{}, err
	}
	if err := domain.ValidateID(id); err != nil {
		return domain.Source{}, err
	}
	if _, err := domain.ParseState(string(state)); err != nil {
		return domain.Source{}, err
	}
	current, err := s.store.Get(ctx, scope, id)
	if err != nil {
		return domain.Source{}, fmt.Errorf("change source state: %w", err)
	}
	version := current.UpdatedAt
	current.State, current.LastTest = state, nil
	return s.update(ctx, scope, actor, current, version, "change source state")
}

func (s *Sources) update(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Source, version time.Time, operation string) (domain.Source, error) {
	item, err := domain.Normalize(item)
	if err != nil {
		return domain.Source{}, err
	}
	updated, err := s.store.Update(ctx, scope, actor, item, version)
	if err != nil {
		return domain.Source{}, fmt.Errorf("%s: %w", operation, err)
	}
	return updated, nil
}

// Remove deletes a source. Removing an absent source succeeds.
func (s *Sources) Remove(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error {
	if err := validate(scope, actor); err != nil {
		return err
	}
	if err := domain.ValidateID(id); err != nil {
		return err
	}
	if err := s.store.Delete(ctx, scope, actor, id); err != nil {
		return fmt.Errorf("remove source: %w", err)
	}
	return nil
}

// SetCredential seals and stores the credential of a source, replacing any
// previous one. version is the version of the source the person saw: a source
// changed since is ErrConflict. The result carries no credential.
func (s *Sources) SetCredential(ctx context.Context, scope domain.Scope, actor domain.Actor, id string, version time.Time, secret domain.Credential) (domain.Source, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Source{}, err
	}
	if err := domain.ValidateID(id); err != nil {
		return domain.Source{}, err
	}
	if version.IsZero() {
		return domain.Source{}, fmt.Errorf("%w: a credential names the version of the source it is based on", domain.ErrInvalidSource)
	}
	if s.keyring == nil {
		return domain.Source{}, domain.ErrCredentialUnavailable
	}
	current, err := s.store.Get(ctx, scope, id)
	if err != nil {
		return domain.Source{}, fmt.Errorf("set source credential: %w", err)
	}
	secret, err = domain.NormalizeCredential(current.Provider, secret)
	if err != nil {
		return domain.Source{}, err
	}
	sealed, err := s.keyring.Seal(scope, id, secret)
	if err != nil {
		return domain.Source{}, fmt.Errorf("seal source credential: %w", err)
	}
	updated, err := s.store.ReplaceCredential(ctx, scope, actor, id, version, sealed)
	if err != nil {
		return domain.Source{}, fmt.Errorf("set source credential: %w", err)
	}
	return updated, nil
}

// TestConnection asks the connector of the source whether it can reach and
// read it, within the test timeout, and keeps the classified result. A disabled
// source can be tested. A source edited while it was tested returns
// ErrConflict and keeps its previous result. The credential is opened for the
// owner of a live source only, and handed to its connector for this call. A
// source without a credential is ErrCredentialMissing, and a deployment
// without a key ErrCredentialUnavailable: both return before any dial and
// record no result, so the previous one stays.
func (s *Sources) TestConnection(ctx context.Context, scope domain.Scope, id string) (domain.TestResult, error) {
	if err := scope.Validate(); err != nil {
		return domain.TestResult{}, err
	}
	if err := domain.ValidateID(id); err != nil {
		return domain.TestResult{}, err
	}
	item, err := s.store.Get(ctx, scope, id)
	if err != nil {
		return domain.TestResult{}, fmt.Errorf("test source: %w", err)
	}
	connector, ok := s.connectors[item.Provider]
	if !ok {
		return domain.TestResult{}, domain.ErrProviderUnavailable
	}
	secret, err := s.credential(ctx, scope, item)
	if err != nil {
		return domain.TestResult{}, err
	}
	testCtx, cancel := context.WithTimeout(ctx, s.testTimeout)
	outcome := connector.Test(testCtx, scope, item, secret)
	cancel()
	if outcome == domain.TestProviderUnavailable {
		// Nothing was learned of the source: its last result stands.
		return domain.TestResult{}, domain.ErrProviderUnavailable
	}
	if _, err := domain.ParseTestOutcome(string(outcome)); err != nil {
		outcome = domain.TestFailed
	}
	// The request may have ended while the provider answered; its result
	// still belongs to the source.
	result := domain.TestResult{Outcome: outcome, TestedAt: s.now().UTC()}
	if err := s.store.RecordTest(context.WithoutCancel(ctx), scope, item.ID, item.UpdatedAt, result); err != nil {
		return domain.TestResult{}, fmt.Errorf("record source test: %w", err)
	}
	return result, nil
}

// credential opens the credential of a source for its connector.
func (s *Sources) credential(ctx context.Context, scope domain.Scope, item domain.Source) (domain.Credential, error) {
	return s.keyring.OpenFor(ctx, s.store, scope, item)
}

func validate(scope domain.Scope, actor domain.Actor) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return actor.Validate()
}
