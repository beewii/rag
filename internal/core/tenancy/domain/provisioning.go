package domain

import (
	"encoding/hex"
	"net/url"
	"strings"
)

const ProvisioningCLIActor = "urn:go-saas:cli:provision"

// ProvisioningActor identifies a control-plane writer independently of accounts.
type ProvisioningActor struct {
	URI       string
	RequestID string
}

func (a ProvisioningActor) Validate() error {
	u, err := url.Parse(a.URI)
	if err != nil || u.Scheme == "" || len(a.URI) > 2048 || strings.ContainsAny(a.URI, "\r\n\t ") {
		return &ValidationError{Field: "actor", Message: "must be an absolute URI"}
	}
	if len(a.RequestID) != 32 || strings.ToLower(a.RequestID) != a.RequestID {
		return &ValidationError{Field: "request_id", Message: "must contain 32 lowercase hexadecimal characters"}
	}
	if _, err := hex.DecodeString(a.RequestID); err != nil {
		return &ValidationError{Field: "request_id", Message: "must contain 32 lowercase hexadecimal characters"}
	}
	return nil
}
