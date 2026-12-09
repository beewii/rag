// Command tenancy is a test fixture: a headless platform plugin that declares
// the Host commands COMMANDS lists, comma-separated, and on OnTenantPurge
// calls every tenancy command for that tenant, appending one line per call,
// "<command> <gRPC code>", to the file COMMAND_LOG names.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"google.golang.org/grpc/status"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct {
	mu   sync.Mutex
	host pluginsdk.HostClient
}

func (*fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	var commands []string
	if value := os.Getenv("COMMANDS"); value != "" {
		commands = strings.Split(value, ",")
	}
	return pluginsdk.Descriptor{Name: "tenancy", Version: "0.0.0", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, Commands: commands}}, nil
}

func (f *fixture) SetHostClient(host pluginsdk.HostClient) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.host = host
}

func (f *fixture) OnTenantPurge(ctx context.Context, tenantID string) error {
	f.mu.Lock()
	tenancy := f.host.(pluginsdk.TenancyCommands)
	f.mu.Unlock()
	_, err := tenancy.CreateTenant(ctx, pluginsdk.NewTenant{Slug: "acme", Name: "Acme", OwnerEmail: "owner@acme.example.com"})
	record(pluginsdk.CommandCreateTenant, err)
	record(pluginsdk.CommandSetTenantStatus, tenancy.SetTenantStatus(ctx, tenantID, pluginsdk.TenantActive))
	record(pluginsdk.CommandScheduleTenantDeletion, tenancy.ScheduleTenantDeletion(ctx, tenantID))
	record(pluginsdk.CommandCancelTenantDeletion, tenancy.CancelTenantDeletion(ctx, tenantID))
	record(pluginsdk.CommandSetTenantLimits, tenancy.SetTenantLimits(ctx, tenantID, 3))
	return nil
}

func record(command string, err error) {
	file, openErr := os.OpenFile(os.Getenv("COMMAND_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if openErr != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintf(file, "%s %s\n", command, status.Code(err))
}

func main() {
	pluginsdk.Serve(&fixture{})
}
