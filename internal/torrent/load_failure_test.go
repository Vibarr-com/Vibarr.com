package torrent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A saved torrent list that cannot be loaded must survive: untouched while the list is empty,
// and set aside under another name once there is a new list to save.
func TestTorrentUnreadableStateFileIsKept(t *testing.T) {
	const newer = `{"version":2,"torrents":[{"info_hash":"aa"}]}`
	dir := t.TempDir()
	opts := Options{ConfigDir: dir, DefaultSaveDir: func() string { return filepath.Join(dir, "save") }, AllowLocal: true,
		ListenHost: "127.0.0.1", VPNCheck: func(context.Context) (bool, string) { return true, "" }}
	cfg := DefaultConfig()
	cfg.Enabled, cfg.ListenPort = true, 0
	path := filepath.Join(dir, stateFileName)
	if err := os.WriteFile(path, []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(add []byte) {
		t.Helper()
		e := New(opts)
		if err := e.ApplyConfig(cfg); err != nil {
			t.Fatal(err)
		}
		if add != nil {
			if _, err := e.AddTorrentBytes(add, AddOptions{Paused: true}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := e.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	}

	run(nil)
	if got, _ := os.ReadFile(path); string(got) != newer {
		t.Fatalf("the unreadable list was overwritten: %s", got)
	}

	data, _ := buildTorrent(t, "new.bin", []testFile{{data: randomBytes(61, 1000)}}, 32<<10, nil, false)
	run(data)
	kept, _ := filepath.Glob(path + ".bad-*")
	if len(kept) != 1 {
		t.Fatalf("expected one kept copy of the unreadable list, got %v", kept)
	}
	if got, _ := os.ReadFile(kept[0]); string(got) != newer {
		t.Fatalf("the kept copy changed: %s", got)
	}
	again := New(opts)
	again.ensureLoaded()
	if n := len(again.ordered()); n != 1 {
		t.Fatalf("expected the new list with one torrent, got %d", n)
	}
}
