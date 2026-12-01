package logging

import (
	"fmt"
	"log/slog"
)

// TelegoLogger adapts slog to the telego.Logger interface so library output
// goes through the same (scrubbing) handler as the rest of the application.
type TelegoLogger struct{}

// Debugf discards the message. telego's debug lines carry the raw API payloads (message text, user
// names, chat titles) and the scrubber only knows secrets, so they are never logged, as before when
// telego ran with its default logger and debug output off.
func (TelegoLogger) Debugf(string, ...any) {}

// Errorf logs at error level.
func (TelegoLogger) Errorf(format string, args ...any) {
	slog.Error("telego: " + fmt.Sprintf(format, args...))
}
