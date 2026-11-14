package domain

import (
	"errors"
	"fmt"
)

// ErrFenced reports an index write whose task is no longer current: removed,
// at another revision, or leased by another worker. Nothing was written.
var ErrFenced = errors.New("index write fenced out")

// Fence names the task an index write belongs to: the write happens only
// while that task exists, at that revision, under that lease.
type Fence struct {
	TaskID   string
	Revision int64
	Token    string
}

func (f Fence) Validate() error {
	if !canonicalUUID.MatchString(f.TaskID) || !canonicalUUID.MatchString(f.Token) || f.Revision < 1 {
		return fmt.Errorf("%w: a fence needs a task, a lease token and a positive revision", ErrInvalidDocument)
	}
	return nil
}
