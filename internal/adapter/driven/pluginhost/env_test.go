package pluginhost

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestPluginEnvNeverInheritsTheHost(t *testing.T) {
	t.Setenv("RAG_DATABASE_URL", "postgres://secret@db/app")
	t.Setenv("GOMEMLIMIT", "1GiB")
	for _, tt := range []struct {
		memLimit string
		want     []string
	}{
		{want: []string{"RAG_PLUGIN_LOG_LEVEL=DEBUG"}},
		{memLimit: "512MiB", want: []string{"RAG_PLUGIN_LOG_LEVEL=DEBUG", "GOMEMLIMIT=512MiB"}},
	} {
		env := pluginEnv(slog.LevelDebug, tt.memLimit)
		if !slices.Equal(env, tt.want) {
			t.Fatalf("env = %v, want %v", env, tt.want)
		}
		for _, variable := range env {
			if strings.Contains(variable, "secret") {
				t.Fatalf("host variable leaked: %q", variable)
			}
		}
	}
}
