// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "context"

type hostClientKey struct{}

// ContextWithHostClient returns ctx carrying client. Plugin request handlers
// read it with HostClientFromContext; plugin tests use it to inject a fake.
func ContextWithHostClient(ctx context.Context, client HostClient) context.Context {
	return context.WithValue(ctx, hostClientKey{}, client)
}

// HostClientFromContext returns the client carried by ctx, or nil.
func HostClientFromContext(ctx context.Context) HostClient {
	client, _ := ctx.Value(hostClientKey{}).(HostClient)
	return client
}
