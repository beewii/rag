// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"io"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/beewii/rag/pkg/pluginsdk/connectorv1"
)

// ConnectorServiceName is the extension service a connector plugin lists in
// Manifest.ExtensionServices.
const ConnectorServiceName = "connector.v1.Connector"

// connectorChunkSize is how much content one Open message carries, below the
// 1 MiB the contract allows.
const connectorChunkSize = 256 << 10

// ConnectorOutcome is the class of a connection test or of a failure.
type ConnectorOutcome string

const (
	ConnectorSucceeded         ConnectorOutcome = "succeeded"
	ConnectorUnreachable       ConnectorOutcome = "unreachable"
	ConnectorCredentialRefused ConnectorOutcome = "credential_refused"
	ConnectorPermissionMissing ConnectorOutcome = "permission_missing"
	ConnectorLocationMissing   ConnectorOutcome = "location_missing"
	ConnectorFailed            ConnectorOutcome = "failed"
)

// ErrConnectorCursorRefused is what Discover returns for a cursor it no
// longer accepts: the host restarts the listing from its first page.
var ErrConnectorCursorRefused = errors.New("discovery cursor refused")

// ConnectorError is a classified failure of Discover or Open. The host keeps
// the class only, never the message.
type ConnectorError struct {
	Outcome ConnectorOutcome
	Err     error
}

func (e *ConnectorError) Error() string {
	if e.Err == nil {
		return "connector: " + string(e.Outcome)
	}
	return "connector: " + string(e.Outcome) + ": " + e.Err.Error()
}

func (e *ConnectorError) Unwrap() error { return e.Err }

// ConnectorLocation names one location of an organization: the reference is
// the one Locations returned for it.
type ConnectorLocation struct {
	TenantID       string
	OrganizationID string
	Reference      string
}

// ConnectorChoice is one location an organization can declare a source for.
// Reference holds 1 to 256 printable characters, stable while the location
// exists and never a secret; Label names it for a person in 1 to 200.
type ConnectorChoice struct {
	Reference string
	Label     string
}

// ConnectorItem is one document of a location. Version says that the item
// changed, never what it holds: the host sees a change when Version or Size
// differs from the previous discovery, and ModifiedAt alone never tells one.
// ID, Name, Path and ModifiedAt are required: the host refuses a page that
// holds an item without one of them, or with a ModifiedAt that is not after
// the Unix epoch.
type ConnectorItem struct {
	ID          string
	Name        string
	Path        string
	Size        int64
	ContentType string
	ModifiedAt  time.Time
	Version     string
}

// ConnectorPage is one page of discovery. An empty Next ends the listing.
type ConnectorPage struct {
	Items []ConnectorItem
	Next  string
}

// Connector lets the host read documents from the external system a plugin
// reaches. The plugin keeps the account, the credential and the place of
// each location, the credential in its Host secrets; every call names the
// tenant and the organization it runs for, and answers for a location of
// that organization only. The host may run several processes of the plugin
// at once.
type Connector interface {
	// Locations lists the locations the organization can declare a source
	// for.
	Locations(ctx context.Context, tenantID, organizationID string) ([]ConnectorChoice, error)
	// Test checks that the location is reachable and readable.
	Test(ctx context.Context, location ConnectorLocation) ConnectorOutcome
	// Discover returns one page of at most limit items, starting at cursor;
	// an empty cursor starts the listing. A failure returns no partial page:
	// a *ConnectorError, or ErrConnectorCursorRefused.
	Discover(ctx context.Context, location ConnectorLocation, cursor string, limit int) (ConnectorPage, error)
	// Open streams the content of one item, which the SDK closes. It never
	// writes the content to a local file.
	Open(ctx context.Context, location ConnectorLocation, itemID string) (io.ReadCloser, error)
}

// NewConnectorService wraps impl as the extension service ServeWithServices
// takes.
func NewConnectorService(impl Connector) ExtensionService {
	return ExtensionService{Desc: &connectorv1.Connector_ServiceDesc, Impl: &connectorServer{impl: impl}}
}

type connectorServer struct {
	connectorv1.UnimplementedConnectorServer
	impl Connector
}

