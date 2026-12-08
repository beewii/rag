// Command old-protocol is a test fixture built for protocol version 1. It
// carries the current cookie, so the host refuses it on the version alone.
package main

import (
	"context"

	goplugin "github.com/hashicorp/go-plugin"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "old-protocol", Version: "0.0.0"}, nil
}

func main() {
	handshake := pluginsdk.Handshake()
	handshake.ProtocolVersion = 1
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: handshake,
		Plugins:         goplugin.PluginSet{pluginsdk.PluginKey: &pluginsdk.GRPCPlugin{Impl: fixture{}}},
		GRPCServer:      goplugin.DefaultGRPCServer,
	})
}
