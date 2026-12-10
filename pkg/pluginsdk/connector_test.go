// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestConnectorServiceIsNamedAsTheManifestListsIt(t *testing.T) {
	service := NewConnectorService(nil)
	if service.Desc.ServiceName != ConnectorServiceName || ReservedServiceName(ConnectorServiceName) {
		t.Fatalf("service name = %q", service.Desc.ServiceName)
	}
}

func TestConnectorStatusCarriesTheClassOnly(t *testing.T) {
	const message = "account@example.com refused"
	for name, tc := range map[string]struct {
		err  error
		code codes.Code
	}{
		"unreachable":        {&ConnectorError{Outcome: ConnectorUnreachable, Err: errors.New(message)}, codes.Unavailable},
		"credential refused": {&ConnectorError{Outcome: ConnectorCredentialRefused, Err: errors.New(message)}, codes.Unauthenticated},
		"permission missing": {fmt.Errorf("list: %w", &ConnectorError{Outcome: ConnectorPermissionMissing}), codes.PermissionDenied},
		"location missing":   {&ConnectorError{Outcome: ConnectorLocationMissing}, codes.NotFound},
		"failed":             {&ConnectorError{Outcome: ConnectorFailed}, codes.Unknown},
		"unclassified":       {errors.New(message), codes.Unknown},
		"cursor refused":     {fmt.Errorf("page: %w", ErrConnectorCursorRefused), codes.Aborted},
		"canceled":           {context.Canceled, codes.Canceled},
		"deadline":           {context.DeadlineExceeded, codes.DeadlineExceeded},
	} {
		got := connectorStatus(tc.err)
		if status.Code(got) != tc.code || strings.Contains(got.Error(), message) {
			t.Errorf("%s: status = %v, want %s without the message", name, got, tc.code)
		}
	}
	if err := (&ConnectorError{Outcome: ConnectorFailed, Err: context.Canceled}); !errors.Is(err, context.Canceled) || err.Error() == "" {
		t.Error("a connector error hides its cause")
	}
}
