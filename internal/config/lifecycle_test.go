package config

import "testing"

func TestLifecycleRetentionAndPollingBounds(t *testing.T) {
	clearAuthEnvironment(t)
	for _, tc := range []struct{ key, value string }{{"DELETION_RETENTION", "0s"}, {"DELETION_RETENTION", "87601h"}, {"PURGE_POLL_INTERVAL", "0s"}, {"PURGE_POLL_INTERVAL", "2h"}} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid lifecycle policy accepted")
			}
		})
	}
}
