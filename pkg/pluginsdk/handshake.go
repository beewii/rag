// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "github.com/hashicorp/go-plugin"

// ProtocolVersion changes whenever the contract between host and plugin
// breaks compatibility: the gRPC interface, the handshake, the UI headers or
// the variables a plugin receives. The host refuses a plugin built for
// another version.
const ProtocolVersion = 2

// PluginKey names the plugin in the go-plugin plugin set on both sides.
const PluginKey = "plugin"

// Handshake is shared by the host and every plugin binary. Its values are
// product-neutral, so one binary runs in every product built on the SDK. The
// cookie only tells a binary that a host started it; ProtocolVersion carries
// compatibility.
func Handshake() plugin.HandshakeConfig {
	return plugin.HandshakeConfig{
		ProtocolVersion:  ProtocolVersion,
		MagicCookieKey:   "PLUGIN_HOST",
		MagicCookieValue: "plugin-host",
	}
}
