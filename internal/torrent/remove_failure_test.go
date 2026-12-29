package torrent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When the files cannot be deleted the torrent stays in the list with the reason, so the
// removal can be tried again.
func TestTorrentRemoveKeepsTorrentWhenDeleteFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	e := newTestEngine(t, nil)
	files := testFiles()
	data, _ := buildTorrent(t, "Saved.Show", files, 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	placeSeedFiles(t, e.save, hash, "Saved.Show", files)
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the first check", func() bool { return mustStatus(t, e, hash).Complete })
	content := filepath.Join(e.save, "torrents", hash, "Saved.Show")
	if err := os.Chmod(content, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(content, 0o755) })

	if err := e.Remove(hash, true); err == nil {
		t.Skip("this filesystem deletes from a read-only folder")
	}
	st, err := e.Get(hash)
	if err != nil {
		t.Fatalf("the torrent was forgotten although its files are still there: %v", err)
	}
	if st.State != "error" || !strings.HasPrefix(st.Error, "could not delete") || st.Complete {
		t.Fatalf("expected a delete error on an unfinished torrent, got state %q error %q complete %v", st.State, st.Error, st.Complete)
	}
	if _, err := os.Stat(filepath.Join(e.metaDir(), hash+".info")); err != nil {
		t.Fatalf("the saved metadata is gone: %v", err)
	}

	e.PauseAll(false)
	if st := mustStatus(t, e, hash); st.State != "error" {
		t.Fatalf("resuming all paused torrents restarted a torrent that should be removed, got state %q", st.State)
	}

	if err := os.Chmod(content, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.Remove(hash, true); err != nil {
		t.Fatalf("the second try failed: %v", err)
	}
	if _, err := e.Get(hash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected the torrent to be gone, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.save, "torrents", hash)); !os.IsNotExist(err) {
		t.Fatalf("the torrent folder is still there: %v", err)
	}
}

// A torrent whose files are being deleted cannot be started or added again half-way.
func TestTorrentBeingRemovedDoesNotRestart(t *testing.T) {
	e := newTestEngine(t, nil)
	data, _ := buildTorrent(t, "gone.bin", []testFile{{data: randomBytes(62, 1000)}}, 32<<10, nil, false)
	st, err := e.AddTorrentBytes(data, AddOptions{Paused: true})
	if err != nil {
		t.Fatal(err)
	}
	mi, _ := ParseMetaInfo(data)
	e.mu.Lock()
	e.removing[mi.InfoHash] = true
	e.mu.Unlock()
	if err := e.Resume(st.InfoHash); err != nil {
		t.Fatal(err)
	}
	if e.lookup(mi.InfoHash).running.Load() {
		t.Fatal("a torrent that is being removed was started")
	}
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err == nil {
		t.Fatal("adding a torrent that is being removed must fail")
	}
}
