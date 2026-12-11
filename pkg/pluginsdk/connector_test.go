// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/pkg/pluginsdk/connectorv1"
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
		"changes refused":    {fmt.Errorf("page: %w", ErrConnectorChangesRefused), codes.OutOfRange},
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

// silentConnector reports no changes; changingConnector does.
type silentConnector struct{ page ConnectorPage }

func (silentConnector) Locations(context.Context, string, string) ([]ConnectorChoice, error) {
	return nil, nil
}
func (silentConnector) Test(context.Context, ConnectorLocation) ConnectorOutcome {
	return ConnectorSucceeded
}
func (c silentConnector) Discover(context.Context, ConnectorLocation, string, int) (ConnectorPage, error) {
	return c.page, nil
}
func (silentConnector) Open(context.Context, ConnectorLocation, string) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

type changingConnector struct {
	silentConnector
	changes ConnectorChangePage
	err     error
	token   string
	limit   int
}

func (c *changingConnector) Changes(_ context.Context, _ ConnectorLocation, token string, limit int) (ConnectorChangePage, error) {
	c.token, c.limit = token, limit
	return c.changes, c.err
}

func TestConnectorServiceCarriesTheChangeTokenOfAConnectorThatReportsChanges(t *testing.T) {
	page := ConnectorPage{Items: []ConnectorItem{{ID: "a"}}, ChangeToken: "token-1"}
	server := NewConnectorService(&changingConnector{silentConnector: silentConnector{page: page}}).Impl.(connectorv1.ConnectorServer)
	response, err := server.Discover(t.Context(), &connectorv1.DiscoverRequest{})
	if err != nil || response.GetChangeToken() != "token-1" || len(response.GetItems()) != 1 {
		t.Fatalf("response = %v, %v", response, err)
	}
	// The token of a connector that serves no changes could never be read.
	server = NewConnectorService(silentConnector{page: page}).Impl.(connectorv1.ConnectorServer)
	response, err = server.Discover(t.Context(), &connectorv1.DiscoverRequest{})
	if err != nil || response.GetChangeToken() != "" || len(response.GetItems()) != 1 {
		t.Fatalf("response = %v, %v", response, err)
	}
}

func TestConnectorServiceServesChangesOnlyForAConnectorThatReportsThem(t *testing.T) {
	silent := NewConnectorService(silentConnector{}).Impl.(connectorv1.ConnectorServer)
	if _, err := silent.Changes(t.Context(), &connectorv1.ChangesRequest{Token: "token-1"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("a connector without changes answers %v", err)
	}
	impl := &changingConnector{changes: ConnectorChangePage{
		Changes: []ConnectorChange{{Item: ConnectorItem{ID: "a", Name: "a.txt", Version: "rev-2"}}, {Item: ConnectorItem{ID: "b", Name: "ignored"}, Removed: true}},
		Next:    "token-2", More: true,
	}}
	server := NewConnectorService(impl).Impl.(connectorv1.ConnectorServer)
	response, err := server.Changes(t.Context(), &connectorv1.ChangesRequest{Token: "token-1", Limit: 50})
	if err != nil || impl.token != "token-1" || impl.limit != 50 {
		t.Fatalf("err = %v, asked token %q limit %d", err, impl.token, impl.limit)
	}
	if response.GetNextToken() != "token-2" || !response.GetMore() || len(response.GetChanges()) != 2 {
		t.Fatalf("response = %v", response)
	}
	if item := response.GetChanges()[0].GetItem(); item.GetId() != "a" || item.GetVersion() != "rev-2" {
		t.Fatalf("item = %v", item)
	}
	// A removal carries the identifier and nothing else.
	if removal := response.GetChanges()[1]; removal.GetRemovedId() != "b" || removal.GetItem() != nil {
		t.Fatalf("removal = %v", removal)
	}
	impl.err = ErrConnectorChangesRefused
	if _, err := server.Changes(t.Context(), &connectorv1.ChangesRequest{Token: "old"}); status.Code(err) != codes.OutOfRange {
		t.Fatalf("a refused token answers %v", err)
	}
}
