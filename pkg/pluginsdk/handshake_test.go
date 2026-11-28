// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "testing"

// The handshake is a wire contract with every plugin already built: changing
// it is a breaking change that must also increment ProtocolVersion.
func TestHandshakeIsFrozen(t *testing.T) {
	handshake := Handshake()
	if handshake.ProtocolVersion != 1 || handshake.MagicCookieKey != "RAG_PLUGIN" || handshake.MagicCookieValue != "rag-plugin" {
		t.Fatalf("handshake = %+v", handshake)
	}
	if PluginKey != "plugin" {
		t.Fatalf("plugin key = %q", PluginKey)
	}
}
