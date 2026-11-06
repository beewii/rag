// Package domain defines one versioned access-email delivery.
package domain

import (
	"errors"
	"time"
)

var ErrNotFound = errors.New("no access email is ready")

const MessageType = "access_email.send.v1"

type Message struct {
	ID, TenantID, UserID  string
	Recipient, TenantName string
	Attempt               int
	CreatedAt             time.Time
}
