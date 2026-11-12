package smb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"testing"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

func TestClassify(t *testing.T) {
	path := func(err error) error { return &fs.PathError{Op: "open", Path: "docs", Err: err} }
	cases := []struct {
		name string
		err  error
		want domain.TestOutcome
	}{
		{"refused address", &net.OpError{Op: "dial", Net: "tcp", Err: netguard.ErrAddressRefused}, domain.TestAddressRefused},
		{"refused connection", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, domain.TestUnreachable},
		{"unknown host", &net.DNSError{Err: "no such host", Name: "files"}, domain.TestUnreachable},
		{"lost connection", &smb2.TransportError{Err: io.ErrUnexpectedEOF}, domain.TestUnreachable},
		{"closed connection", fmt.Errorf("read: %w", net.ErrClosed), domain.TestUnreachable},
		{"deadline", context.DeadlineExceeded, domain.TestUnreachable},
		{"wrong password", &smb2.ResponseError{Code: statusWrongPassword}, domain.TestCredentialRefused},
		{"unknown user", &smb2.ResponseError{Code: statusNoSuchUser}, domain.TestCredentialRefused},
		{"expired password", &smb2.ResponseError{Code: statusPasswordExpired}, domain.TestCredentialRefused},
		{"password to change", &smb2.ResponseError{Code: statusPasswordMustChange}, domain.TestCredentialRefused},
		{"locked out", &smb2.ResponseError{Code: statusAccountLockedOut}, domain.TestCredentialRefused},
		{"restricted account", &smb2.ResponseError{Code: statusAccountRestriction}, domain.TestCredentialRefused},
		{"access denied code", path(&smb2.ResponseError{Code: statusAccessDenied}), domain.TestPermissionMissing},
		{"network access denied", &smb2.ResponseError{Code: statusNetworkAccessDenied}, domain.TestPermissionMissing},
		{"permission", path(os.ErrPermission), domain.TestPermissionMissing},
		{"missing share", &smb2.ResponseError{Code: statusBadNetworkName}, domain.TestLocationMissing},
		{"missing path", path(os.ErrNotExist), domain.TestLocationMissing},
		{"unknown status", &smb2.ResponseError{Code: 0xC0000001}, domain.TestFailed},
		{"broken answer", &smb2.InvalidResponseError{Message: "broken"}, domain.TestFailed},
		{"other", errors.New("other"), domain.TestFailed},
	}
	for _, tc := range cases {
		if got := classify(tc.err); got != tc.want {
			t.Errorf("%s: classify = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestFailureKeepsOnlyTheContextError(t *testing.T) {
	if err := failure(context.Background(), "open", fmt.Errorf("wait: %w", context.DeadlineExceeded)); !errors.Is(err, context.DeadlineExceeded) || err.Error() != "smb open: unreachable" {
		t.Fatalf("deadline = %v", err)
	}
	if err := failure(context.Background(), "open", &smb2.ResponseError{Code: statusAccessDenied}); errors.Unwrap(err) != nil || err.Error() != "smb open: permission_missing" {
		t.Fatalf("denial = %v", err)
	}
	// A canceled call often fails on its closed connection first.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := failure(ctx, "read", &smb2.TransportError{Err: net.ErrClosed}); !errors.Is(err, context.Canceled) || err.Error() != "smb read: unreachable" {
		t.Fatalf("canceled = %v", err)
	}
}
