// Package driven declares the seams the sources context consumes: the store
// of sources, the store of their document catalog, the connector a provider
// adapter implements, and the listing of what connector plugins offer.
package driven

import (
	"context"
	"io"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// Store persists the sources of an organization. Every method takes a Scope,
// and a source of another organization or tenant is ErrNotFound. Writes take
// the lifecycle write barrier, refuse a deleted owner with ErrOwnerDeleted,
// record their audit fact in the same transaction, and treat an identical
// state as a no-op that records nothing.
type Store interface {
	List(ctx context.Context, scope domain.Scope) ([]domain.Source, error)
	Get(ctx context.Context, scope domain.Scope, id string) (domain.Source, error)
	// Create stores a new source and returns it with its identifier. A name
	// already used in the organization, compared without case, is
	// ErrConflict.
	Create(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Source) (domain.Source, error)
	// Update replaces the name, the location and the state of a source whose
	// version, its UpdatedAt, is still version; a source changed since is
	// ErrConflict. Its provider never changes: another one is
	// ErrInvalidSource.
	Update(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Source, version time.Time) (domain.Source, error)
	// Delete removes a source. Deleting an absent source succeeds.
	Delete(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error
	// RecordTest keeps the result of a connection test of the source at
	// version, its UpdatedAt when the test started. A source changed since is
	// ErrConflict: the result describes a configuration that is gone.
	RecordTest(ctx context.Context, scope domain.Scope, id string, version time.Time, result domain.TestResult) error
	// ReplaceCredential stores the sealed credential of the source at
	// version, replacing any previous one. It advances the version of the
	// source and clears its last test result, which no longer describes how
	// the source authenticates. A source changed since is ErrConflict.
	ReplaceCredential(ctx context.Context, scope domain.Scope, actor domain.Actor, id string, version time.Time, sealed credential.Sealed) (domain.Source, error)
	// LoadCredential returns the sealed credential of a source of a live
	// owner: a deleted tenant or organization is ErrOwnerDeleted, and a source
	// without a credential ErrCredentialMissing.
	LoadCredential(ctx context.Context, scope domain.Scope, id string) (credential.Sealed, error)
}

// Catalog persists the document catalog of the sources of an organization.
// Every method takes a Scope and the source the entries belong to: a source
// that is absent, removed, or of another organization or tenant is
// ErrNotFound, for reads as for writes. Writes take the lifecycle write
// barrier, refuse a deleted owner with ErrOwnerDeleted, lock the source row so
// that no write lands after its removal, and record no audit fact.
type Catalog interface {
	// RecordPage writes the entries of one discovery page, seen by run, in
	// one transaction: a new provider identifier gets a new entry, a known
	// one keeps its UUID and takes the metadata and the content state given.
	// A page holds 1 to domain.MaxPageLength entries: the caller skips an
	// empty discovery page.
	// Every written entry records run and loses the missed marker, and keeps
	// its revision and extraction outcome: synchronization, which detects
	// content changes, resets them. It returns the stored entries in the
	// order given.
	RecordPage(ctx context.Context, scope domain.Scope, sourceID, runID string, entries []catalog.Entry) ([]catalog.Entry, error)
	// Lookup returns the entries of the source for the provider identifiers
	// of one page, keyed by provider identifier; an unknown one is absent
	// from the result.
	Lookup(ctx context.Context, scope domain.Scope, sourceID string, providerIDs []string) (map[string]catalog.Entry, error)
	// Get returns one entry by its UUID.
	Get(ctx context.Context, scope domain.Scope, sourceID, entryID string) (catalog.Entry, error)
	// List returns one page of the catalog of the source, ordered by path
	// then UUID. A cursor whose entry left the catalog is
	// catalog.ErrStaleCursor.
	List(ctx context.Context, scope domain.Scope, sourceID string, request catalog.ListRequest) (catalog.Page, error)
}

// Connector reaches one provider. Each provider has its own adapter: the
// contract is not a generic file protocol. Every connection it opens goes
// through the guarded dialer of the composition root. Every method receives
// the scope the source belongs to and the credential of the source it dials,
// opened for that call only; the connector keeps no copy and never puts it
// in an error. The connector of plugin sources hands the call to the plugin
// the location names, which dials on its own and keeps the credential: it
// receives the scope and the reference of the location, never a credential.
type Connector interface {
	// Capabilities are the optional capabilities of the provider.
	Capabilities() domain.Capabilities
	// Test checks that the source is reachable and readable, and classifies
	// any failure. It honours the deadline of ctx.
	Test(ctx context.Context, scope domain.Scope, source domain.Source, secret domain.Credential) domain.TestOutcome
	// Discover returns one page of at most limit items, starting at cursor,
	// an opaque value from a previous page; an empty cursor starts the
	// listing. The caller asks for 1 to domain.MaxPageLength items. A failure
	// returns an error and never a partial page: a cursor the provider
	// refuses is domain.ErrCursorRefused, and a provider failure implements
	// domain.Classified.
	Discover(ctx context.Context, scope domain.Scope, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error)
	// Open streams the content of one item. The caller closes the reader;
	// canceling ctx ends the read. The connector never writes the content to
	// a local file.
	Open(ctx context.Context, scope domain.Scope, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error)
}

// ChangeLister is implemented by the connector of a provider that declares
// IncrementalChanges.
type ChangeLister interface {
	// Changes returns one page of at most limit changes of the source after
	// token, a value from the last page of a discovery or from a previous
	// page of changes. A token the provider refuses, or a change it cannot
	// report as items and removals, is domain.ErrChangesRefused; any other
	// failure follows Discover.
	Changes(ctx context.Context, scope domain.Scope, source domain.Source, secret domain.Credential, token string, limit int) (domain.ChangePage, error)
}

// PluginConnectors lists the connector plugins that serve the tenant of a
// scope, each with the locations it offers the organization. A plugin that
// cannot answer is listed without a location.
type PluginConnectors interface {
	PluginConnectors(ctx context.Context, scope domain.Scope) ([]domain.PluginConnector, error)
	// PluginLocations lists the locations one plugin offers the
	// organization, domain.ErrProviderUnavailable when it does not serve
	// the tenant or cannot answer.
	PluginLocations(ctx context.Context, scope domain.Scope, plugin string) ([]domain.PluginLocation, error)
}
