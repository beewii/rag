// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

func TestLogHandlerWritesHCLogLines(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(newLogHandler(&output, slog.LevelInfo))
	logger.Debug("hidden")
	logger.Warn("config saved", "tenant", "tenant-1")

	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatalf("output %q: %v", output.String(), err)
	}
	if record["@level"] != "warn" || record["@message"] != "config saved" || record["tenant"] != "tenant-1" {
		t.Fatalf("record = %v", record)
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000000Z07:00", record["@timestamp"].(string)); err != nil {
		t.Fatalf("timestamp: %v", err)
	}
}

func TestLogHandlerKeepsAUserLevelAttributeAndMapsCustomLevels(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(newLogHandler(&output, slog.LevelDebug))
	logger.Info("x", "level", "debug", "time", 42, "@level", 42)
	logger.Log(t.Context(), slog.LevelInfo+2, "y")

	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("output = %q", output.String())
	}
	var first, second map[string]any
	if err := json.Unmarshal(lines[0], &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(lines[1], &second); err != nil {
		t.Fatal(err)
	}
	if first["@level"] != "info" || first["_level"] != "debug" || first["_time"] != float64(42) || first["_@level"] != float64(42) {
		t.Fatalf("first = %v", first)
	}
	if second["@level"] != "info" {
		t.Fatalf("second = %v", second)
	}
}

func TestLogHandlerRenamesReservedGroupsAndAttributes(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(newLogHandler(&output, slog.LevelInfo))
	logger.Info("a", slog.Group("@level", "x", 1))
	logger.With("@message", 1).Info("b")
	logger.WithGroup("@timestamp").Info("c", "k", 1)
	logger.Info("d", slog.Group("", "@level", 2))
	logger.Info("e", slog.Any("", groupValuer{}))
	logger.Info("f", "msg", "user message", "level", slog.LevelError)

	for index, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("line %d %q: %v", index, line, err)
		}
		for _, key := range []string{"@level", "@message", "@timestamp"} {
			if _, ok := record[key].(string); !ok {
				t.Fatalf("line %d: %s = %#v, want the record string", index, key, record[key])
			}
		}
	}
}

type groupValuer struct{}

func (groupValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.Group("@level", "x", 1), slog.Int("@message", 2))
}

func TestLogHandlerKeepsTheRecordMessageAndLevel(t *testing.T) {
	var output bytes.Buffer
	slog.New(newLogHandler(&output, slog.LevelInfo)).Info("real", "msg", "user", "level", slog.LevelError, "_msg", "underscored")
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["@message"] != "real" || record["@level"] != "info" || record["_msg"] != "user" || record["__msg"] != "underscored" || record["_level"] != "ERROR" {
		t.Fatalf("record = %v", record)
	}
}
