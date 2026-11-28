package s3

import (
	"context"
	"errors"
	"net/http"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// failureError is a provider failure as it leaves the connector: the
// operation and the class only. The SDK error it replaces may quote the
// endpoint, the bucket, the key or a provider message.
type failureError struct {
	operation string
	class     domain.TestOutcome
	// cause is the context error that ended the call, if any.
	cause error
}

func (e *failureError) Error() string { return "s3 " + e.operation + ": " + string(e.class) }
func (e *failureError) Unwrap() error { return e.cause }

// Outcome is the class of the failure.
func (e *failureError) Outcome() domain.TestOutcome { return e.class }

var _ domain.Classified = (*failureError)(nil)

func failure(operation string, err error) error {
	result := &failureError{operation: operation, class: classify(err)}
	switch {
	case errors.Is(err, context.Canceled):
		result.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		result.cause = context.DeadlineExceeded
	}
	return result
}

// classify maps an SDK error to a test outcome. S3 names most failures with
// an error code; a response without a body, such as the answer to a HEAD,
// gets its status text as its code.
func classify(err error) domain.TestOutcome {
	if errors.Is(err, netguard.ErrAddressRefused) {
		return domain.TestAddressRefused
	}
	// Before the status: the SDK also wraps a transport failure in a
	// response error, of status 0.
	var sendErr *smithyhttp.RequestSendError
	var canceled *smithy.CanceledError
	if errors.As(err, &sendErr) || errors.As(err, &canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return domain.TestUnreachable
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "ExpiredToken", "InvalidToken", "Unauthorized":
			return domain.TestCredentialRefused
		case "AccessDenied", "AllAccessDisabled", "Forbidden":
			return domain.TestPermissionMissing
		case "NoSuchBucket", "NoSuchKey", "NotFound":
			return domain.TestLocationMissing
		}
		return domain.TestFailed
	}
	// A response whose error body is not S3 XML, such as the page of a
	// proxy in front of the service.
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &response) {
		switch response.HTTPStatusCode() {
		case http.StatusUnauthorized:
			return domain.TestCredentialRefused
		case http.StatusForbidden:
			return domain.TestPermissionMissing
		case http.StatusNotFound:
			return domain.TestLocationMissing
		}
	}
	return domain.TestFailed
}

// notFound reports an object deleted between its listing and a request.
func notFound(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "NoSuchKey")
}

// refusedToken reports a listing refused for its continuation token: S3
// answers InvalidArgument to a token it did not issue for this listing.
func refusedToken(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidArgument"
}
