package domain

import "errors"

var ErrPreconditionFailed = errors.New("resource version precondition failed")

// WriteCondition requires an existing resource and either any version or one
// of the supplied representation timestamps. A nil condition is unconditional.
type WriteCondition struct {
	Any             bool
	UpdatedAtMicros []int64
}
