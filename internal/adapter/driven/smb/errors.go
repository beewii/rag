package smb

import (
	"context"
	"errors"
	"io"
	"net"
	"os"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// NTSTATUS codes of [MS-ERREF] the connector classifies; the library keeps
// its own table internal. It reports access denied as os.ErrPermission, and
// a missing object or path as os.ErrNotExist.
const (
	statusNoSuchUser          = 0xC0000064
	statusWrongPassword       = 0xC000006A
	statusLogonFailure        = 0xC000006D
	statusAccountRestriction  = 0xC000006E
	statusPasswordExpired     = 0xC0000071
	statusAccountDisabled     = 0xC0000072
	statusPasswordMustChange  = 0xC0000224
	statusAccountLockedOut    = 0xC0000234
	statusAccessDenied        = 0xC0000022
	statusNetworkAccessDenied = 0xC00000CA
	statusBadNetworkName      = 0xC00000CC
	statusNotADirectory       = 0xC0000103
)

// failureError is a failure as it leaves the connector: the operation and
// the class only. The library error it replaces may quote the server, the
// share or a path.
type failureError struct {
	operation string
	class     domain.TestOutcome
	// cause is the context error that ended the call, if any.
	cause error
}

func (e *failureError) Error() string { return "smb " + e.operation + ": " + string(e.class) }
func (e *failureError) Unwrap() error { return e.cause }

// Outcome is the class of the failure.
func (e *failureError) Outcome() domain.TestOutcome { return e.class }

var _ domain.Classified = (*failureError)(nil)

// failure replaces err. When ctx ended, the error that follows is often the
// closed connection: the context error is then the cause.
func failure(ctx context.Context, operation string, err error) error {
	result := &failureError{operation: operation, class: classify(err)}
	switch {
	case errors.Is(err, context.Canceled):
		result.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		result.cause = context.DeadlineExceeded
	case ctx.Err() != nil:
		result.class, result.cause = domain.TestUnreachable, ctx.Err()
	}
	return result
}

// classify maps a library or dial error to a test outcome.
func classify(err error) domain.TestOutcome {
	var response *smb2.ResponseError
	var transport *smb2.TransportError
	var network net.Error
	switch {
	case errors.Is(err, netguard.ErrAddressRefused):
		return domain.TestAddressRefused
	case errors.Is(err, os.ErrPermission):
		return domain.TestPermissionMissing
	case errors.Is(err, os.ErrNotExist):
		return domain.TestLocationMissing
	case errors.As(err, &response):
		switch response.Code {
		case statusNoSuchUser, statusWrongPassword, statusLogonFailure, statusAccountRestriction,
			statusPasswordExpired, statusAccountDisabled, statusPasswordMustChange, statusAccountLockedOut:
			return domain.TestCredentialRefused
		case statusAccessDenied, statusNetworkAccessDenied:
			return domain.TestPermissionMissing
		case statusBadNetworkName, statusNotADirectory:
			return domain.TestLocationMissing
		}
		return domain.TestFailed
	case errors.As(err, &transport), errors.As(err, &network), errors.Is(err, net.ErrClosed),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return domain.TestUnreachable
	}
	return domain.TestFailed
}
