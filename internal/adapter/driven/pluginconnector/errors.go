package pluginconnector

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/pkg/pluginsdk/connectorv1"
)

// failureError is a failure as it leaves the connector: the operation and
// the class only. The status it replaces carries a message of the plugin.
type failureError struct {
	operation string
	class     domain.TestOutcome
	// cause is the context error that ended the call, or
	// domain.ErrProviderUnavailable when the plugin was never asked: none
	// serves the source, or the one that does cannot be asked now.
	cause error
}

func (e *failureError) Error() string { return "plugin " + e.operation + ": " + string(e.class) }
func (e *failureError) Unwrap() error { return e.cause }

// Outcome is the class of the failure.
func (e *failureError) Outcome() domain.TestOutcome { return e.class }

var _ domain.Classified = (*failureError)(nil)

func failure(operation string, err error) error {
	result := &failureError{operation: operation, class: classify(err)}
	switch {
	case errors.Is(err, context.Canceled), status.Code(err) == codes.Canceled:
		result.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded:
		result.cause = context.DeadlineExceeded
	case errors.Is(err, domain.ErrProviderUnavailable):
		result.cause = domain.ErrProviderUnavailable
	}
	return result
}

// classify maps the failure of a call to a test outcome: the status code of
// the contract, or a plugin that does not answer. A plugin that was never
// asked, because it is away, inactive for the tenant or cannot be resolved,
// is unreachable: failed is an answer of the external system.
func classify(err error) domain.TestOutcome {
	if errors.Is(err, errUnavailable) || errors.Is(err, domain.ErrProviderUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return domain.TestUnreachable
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.Canceled, codes.DeadlineExceeded:
		return domain.TestUnreachable
	case codes.Unauthenticated:
		return domain.TestCredentialRefused
	case codes.PermissionDenied:
		return domain.TestPermissionMissing
	case codes.NotFound:
		return domain.TestLocationMissing
	}
	return domain.TestFailed
}

var outcomes = map[connectorv1.Outcome]domain.TestOutcome{
	connectorv1.Outcome_OUTCOME_SUCCEEDED:          domain.TestSucceeded,
	connectorv1.Outcome_OUTCOME_UNREACHABLE:        domain.TestUnreachable,
	connectorv1.Outcome_OUTCOME_CREDENTIAL_REFUSED: domain.TestCredentialRefused,
	connectorv1.Outcome_OUTCOME_PERMISSION_MISSING: domain.TestPermissionMissing,
	connectorv1.Outcome_OUTCOME_LOCATION_MISSING:   domain.TestLocationMissing,
	connectorv1.Outcome_OUTCOME_FAILED:             domain.TestFailed,
}
