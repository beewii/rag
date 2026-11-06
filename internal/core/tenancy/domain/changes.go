package domain

import (
	"errors"
	"time"
)

var (
	ErrChangeHistoryExpired  = errors.New("change history no longer retained")
	ErrInvalidChangePosition = errors.New("invalid change position")
)

// PublishedChange is an invalidation notice, not a historical representation.
// Key and Version identify the resource version that produced the fact.
type PublishedChange struct {
	Sequence     int64
	ID           string
	Type         string
	ResourceType string
	Key          map[string]string
	Version      string
	RequestID    string
	OccurredAt   time.Time
}

type ChangePage struct {
	Items        []PublishedChange
	NextSequence int64
	HasMore      bool
}
