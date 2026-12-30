package api

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestMalformedEnvTrustedOriginsLogsWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	_ = newHostingState("", "https://vibarr.example/with-path")
	if !strings.Contains(buf.String(), "VIBARR_TRUSTED_ORIGINS") {
		t.Fatalf("expected warning log for malformed VIBARR_TRUSTED_ORIGINS, got %q", buf.String())
	}
}