func (s *connectorServer) ListLocations(ctx context.Context, request *connectorv1.ListLocationsRequest) (*connectorv1.ListLocationsResponse, error) {
	choices, err := s.impl.Locations(ctx, request.GetTenantId(), request.GetOrganizationId())
	if err != nil {
		return nil, connectorStatus(err)
	}
	response := &connectorv1.ListLocationsResponse{Locations: make([]*connectorv1.LocationChoice, len(choices))}
	for index, choice := range choices {
		response.Locations[index] = &connectorv1.LocationChoice{Reference: choice.Reference, Label: choice.Label}
	}
	return response, nil
}

func (s *connectorServer) Test(ctx context.Context, request *connectorv1.TestRequest) (*connectorv1.TestResponse, error) {
	outcome, ok := connectorOutcomes[s.impl.Test(ctx, connectorLocation(request.GetLocation()))]
	if !ok {
		outcome = connectorv1.Outcome_OUTCOME_FAILED
	}
	return &connectorv1.TestResponse{Outcome: outcome}, nil
}

func (s *connectorServer) Discover(ctx context.Context, request *connectorv1.DiscoverRequest) (*connectorv1.DiscoverResponse, error) {
	page, err := s.impl.Discover(ctx, connectorLocation(request.GetLocation()), request.GetCursor(), int(request.GetLimit()))
	if err != nil {
		return nil, connectorStatus(err)
	}
	response := &connectorv1.DiscoverResponse{Items: make([]*connectorv1.Item, len(page.Items)), NextCursor: page.Next}
	for index, item := range page.Items {
		response.Items[index] = &connectorv1.Item{Id: item.ID, Name: item.Name, Path: item.Path, Size: item.Size, ContentType: item.ContentType, ModifiedAt: timestamppb.New(item.ModifiedAt), Version: item.Version}
	}
	return response, nil
}

func (s *connectorServer) Open(request *connectorv1.OpenRequest, stream connectorv1.Connector_OpenServer) error {
	content, err := s.impl.Open(stream.Context(), connectorLocation(request.GetLocation()), request.GetItemId())
	if err != nil {
		return connectorStatus(err)
	}
	defer content.Close()
	buffer := make([]byte, connectorChunkSize)
	for {
		read, err := content.Read(buffer)
		if read > 0 {
			if sendErr := stream.Send(&connectorv1.OpenResponse{Data: buffer[:read]}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return connectorStatus(err)
		}
	}
}

func connectorLocation(location *connectorv1.Location) ConnectorLocation {
	return ConnectorLocation{TenantID: location.GetTenantId(), OrganizationID: location.GetOrganizationId(), Reference: location.GetReference()}
}

var connectorOutcomes = map[ConnectorOutcome]connectorv1.Outcome{
	ConnectorSucceeded:         connectorv1.Outcome_OUTCOME_SUCCEEDED,
	ConnectorUnreachable:       connectorv1.Outcome_OUTCOME_UNREACHABLE,
	ConnectorCredentialRefused: connectorv1.Outcome_OUTCOME_CREDENTIAL_REFUSED,
	ConnectorPermissionMissing: connectorv1.Outcome_OUTCOME_PERMISSION_MISSING,
	ConnectorLocationMissing:   connectorv1.Outcome_OUTCOME_LOCATION_MISSING,
	ConnectorFailed:            connectorv1.Outcome_OUTCOME_FAILED,
}

var connectorCodes = map[ConnectorOutcome]codes.Code{
	ConnectorUnreachable:       codes.Unavailable,
	ConnectorCredentialRefused: codes.Unauthenticated,
	ConnectorPermissionMissing: codes.PermissionDenied,
	ConnectorLocationMissing:   codes.NotFound,
}

// connectorStatus turns a failure into the status of its class. The message
// names the class only: what the external system said stays in the plugin.
func connectorStatus(err error) error {
	var classified *ConnectorError
	switch {
	case errors.Is(err, ErrConnectorCursorRefused):
		return status.Error(codes.Aborted, "cursor refused")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case errors.As(err, &classified):
		if code, ok := connectorCodes[classified.Outcome]; ok {
			return status.Error(code, string(classified.Outcome))
		}
	}
	return status.Error(codes.Unknown, string(ConnectorFailed))
}
