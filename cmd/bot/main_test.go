package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	var out bytes.Buffer

	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))

	return &out
}

// godotenv quotes the offending part of a malformed file in its error, which can be the token.
func TestEnvLoadFailureNeverQuotesTheFile(t *testing.T) {
	const secret = "123456789:AAFexampleexampleexampleexample12345"

	for name, content := range map[string]string{
		"unterminated quote": "TELEGRAM_BOT_TOKEN=\"" + secret + "\n",
		"invalid variable":   "MY-VAR=1\nTELEGRAM_BOT_TOKEN=" + secret + "\n",
	} {
		_, err := godotenv.Parse(strings.NewReader(content))
		if err == nil {
			t.Fatalf("%s: expected godotenv to reject the file", name)
		}

		if !strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: premise broken, godotenv no longer quotes the file: %v", name, err)
		}

		out := captureLogs(t)
		logEnvLoadFailure(err)

		if strings.Contains(out.String(), secret) || !strings.Contains(out.String(), "Failed to load .env file") {
			t.Fatalf("%s: unexpected log output %s", name, out.String())
		}
	}
}

func TestMissingEnvFileIsStillExplained(t *testing.T) {
	_, err := godotenv.Read("/nonexistent-dir/.env")

	out := captureLogs(t)
	logEnvLoadFailure(err)

	if !strings.Contains(out.String(), "no such file") {
		t.Fatalf("a missing .env should keep its reason, got %s", out.String())
	}
}
