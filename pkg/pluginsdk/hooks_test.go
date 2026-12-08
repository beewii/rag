// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// hookedPlugin implements every hook, records each call and fails with err.
type hookedPlugin struct {
	describingPlugin
	mu    sync.Mutex
	calls []string
	err   error
}

func (p *hookedPlugin) record(call string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, call)
	return p.err
}

func (p *hookedPlugin) OnEnable(_ context.Context, tenantID string) error {
	return p.record("enable " + tenantID)
}

func (p *hookedPlugin) OnDisable(_ context.Context, tenantID string) error {
	return p.record("disable " + tenantID)
}

func (p *hookedPlugin) OnTenantPurge(_ context.Context, tenantID string) error {
	return p.record("purge " + tenantID)
}

func (p *hookedPlugin) OnUninstall(context.Context) error { return p.record("uninstall") }

func (p *hookedPlugin) HandleEvent(_ context.Context, event Event) error {
	return p.record(fmt.Sprintf("event %s %d %s %s %s %s %s %s", event.ID, event.Sequence, event.Type, event.TenantID, event.ResourceType, event.ResourceKey, event.ETag, event.OccurredAt.Format(time.RFC3339Nano)))
}

// blockingPlugin implements OnEnable only, which waits for its context.
type blockingPlugin struct{ describingPlugin }

func (blockingPlugin) OnEnable(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func callHooks(ctx context.Context, client *Client) []error {
	_, enable := client.Plugin.OnEnable(ctx, &pluginv1.OnEnableRequest{TenantId: "t1"})
	_, disable := client.Plugin.OnDisable(ctx, &pluginv1.OnDisableRequest{TenantId: "t2"})
	_, purge := client.Plugin.OnTenantPurge(ctx, &pluginv1.OnTenantPurgeRequest{TenantId: "t3"})
	_, uninstall := client.Plugin.OnUninstall(ctx, &pluginv1.OnUninstallRequest{})
	_, event := client.Plugin.HandleEvent(ctx, &pluginv1.HandleEventRequest{Id: "e1", Sequence: 7, Type: "member.created.v1", TenantId: "t4", ResourceType: "member", ResourceKey: `{"id":"m1"}`, Etag: "v1", OccurredAtUnixMicros: 1_700_000_000_123_456})
	return []error{enable, disable, purge, uninstall, event}
}

func TestHooksReachThePluginThatImplementsThem(t *testing.T) {
	impl := &hookedPlugin{}
	for _, err := range callHooks(t.Context(), dispense(t, impl)) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"enable t1", "disable t2", "purge t3", "uninstall", `event e1 7 member.created.v1 t4 member {"id":"m1"} v1 2023-11-14T22:13:20.123456Z`}; !slices.Equal(impl.calls, want) {
		t.Fatalf("calls = %v, want %v", impl.calls, want)
	}
}

func TestHooksReturnThePluginError(t *testing.T) {
	impl := &hookedPlugin{err: errors.New("not ready")}
	for index, err := range callHooks(t.Context(), dispense(t, impl)) {
		if err == nil || status.Code(err) == codes.OK {
			t.Fatalf("hook %d error = %v", index, err)
		}
	}
}

func TestHooksAPluginDoesNotImplementSucceed(t *testing.T) {
	for index, err := range callHooks(t.Context(), dispense(t, &describingPlugin{})) {
		if err != nil {
			t.Fatalf("hook %d of a plugin without hooks = %v", index, err)
		}
	}
}

func TestAHookFailingWithUnimplementedIsAFailure(t *testing.T) {
	impl := &hookedPlugin{err: status.Error(codes.Unimplemented, "downstream method missing")}
	for index, err := range callHooks(t.Context(), dispense(t, impl)) {
		if status.Code(err) != codes.Unknown {
			t.Fatalf("hook %d = %v, want Unknown", index, err)
		}
	}
}

// A timeout inside the hook, while its own call still runs, is a failure.
func TestAnInnerTimeoutOfAHookIsAFailure(t *testing.T) {
	for _, inner := range []error{fmt.Errorf("query: %w", context.DeadlineExceeded), status.Error(codes.DeadlineExceeded, "downstream call"), status.Error(codes.Canceled, "downstream call")} {
		impl := &hookedPlugin{err: inner}
		for index, err := range callHooks(t.Context(), dispense(t, impl)) {
			if status.Code(err) != codes.Unknown {
				t.Fatalf("hook %d returning %v = %v, want Unknown", index, inner, err)
			}
		}
	}
}

// A hook stopped by the deadline of its call says so.
func TestAHookStoppedByItsDeadlineSaysSo(t *testing.T) {
	client := dispense(t, &blockingPlugin{})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.Plugin.OnEnable(ctx, &pluginv1.OnEnableRequest{TenantId: "t1"}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("OnEnable past its deadline = %v", err)
	}
}

func TestHooksFollowTheCallerDeadline(t *testing.T) {
	client := dispense(t, &blockingPlugin{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.Plugin.OnEnable(ctx, &pluginv1.OnEnableRequest{TenantId: "t1"}); status.Code(err) != codes.Canceled {
		t.Fatalf("cancelled OnEnable = %v", err)
	}
}
