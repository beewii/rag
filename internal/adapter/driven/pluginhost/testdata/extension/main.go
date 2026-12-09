// Command extension is a test fixture: a headless tenant plugin that serves
// the sample extension service sample.greeter.v1.Greeter, renders the two
// host slots and appends one line per event to the file EVENT_LOG names. An
// event whose resource type is "refused" fails.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// greeter is the sample extension service, as a product would generate it:
// Greet answers the tenant it is called for.
var greeter = &grpc.ServiceDesc{
	ServiceName: "sample.greeter.v1.Greeter",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{MethodName: "Greet", Handler: func(_ any, _ context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		tenant := &wrapperspb.StringValue{}
		if err := decode(tenant); err != nil {
			return nil, err
		}
		return wrapperspb.String("hello " + tenant.GetValue()), nil
	}}},
}

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "extension", Version: "0.0.0", Manifest: pluginsdk.Manifest{
		EventTypes:        []string{"member.updated.v1"},
		Slots:             []pluginsdk.Slot{{Name: pluginsdk.SlotTenantHome}, {Name: pluginsdk.SlotTenantConsoleOverview, Permission: "widgets.view"}},
		Permissions:       []pluginsdk.Permission{{Key: "widgets.view"}},
		ExtensionServices: []string{greeter.ServiceName},
	}}, nil
}

func (fixture) HandleEvent(_ context.Context, event pluginsdk.Event) error {
	if event.ResourceType == "refused" {
		return errors.New("refused by the fixture")
	}
	file, err := os.OpenFile(os.Getenv("EVENT_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintf(file, "%s %d %s %s %s %s %s %d\n", event.ID, event.Sequence, event.Type, event.TenantID, event.ResourceType, event.ResourceKey, event.ETag, event.OccurredAt.UnixMicro())
	return err
}

func (fixture) RenderSlot(_ context.Context, request pluginsdk.SlotRequest) (string, error) {
	return fmt.Sprintf(`<p class="sample">%s %s %s %s %s %s</p>`, request.Slot, request.TenantID, request.UserID, request.OrganizationSlug, request.Locale, strings.Join(request.Permissions, ",")), nil
}

func main() {
	pluginsdk.ServeWithServices(fixture{}, nil, pluginsdk.ExtensionService{Desc: greeter, Impl: struct{}{}})
}
