package pluginhost

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestPluginLoggerForwardsRecordsAtTheirLevel(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelInfo}))
	hclogger := pluginLogger(logger, "example", slog.LevelInfo)

	hclogger.Debug("hidden")
	hclogger.Warn("config saved", "tenant", "tenant-1")
	if _, err := (&logWriter{logger: logger.With("plugin", "example")}).Write([]byte("plain line\n")); err != nil {
		t.Fatal(err)
	}

	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("lines = %q", output.String())
	}
	var warn, plain map[string]any
	if err := json.Unmarshal(lines[0], &warn); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(lines[1], &plain); err != nil {
		t.Fatal(err)
	}
	if warn["level"] != "WARN" || warn["msg"] != "config saved" || warn["plugin"] != "example" || warn["tenant"] != "tenant-1" {
		t.Fatalf("warn record = %v", warn)
	}
	if plain["level"] != "INFO" || plain["msg"] != "plain line" {
		t.Fatalf("plain record = %v", plain)
	}
}

func TestPluginLoggerKeepsRecordsAtACustomHostLevel(t *testing.T) {
	var output bytes.Buffer
	level := slog.LevelInfo + 2
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: level}))
	if _, err := (&logWriter{logger: logger, floor: level}).Write([]byte(`{"@level":"info","@message":"passed the plugin filter"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte("passed the plugin filter")) {
		t.Fatalf("record dropped at a custom host level: %q", output.String())
	}
}

func TestHCLogLevelFollowsTheHost(t *testing.T) {
	for level, want := range map[slog.Level]string{slog.LevelDebug: "debug", slog.LevelInfo: "info", slog.LevelWarn: "warn", slog.LevelError: "error"} {
		if got := hclogLevel(level).String(); got != want {
			t.Errorf("hclogLevel(%s) = %s, want %s", level, got, want)
		}
	}
}
