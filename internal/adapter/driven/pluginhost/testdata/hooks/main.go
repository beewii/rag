// Command hooks is a test fixture: a headless tenant plugin that appends one
// line per lifecycle hook to the file HOOK_LOG names. OnEnable reports
// whether the Host service already serves the tenant's settings, and fails
// for the tenant FAIL_TENANT names.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct {
	mu   sync.Mutex
	host pluginsdk.HostClient
}

func (*fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "hooks", Version: "0.0.0"}, nil
}

func (f *fixture) SetHostClient(host pluginsdk.HostClient) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.host = host
}

func (f *fixture) OnEnable(ctx context.Context, tenantID string) error {
	f.mu.Lock()
	host := f.host
	f.mu.Unlock()
	_, err := host.GetConfig(ctx, tenantID)
	record("enable %s settings=%t", tenantID, err == nil)
	if tenantID == os.Getenv("FAIL_TENANT") {
		return errors.New("refused by the fixture")
	}
	return nil
}

func (*fixture) OnDisable(_ context.Context, tenantID string) error {
	record("disable %s", tenantID)
	return nil
}

func (*fixture) OnTenantPurge(_ context.Context, tenantID string) error {
	record("purge %s", tenantID)
	return nil
}

func (*fixture) OnUninstall(context.Context) error {
	record("uninstall lifecycle=%s", os.Getenv(pluginsdk.LifecycleEnv))
	return nil
}

func record(format string, args ...any) {
	file, err := os.OpenFile(os.Getenv("HOOK_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintf(file, format+"\n", args...)
}

func main() {
	pluginsdk.Serve(&fixture{})
}
