package pluginhost

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/hashicorp/go-hclog"
)

// pluginLogger is the go-plugin logger of one plugin. go-plugin logs its own
// events and the plugin stderr lines through it; hclog writes them as JSON
// lines that logWriter re-emits through the injected logger.
func pluginLogger(logger *slog.Logger, name string, level slog.Level) hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{
		Name:       name,
		Level:      hclogLevel(level),
		JSONFormat: true,
		Output:     &logWriter{logger: logger.With("plugin", name), floor: level},
	})
}

func hclogLevel(level slog.Level) hclog.Level {
	switch {
	case level < slog.LevelInfo:
		return hclog.Debug
	case level < slog.LevelWarn:
		return hclog.Info
	case level < slog.LevelError:
		return hclog.Warn
	default:
		return hclog.Error
	}
}

func slogLevel(level any) slog.Level {
	switch hclog.LevelFromString(stringValue(level)) {
	case hclog.Trace, hclog.Debug:
		return slog.LevelDebug
	case hclog.Warn:
		return slog.LevelWarn
	case hclog.Error:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

// logWriter re-emits each record at its level, raised to floor: the plugin
// already filtered at the host level, and a custom host level such as INFO+2
// would otherwise drop a record that arrives rounded down to info.
type logWriter struct {
	logger *slog.Logger
	floor  slog.Level
}

func (w *logWriter) Write(data []byte) (int, error) {
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		// UseNumber keeps integers above 2^53 exact.
		var record map[string]any
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		if err := decoder.Decode(&record); err != nil {
			w.logger.Info(string(line))
			continue
		}
		level, message := max(slogLevel(record["@level"]), w.floor), stringValue(record["@message"])
		for _, key := range []string{"@level", "@message", "@module", "@timestamp", "@caller"} {
			delete(record, key)
		}
		keys := make([]string, 0, len(record))
		for key := range record {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		attrs := make([]slog.Attr, 0, len(keys))
		for _, key := range keys {
			attrs = append(attrs, slog.Any(key, record[key]))
		}
		w.logger.LogAttrs(context.Background(), level, message, attrs...)
	}
	return len(data), nil
}
