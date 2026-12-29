package logring

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestConsoleOutputIsScrubbed(t *testing.T) {
	var buf bytes.Buffer
	h := NewSlogHandler(slog.NewTextHandler(&buf, nil), New(16))
	lg := slog.New(h).With("password", "with-secret-a1", "url", "http://h/api?apikey=with-secret-a2")
	lg.Error("fetch http://u:msg-secret-b1@h/x failed",
		"err", errors.New("GET http://h/api?apikey=err-secret-c1: EOF"),
		"api_key", "attr-secret-d1")
	lg.WithGroup("g").Info("grouped", "token", "grp-secret-e1")
	out := buf.String()
	for _, s := range []string{"with-secret-a1", "with-secret-a2", "msg-secret-b1", "err-secret-c1", "attr-secret-d1", "grp-secret-e1"} {
		if strings.Contains(out, s) {
			t.Fatalf("console output leaks %q:\n%s", s, out)
		}
	}
	if !strings.Contains(out, "failed") || !strings.Contains(out, "grouped") {
		t.Fatalf("messages missing:\n%s", out)
	}
}
