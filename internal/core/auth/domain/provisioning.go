package domain

import (
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
)

// ProvisioningActor is owned here so account writes do not depend on tenancy.
type ProvisioningActor struct {
	URI       string
	RequestID string
}

func (a ProvisioningActor) Validate() error {
	u, err := url.Parse(a.URI)
	if err != nil || u.Scheme == "" || len(a.URI) > 2048 || strings.ContainsAny(a.URI, "\r\n\t ") {
		return errors.New("provisioning actor must be an absolute URI")
	}
	if len(a.RequestID) != 32 || strings.ToLower(a.RequestID) != a.RequestID {
		return errors.New("request ID must contain 32 lowercase hexadecimal characters")
	}
	if _, err := hex.DecodeString(a.RequestID); err != nil {
		return errors.New("request ID must contain 32 lowercase hexadecimal characters")
	}
	return nil
}
