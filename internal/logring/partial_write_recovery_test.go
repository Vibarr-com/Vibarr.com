package logring

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteErrorReopensCleanlyWithNewlineBoundary(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(nil, New(64), dir)
	defer mgr.Close()

	// Seed a truncated partial line without a trailing newline (simulating a mid-line ENOSPC).
	logPath := mgr.logFilePath()
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(`{"seq":1,"msg":"truncated`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Open a read-only handle as m.file so the next write fails, triggering recovery.
	ro, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr.fileMu.Lock()
	mgr.file = ro
	mgr.fileMu.Unlock()

	cfg := DefaultConfig()
	mgr.writeFileLine(Entry{Seq: 2, Level: "info", Source: "vibarr", Msg: "failed write"}, cfg)
	mgr.writeFileLine(Entry{Seq: 3, Level: "info", Source: "vibarr", Msg: "recovered clean line"}, cfg)

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected recovered entry on its own line, got %q", string(raw))
	}
	var got Entry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
		t.Fatalf("last log line is not valid JSON (%q): %v", lines[len(lines)-1], err)
	}
	if got.Msg != "recovered clean line" {
		t.Fatalf("last line msg = %q, want %q", got.Msg, "recovered clean line")
	}
}
