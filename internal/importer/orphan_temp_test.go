package importer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// copyImportFixture returns an empty media root and a source file spanning several copy chunks.
func copyImportFixture(t *testing.T) (media, src string, payload []byte) {
	t.Helper()
	root := t.TempDir()
	media = filepath.Join(root, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	payload = bytes.Repeat([]byte("0123456789abcdef"), (3<<20)/16+7)
	src = filepath.Join(root, "src.mkv")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	return media, src, payload
}

// A copy import that was killed mid-write (kill -9, power loss, OOM) leaves "<target>.vibarr.import.tmp"
// behind. No process is writing it any more, so the next attempt must clear it and finish the import.
// Answering "another import is actively writing this target" for longer than the sweep keeps
// retrying (about 52 minutes) would get the finished download quarantined as failed.
func TestPlaceFileRecoversOrphanTempLeftByCrash(t *testing.T) {
	media, src, payload := copyImportFixture(t)
	withLinkFn(t, func(oldname, newname string) error {
		if filepath.Ext(oldname) == ".tmp" {
			return os.Link(oldname, newname)
		}
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	})
	dst := filepath.Join(media, "Movies", "Crashed (1951)", "Crashed (1951).mkv")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := dst + ".vibarr.import.tmp"
	if err := os.WriteFile(tmp, []byte("partial bytes from the killed run"), 0o644); err != nil {
		t.Fatal(err)
	}
	idle := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(tmp, idle, idle); err != nil {
		t.Fatal(err)
	}

	method, err := PlaceFile(context.Background(), media, src, dst, false)
	if err != nil {
		t.Fatalf("import must recover from an orphaned temp file, got %v", err)
	}
	if method != "copy" {
		t.Fatalf("method = %q, want copy", method)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("destination is not a complete copy (err=%v, %d of %d bytes)", err, len(got), len(payload))
	}
	if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
		t.Fatal("orphaned temp file must be gone after the import")
	}
}

// A temp file this process is writing right now is never stolen, however old its timestamp looks
// (a stalled network share can leave mtime behind for minutes).
func TestPlaceFileNeverStealsTempOfRunningImport(t *testing.T) {
	media, src, _ := copyImportFixture(t)
	withLinkFn(t, func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	})
	dst := filepath.Join(media, "Movies", "Running (1952)", "Running (1952).mkv")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := dst + ".vibarr.import.tmp"
	if err := os.WriteFile(tmp, []byte("in progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	idle := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(tmp, idle, idle); err != nil {
		t.Fatal(err)
	}
	activeImportTemps.Store(tmp, struct{}{})
	t.Cleanup(func() { activeImportTemps.Delete(tmp) })

	if _, err := PlaceFile(context.Background(), media, src, dst, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy while this process is writing the temp file, got %v", err)
	}
	if got, _ := os.ReadFile(tmp); string(got) != "in progress" {
		t.Fatal("running import's temp file was modified")
	}
}
