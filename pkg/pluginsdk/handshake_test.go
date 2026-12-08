// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "testing"

// The handshake, the UI headers and the plugin variables are a wire contract
// with every plugin already built, shared by every product on the SDK:
// changing one is a breaking change that must also increment
// ProtocolVersion. The expected values are literals on purpose.
func TestHandshakeIsFrozen(t *testing.T) {
	handshake := Handshake()
	if handshake.ProtocolVersion != 2 || handshake.MagicCookieKey != "PLUGIN_HOST" || handshake.MagicCookieValue != "plugin-host" {
		t.Fatalf("handshake = %+v", handshake)
	}
	if ProtocolVersion != 2 {
		t.Fatalf("protocol version = %d", ProtocolVersion)
	}
	if PluginKey != "plugin" {
		t.Fatalf("plugin key = %q", PluginKey)
	}
}

func TestWireNamesAreFrozen(t *testing.T) {
	for _, tt := range []struct{ got, want string }{
		{HeaderPrefix, "X-Plugin-"},
		{HeaderTenantID, "X-Plugin-Tenant-Id"},
		{HeaderUserID, "X-Plugin-User-Id"},
		{HeaderLocale, "X-Plugin-Locale"},
		{HeaderBasePath, "X-Plugin-Base-Path"},
		{HeaderRequestID, "X-Plugin-Request-Id"},
		{HeaderSourceURL, "X-Plugin-Source-URL"},
		{HeaderPrincipalID, "X-Plugin-Principal-Id"},
		{HeaderPlatformRole, "X-Plugin-Platform-Role"},
		{HeaderToken, "X-Plugin-Token"},
		{LogLevelEnv, "PLUGIN_LOG_LEVEL"},
		{LifecycleEnv, "PLUGIN_LIFECYCLE"},
		{LifecycleUninstall, "uninstall"},
	} {
		if tt.got != tt.want {
			t.Errorf("wire name = %q, want %q", tt.got, tt.want)
		}
	}
}
