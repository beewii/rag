// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "github.com/hashicorp/go-plugin"

// ProtocolVersion changes whenever the gRPC interface breaks compatibility.
// The host refuses a plugin built for another version.
const ProtocolVersion = 1

// PluginKey names the plugin in the go-plugin plugin set on both sides.
const PluginKey = "plugin"

// Handshake is shared by the host and every plugin binary. The cookie only
// tells a binary that the host started it; ProtocolVersion carries
// compatibility.
func Handshake() plugin.HandshakeConfig {
	return plugin.HandshakeConfig{
		ProtocolVersion:  ProtocolVersion,
		MagicCookieKey:   "RAG_PLUGIN",
		MagicCookieValue: "rag-plugin",
	}
}
