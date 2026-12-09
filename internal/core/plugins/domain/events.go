package domain

import (
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrPluginUnavailable reports a plugin whose process is not running and
	// cannot be restarted now.
	ErrPluginUnavailable = errors.New("plugin unavailable")
	// ErrNotSubscribed reports a plugin whose running process no longer
	// subscribes to the event type.
	ErrNotSubscribed = errors.New("plugin not subscribed to the event type")
	// ErrLeaseLost reports the outcome of a delivery whose lease expired and
	// was taken over: the event is delivered again.
	ErrLeaseLost = errors.New("plugin event lease lost")
)

// Event is one fact of the change feed as a plugin receives it: it names a
// resource of a tenant, never its content.
type Event struct {
	ID           string
	Sequence     int64
	Type         string
	TenantID     string
	ResourceType string
	// ResourceKey is the key of the resource, a JSON object of identifiers.
	ResourceKey json.RawMessage
	ETag        string
	OccurredAt  time.Time
}

// Subscription is what the running process of a plugin subscribes to. A
// platform plugin receives the events of every tenant, a tenant plugin
// those of the tenants it is active for.
type Subscription struct {
	EventTypes []string
	Platform   bool
}

// Failure says, in a fixed word, why a delivery failed: the plugin answered
// an error, did not answer in time, or was not running.
type Failure string

const (
	FailureFailed      Failure = "failed"
	FailureTimeout     Failure = "timeout"
	FailureUnavailable Failure = "unavailable"
)

// EventClaim is an event leased to one delivery. Lease fences the outcome:
// a claim whose lease another delivery took over is refused. Attempts
// counts the failed deliveries of the event before this one.
type EventClaim struct {
	Plugin   string
	Lease    string
	Attempts int
	Event    Event
}

// EventStatus is the delivery state of one plugin for the platform console.
// PendingSequence is 0 when no delivery of the next event failed.
type EventStatus struct {
	Plugin          string
	Sequence        int64
	PendingSequence int64
	Attempts        int
	NextAttemptAt   time.Time
	LastError       Failure
	LastDeliveredAt *time.Time
	HistoryLostAt   *time.Time
	Failures        int
	LastFailureAt   *time.Time
}
