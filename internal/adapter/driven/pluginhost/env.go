package pluginhost

import (
	"log/slog"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// pluginEnv is the whole environment of a child before go-plugin adds its
// own variables. It never inherits the host environment.
func pluginEnv(level slog.Level, memLimit string) []string {
	env := []string{pluginsdk.LogLevelEnv + "=" + level.String()}
	if memLimit != "" {
		env = append(env, "GOMEMLIMIT="+memLimit)
	}
	return env
}
