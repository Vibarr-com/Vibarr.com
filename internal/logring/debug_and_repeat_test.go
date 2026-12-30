package logring

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestHandlerCapturesDebugWhenMinLevelIsDebug(t *testing.T) {
	ring := New(32)
	var stderrBuf bytes.Buffer
	// Next handler defaults to Info, matching main.go's stderr TextHandler.
	next := slog.NewTextHandler(&stderrBuf, nil)
	h := NewSlogHandler(next, ring)
	logger := slog.New(h)

	mgr := NewManager(nil, ring, t.TempDir())
	defer mgr.Close()

	// At default Info level, debug is filtered out.
	logger.Debug("ignored-at-info")
	if got := ring.List("debug", "", 0, 10); len(got) != 0 {
		t.Fatalf("expected 0 debug entries at default info level, got %d", len(got))
	}

	// Switch to Debug level via Manager.SaveConfig.
	cfg := mgr.GetConfig()
	cfg.MinLevel = "debug"
	if _, err := mgr.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatalf("SaveConfig(debug): %v", err)
	}

	logger.Debug("captured-at-debug", "component", "test")
	got := ring.List("debug", "captured-at-debug", 0, 10)
	if len(got) != 1 || got[0].Level != "debug" {
		t.Fatalf("expected 1 debug entry in ring after enabling debug level, got %+v", got)
	}
	if strings.Contains(stderrBuf.String(), "captured-at-debug") {
		t.Fatalf("expected Info-only stderr handler not to receive debug line, got %q", stderrBuf.String())
	}
}

func TestRepeatFilterDistinguishesLongSharedPrefixErrors(t *testing.T) {
	ring := New(64)
	h := NewSlogHandler(nil, ring)
	logger := slog.New(h)

	longPrefix := strings.Repeat("/mnt/media/movies/collection/sub/", 8) // >256 bytes
	for i := 0; i < 6; i++ {
		logger.Error("import failed", "path", fmt.Sprintf("%sunique_movie_file_%d.mkv", longPrefix, i))
	}

	got := ring.List("error", "import failed", 0, 20)
	if len(got) != 6 {
		t.Fatalf("expected all 6 distinct long-prefix errors to be preserved, got %d", len(got))
	}
}
