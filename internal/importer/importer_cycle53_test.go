package importer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// withLinkFn swaps the os.Link seam for the duration of a test.
func withLinkFn(t *testing.T, fn func(oldname, newname string) error) {
	t.Helper()
	orig := linkFn
	linkFn = fn
	t.Cleanup(func() { linkFn = orig })
}

func cycle53Fixture(t *testing.T) (media, src string, payload []byte) {
	t.Helper()
	root := t.TempDir()
	media = filepath.Join(root, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	payload = bytes.Repeat([]byte("0123456789abcdef"), (3<<20)/16+7) // > 3 x 1 MiB copy chunks, not chunk-aligned
	src = filepath.Join(root, "src.mkv")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	return media, src, payload
}

func TestPlaceFileEXDEVCopyIsCompleteAndLeavesNoTemp_cycle53(t *testing.T) {
	media, src, payload := cycle53Fixture(t)
	withLinkFn(t, func(oldname, newname string) error {
		if oldname == src {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
		}
		return os.Link(oldname, newname)
	})
	dst := filepath.Join(media, "Movies", "X (2020)", "X (2020).mkv")
	method, err := PlaceFile(context.Background(), media, src, dst, false)
	if err != nil || method != "copy" {
		t.Fatalf("method=%q err=%v", method, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("copied content mismatch (len %d vs %d, err=%v)", len(got), len(payload), err)
	}
	if _, err := os.Stat(dst + ".vibarr.import.tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
	if srcData, err := os.ReadFile(src); err != nil || !bytes.Equal(srcData, payload) {
		t.Fatal("source must be untouched after a cross-device copy")
	}
}

func TestPlaceFileNoHardlinkSupportRenamesTemp_cycle53(t *testing.T) {
	media, src, payload := cycle53Fixture(t)
	// Filesystem without hardlinks at all (e.g. some SMB/FAT mounts): every link fails with EPERM.
	withLinkFn(t, func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	})
	dst := filepath.Join(media, "TV", "Show", "Season 01", "Show - S01E01.mkv")
	method, err := PlaceFile(context.Background(), media, src, dst, false)
	if err != nil || method != "copy" {
		t.Fatalf("method=%q err=%v", method, err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, payload) {
		t.Fatal("renamed copy content mismatch")
	}
	if _, err := os.Stat(dst + ".vibarr.import.tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
}

func TestPlaceFileCommitRaceNeverClobbersOrLeavesPartial_cycle53(t *testing.T) {
	media, src, _ := cycle53Fixture(t)
	dst := filepath.Join(media, "Movies", "Race", "Race.mkv")
	winner := []byte("another importer won the race")
	withLinkFn(t, func(oldname, newname string) error {
		if oldname == src {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
		}
		// Destination appears between our pre-check and the atomic commit.
		if err := os.WriteFile(newname, winner, 0o644); err != nil {
			return err
		}
		return os.Link(oldname, newname)
	})
	if _, err := PlaceFile(context.Background(), media, src, dst, false); !errors.Is(err, ErrTargetExists) {
		t.Fatalf("want ErrTargetExists, got %v", err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, winner) {
		t.Fatal("existing destination was clobbered by the losing copy")
	}
	if _, err := os.Stat(dst + ".vibarr.import.tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind after commit race: %v", err)
	}
}

func TestPlaceFileLowDiskAndBusyTempNeverTouchDestination_cycle53(t *testing.T) {
	media, src, _ := cycle53Fixture(t)
	withLinkFn(t, func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	})
	dst := filepath.Join(media, "Movies", "Busy", "Busy.mkv")
	if _, err := PlaceFile(context.Background(), media, src, dst, true); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("want ErrLowDisk, got %v", err)
	}
	// A fresh temp from a concurrent importer must not be stolen or removed.
	tmp := dst + ".vibarr.import.tmp"
	if err := os.WriteFile(tmp, []byte("in progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceFile(context.Background(), media, src, dst, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	if got, _ := os.ReadFile(tmp); string(got) != "in progress" {
		t.Fatal("concurrent importer's temp file was modified")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatal("no destination should exist after refused copies")
	}
}

func TestBuildTargetAndPlaceFileRejectTraversal_cycle53(t *testing.T) {
	hostile := []string{"..", "../../etc/passwd", `..\..\Windows`, "a/../../b", "./.", "\x00..", " .. "}
	for _, h := range hostile {
		for _, tgt := range []Target{
			{Kind: "movie", Title: h, Year: 2020, SlotLabel: h, Ext: ".mkv"},
			{Kind: "episode", Title: h, Season: 1, Episode: 2, Ext: ".mkv"},
			{Kind: "generic", ReleaseName: h, Ext: ".mkv"},
		} {
			rel, err := BuildTarget(tgt)
			if err != nil {
				t.Fatalf("BuildTarget(%q): %v", h, err)
			}
			for _, seg := range strings.Split(rel, "/") {
				if seg == ".." || seg == "." || seg == "" || strings.ContainsAny(seg, "\\\x00") {
					t.Fatalf("BuildTarget(%q) produced unsafe segment %q in %q", h, seg, rel)
				}
			}
		}
	}

	media, src, _ := cycle53Fixture(t)
	outside := filepath.Join(filepath.Dir(media), "escaped.mkv")
	if _, err := PlaceFile(context.Background(), media, src, outside, false); err == nil {
		t.Fatal("PlaceFile must refuse a destination outside media_dir")
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatal("file was written outside media_dir")
	}
}
