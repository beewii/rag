package s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// answered wraps err as the SDK does once a request ends, with the status
// of its response, 0 when none came.
func answered(status int, err error) error {
	return &smithy.OperationError{ServiceID: "S3", OperationName: "ListObjectsV2", Err: &awshttp.ResponseError{
		ResponseError: &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err},
	}}
}

func TestClassify(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: netguard.ErrAddressRefused}
	cases := []struct {
		name string
		err  error
		want domain.TestOutcome
	}{
		{"refused address", answered(0, &smithyhttp.RequestSendError{Err: fmt.Errorf("get: %w", refused)}), domain.TestAddressRefused},
		{"transport failure", answered(0, &smithyhttp.RequestSendError{Err: errors.New("connection refused")}), domain.TestUnreachable},
		{"deadline", answered(0, &smithy.CanceledError{Err: context.DeadlineExceeded}), domain.TestUnreachable},
		{"canceled read", fmt.Errorf("read: %w", context.Canceled), domain.TestUnreachable},
		{"expired token", answered(400, &smithy.GenericAPIError{Code: "ExpiredToken"}), domain.TestCredentialRefused},
		{"all access disabled", answered(403, &smithy.GenericAPIError{Code: "AllAccessDisabled"}), domain.TestPermissionMissing},
		{"missing key", answered(404, &smithy.GenericAPIError{Code: "NoSuchKey"}), domain.TestLocationMissing},
		{"unknown code", answered(403, &smithy.GenericAPIError{Code: "RequestTimeTooSkewed"}), domain.TestFailed},
		{"unreadable denial", answered(403, errors.New("malformed body")), domain.TestPermissionMissing},
		{"unreadable server error", answered(503, errors.New("malformed body")), domain.TestFailed},
		{"other", errors.New("other"), domain.TestFailed},
	}
	for _, tc := range cases {
		if got := classify(tc.err); got != tc.want {
			t.Errorf("%s: classify = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestFailureKeepsOnlyTheContextError(t *testing.T) {
	err := failure("open", answered(0, &smithy.CanceledError{Err: context.DeadlineExceeded}))
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "s3 open: unreachable" {
		t.Fatalf("failure = %v", err)
	}
	if errors.Unwrap(failure("open", answered(403, &smithy.GenericAPIError{Code: "AccessDenied"}))) != nil {
		t.Fatal("a provider failure unwraps")
	}
}
