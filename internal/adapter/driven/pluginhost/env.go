package pluginhost

import (
	"log/slog"
	"maps"
	"slices"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// pluginEnv is the whole environment of a child before go-plugin adds its
// own variables: the host settings, the lifecycle operation it is started
// for, if any, then the plugin's own variables in key order. It never
// inherits the host environment.
func pluginEnv(level slog.Level, memLimit string, own map[string]string, lifecycle string) []string {
	env := []string{pluginsdk.LogLevelEnv + "=" + level.String()}
	if lifecycle != "" {
		env = append(env, pluginsdk.LifecycleEnv+"="+lifecycle)
	}
	if memLimit != "" {
		env = append(env, "GOMEMLIMIT="+memLimit)
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		env = append(env, name+"="+own[name])
	}
	return env
}
