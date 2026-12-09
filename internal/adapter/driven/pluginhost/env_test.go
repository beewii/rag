package pluginhost

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestPluginEnvNeverInheritsTheHost(t *testing.T) {
	t.Setenv("RAG_DATABASE_URL", "postgres://secret@db/app")
	t.Setenv("RAG_PLUGIN_EXAMPLE_TOKEN", "secret")
	t.Setenv("GOMEMLIMIT", "1GiB")
	for _, tt := range []struct {
		memLimit  string
		own       map[string]string
		lifecycle string
		want      []string
	}{
		{want: []string{"PLUGIN_LOG_LEVEL=DEBUG"}},
		{memLimit: "512MiB", want: []string{"PLUGIN_LOG_LEVEL=DEBUG", "GOMEMLIMIT=512MiB"}},
		{own: map[string]string{"TOKEN": "t", "DATABASE_URL": "postgres://plugin@db/app"}, want: []string{"PLUGIN_LOG_LEVEL=DEBUG", "DATABASE_URL=postgres://plugin@db/app", "TOKEN=t"}},
		// Only an uninstall start is marked.
		{own: map[string]string{"TOKEN": "t"}, lifecycle: "uninstall", want: []string{"PLUGIN_LOG_LEVEL=DEBUG", "PLUGIN_LIFECYCLE=uninstall", "TOKEN=t"}},
	} {
		env := pluginEnv(slog.LevelDebug, tt.memLimit, tt.own, tt.lifecycle)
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
