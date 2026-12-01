package logging

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// telego logs the raw API payloads (message text, user names) at debug level; none of it may
// reach the application log, even with debug logging on.
func TestTelegoLoggerDropsDebugPayloads(t *testing.T) {
	var out bytes.Buffer

	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))

	TelegoLogger{}.Debugf("API response %s: %s", "getUpdates", `{"text":"private message","first_name":"Alice"}`)

	if out.Len() != 0 {
		t.Fatalf("debug payloads must not be logged, got %s", out.String())
	}

	TelegoLogger{}.Errorf("request %d failed", 7)

	if !strings.Contains(out.String(), "telego: request 7 failed") {
		t.Fatalf("errors must still be logged, got %q", out.String())
	}
}
