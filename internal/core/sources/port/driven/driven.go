// Package driven declares the seams the sources context consumes: the store
// of sources and the connector a provider adapter implements.
package driven

import (
	"context"
	"io"
	"time"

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

// Connector reaches one provider. Each provider has its own adapter: the
// contract is not a generic file protocol. Every connection it opens goes
// through the guarded dialer of the composition root. Every method receives
// the credential of the source it dials, opened for that call only; the
// connector keeps no copy and never puts it in an error.
type Connector interface {
	// Capabilities are the optional capabilities of the provider.
	Capabilities() domain.Capabilities
	// Test checks that the source is reachable and readable, and classifies
	// any failure. It honours the deadline of ctx.
	Test(ctx context.Context, source domain.Source, secret domain.Credential) domain.TestOutcome
	// Discover returns one page of at most limit items, starting at cursor,
	// an opaque value from a previous page; an empty cursor starts the
	// listing. The caller asks for 1 to domain.MaxPageLength items. A failure
	// returns an error and never a partial page.
	Discover(ctx context.Context, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error)
	// Open streams the content of one item. The caller closes the reader;
	// canceling ctx ends the read. The connector never writes the content to
	// a local file.
	Open(ctx context.Context, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error)
}
