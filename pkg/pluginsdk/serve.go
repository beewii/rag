// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/hashicorp/go-plugin"
)

// LogLevelEnv names the variable through which the host hands its log level
// to a plugin, as a slog level name such as INFO.
const LogLevelEnv = "PLUGIN_LOG_LEVEL"

// Serve runs impl until the host stops the plugin. Call it from main. The
// plugin serves no UI: Initialize reports port 0.
//
// Serve points slog.Default at stderr in the line format go-plugin forwards
// to the host log at each record's level, filtered at the host's level.
func Serve(impl Plugin) { serve(impl, nil) }

// ServeWithUI is Serve for a plugin that serves pages. ui listens on a
// loopback port and answers only the host: a request without the UI token is
// refused before ui runs. Each request carries the HostClient and the Request
// in its context. The host mounts the pages under Request.BasePath and
// renders a full document, or the fragment of an HX-Request, like its own.
func ServeWithUI(impl Plugin, ui http.Handler) { serve(impl, ui) }

// ServeWithServices is ServeWithUI, ui nil for a plugin without pages, for a
// plugin that also serves the gRPC services of a product's own protocol on
// its connection, the extension points the product's host code calls. The
// manifest lists their names in ExtensionServices.
func ServeWithServices(impl Plugin, ui http.Handler, services ...ExtensionService) {
	serve(impl, ui, services...)
}

func serve(impl Plugin, ui http.Handler, services ...ExtensionService) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(os.Getenv(LogLevelEnv))); err != nil {
		level = slog.LevelInfo
	}
	slog.SetDefault(slog.New(newLogHandler(os.Stderr, level)))
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: Handshake(),
		Plugins:         plugin.PluginSet{PluginKey: &GRPCPlugin{Impl: impl, UI: ui, Extensions: services}},
		GRPCServer:      plugin.DefaultGRPCServer,
	})
}

// newLogHandler writes JSON lines with the @level, @message and @timestamp
// keys of hclog, which go-plugin parses on the host side.
func newLogHandler(output io.Writer, level slog.Level) slog.Handler {
	return reservedKeys{slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level, ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
		if len(groups) > 0 {
			return attr
		}
		switch attr.Key {
		case slog.LevelKey:
			// A user attribute may also be named level; only the record level
			// carries a slog.Level.
			if level, ok := attr.Value.Any().(slog.Level); ok {
				return slog.String("@level", hclogLevelName(level))
			}
			return attr
		case slog.MessageKey:
			return slog.String("@message", attr.Value.String())
		case slog.TimeKey:
			// A user attribute may also be named time.
			if attr.Value.Kind() == slog.KindTime {
				return slog.String("@timestamp", attr.Value.Time().Format("2006-01-02T15:04:05.000000Z07:00"))
			}
		}
		return attr
	}})}
}

// reservedKeys renames the top-level keys of user attributes and groups that
// start with @, or that are named like a built-in key (time, level, msg,
// source). go-plugin reads the @ keys as hclog metadata and asserts their
// type, so one would crash its log reader, and a user msg or level would
// replace the record's. slog never passes a group through ReplaceAttr, hence a
// handler; ReplaceAttr then only sees the built-ins at the top level.
type reservedKeys struct {
	slog.Handler
}

func (h reservedKeys) Handle(ctx context.Context, record slog.Record) error {
	renamed := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		renamed.AddAttrs(renameReserved(attr))
		return true
	})
	return h.Handler.Handle(ctx, renamed)
}

func (h reservedKeys) WithAttrs(attrs []slog.Attr) slog.Handler {
	renamed := make([]slog.Attr, len(attrs))
	for index, attr := range attrs {
		renamed[index] = renameReserved(attr)
	}
	return reservedKeys{h.Handler.WithAttrs(renamed)}
}

func (h reservedKeys) WithGroup(name string) slog.Handler {
	return reservedKeys{h.Handler.WithGroup(renameKey(name))}
}

func renameReserved(attr slog.Attr) slog.Attr {
	// A LogValuer may resolve to a group; an unnamed group is inlined, so its
	// members are top-level keys.
	attr.Value = attr.Value.Resolve()
	if attr.Key == "" && attr.Value.Kind() == slog.KindGroup {
		members := attr.Value.Group()
		renamed := make([]any, len(members))
		for index, member := range members {
			renamed[index] = renameReserved(member)
		}
		return slog.Group("", renamed...)
	}
	attr.Key = renameKey(attr.Key)
	return attr
}

// renameKey prefixes an underscore, also to keys that already start with one,
// so two different user keys never meet after renaming.
func renameKey(key string) string {
	switch {
	case strings.HasPrefix(key, "@"), strings.HasPrefix(key, "_"), key == slog.TimeKey, key == slog.LevelKey, key == slog.MessageKey, key == slog.SourceKey:
		return "_" + key
	}
	return key
}

// hclogLevelName maps a slog level, custom ones included, to the nearest
// level name go-plugin recognizes.
func hclogLevelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warn"
	default:
		return "error"
	}
}
