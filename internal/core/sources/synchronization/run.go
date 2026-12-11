package synchronization

import (
	"errors"
	"time"

	"github.com/beewii/rag/internal/core/sources/domain"
)

var (
	// ErrNothingDue reports that no source is due, or that every due source
	// belongs to a tenant at its concurrency limit.
	ErrNothingDue = errors.New("no source is due for synchronization")
	// ErrLeaseLost reports a write refused because the lease of the worker
	// expired or was taken back: the write commits nothing.
	ErrLeaseLost = errors.New("synchronization lease lost")
	// ErrInactive reports a source that is disabled, or whose tenant or
	// organization is suspended.
	ErrInactive = errors.New("source is not synchronized")
	// ErrSourceChanged reports a page discovered with a configuration of the
	// source that has been replaced since.
	ErrSourceChanged = errors.New("source changed during its synchronization")
)

// Trigger says why a run started.
type Trigger string

const (
	TriggerScheduled Trigger = "scheduled"
	TriggerManual    Trigger = "manual"
)

// Mode is how a run reads its source: a complete discovery, or the changes
// its provider reports since the previous run.
type Mode string

const (
	ModeDiscovery Mode = "discovery"
	ModeChanges   Mode = "changes"
)

// Modes lists every mode, in a stable order.
func Modes() []Mode { return []Mode{ModeDiscovery, ModeChanges} }

// Reason classifies why a run failed, in the classes of a connection test
// and those of a credential that cannot be used. It never holds a provider
// message.
type Reason string

const (
	ReasonUnreachable       Reason = "unreachable"
	ReasonAddressRefused    Reason = "address_refused"
	ReasonCredentialRefused Reason = "credential_refused"
	ReasonPermissionMissing Reason = "permission_missing"
	ReasonLocationMissing   Reason = "location_missing"
	// ReasonCredentialMissing: the source has no credential.
	ReasonCredentialMissing Reason = "credential_missing"
	// ReasonCredentialUnavailable: the deployment holds no credential key,
	// or the stored credential does not open with the keys it holds.
	ReasonCredentialUnavailable Reason = "credential_unavailable"
	ReasonFailed                Reason = "failed"
)

// Reasons lists every reason, in a stable order.
func Reasons() []Reason {
	return []Reason{ReasonUnreachable, ReasonAddressRefused, ReasonCredentialRefused, ReasonPermissionMissing,
		ReasonLocationMissing, ReasonCredentialMissing, ReasonCredentialUnavailable, ReasonFailed}
}

// ReasonOf classifies the error that ended a run. An error that carries no
// class is ReasonFailed.
func ReasonOf(err error) Reason {
	var classified domain.Classified
	switch {
	case errors.Is(err, domain.ErrCredentialMissing):
		return ReasonCredentialMissing
	case errors.Is(err, domain.ErrCredentialUnavailable), errors.Is(err, domain.ErrCredentialUnreadable):
		return ReasonCredentialUnavailable
	case errors.As(err, &classified):
		switch classified.Outcome() {
		case domain.TestUnreachable:
			return ReasonUnreachable
		case domain.TestAddressRefused:
			return ReasonAddressRefused
		case domain.TestCredentialRefused:
			return ReasonCredentialRefused
		case domain.TestPermissionMissing:
			return ReasonPermissionMissing
		case domain.TestLocationMissing:
			return ReasonLocationMissing
		}
	}
	return ReasonFailed
}

// Counters count what a run did. Seen counts the items its committed pages
// wrote, New those that were not in the catalog; the other counters belong
// to change detection and removal.
type Counters struct {
	Seen, New, Changed, Unchanged, NewlyMissed, Removed int64
}

// Add returns the sum of two counters.
func (c Counters) Add(other Counters) Counters {
	return Counters{
		Seen: c.Seen + other.Seen, New: c.New + other.New, Changed: c.Changed + other.Changed,
		Unchanged: c.Unchanged + other.Unchanged, NewlyMissed: c.NewlyMissed + other.NewlyMissed, Removed: c.Removed + other.Removed,
	}
}

// MaxCursorBytes bounds the cursor a run keeps, and MaxChangeTokenBytes its
// change token.
const (
	MaxCursorBytes      = 8192
	MaxChangeTokenBytes = 8192
)

const firstBackoff = time.Minute

// Backoff is the delay before the next attempt after failures consecutive
// failures: one minute, doubled at each failure, capped at limit. jitter, in
// [0, 1), takes up to a fifth off the delay, so that sources failing together
// spread out without ever waiting longer than the cap.
func Backoff(failures int, limit time.Duration, jitter float64) time.Duration {
	delay := firstBackoff
	for i := 1; i < failures && delay < limit; i++ {
		delay *= 2
	}
	delay = min(delay, limit)
	jitter = min(max(jitter, 0), 1)
	return delay - time.Duration(float64(delay)*jitter/5)
}
