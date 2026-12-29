package importer

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestProbeHardlinkSameFilesystemOK_cycle57(t *testing.T) {
	root := t.TempDir()
	stage, media := filepath.Join(root, "staging"), filepath.Join(root, "media")
	for _, d := range []string{stage, media} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := ProbeHardlink(stage, media)
	if !p.Checked || !p.OK {
		t.Fatalf("expected working hardlink probe, got %+v", p)
	}
	for _, d := range []string{stage, media} {
		ents, _ := os.ReadDir(d)
		if len(ents) != 0 {
			t.Fatalf("probe left files behind in %s: %v", d, ents)
		}
	}
}

func TestProbeHardlinkCrossDeviceExplained_cycle57(t *testing.T) {
	root := t.TempDir()
	stage, media := filepath.Join(root, "staging"), filepath.Join(root, "media")
	_ = os.MkdirAll(stage, 0o755)
	_ = os.MkdirAll(media, 0o755)
	withLinkFn(t, func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	})
	p := ProbeHardlink(stage, media)
	if !p.Checked || p.OK {
		t.Fatalf("expected failed probe, got %+v", p)
	}
	if !strings.Contains(p.Reason, "different filesystems") || p.Hint == "" {
		t.Fatalf("expected plain-English EXDEV reason + hint, got %+v", p)
	}
	if ents, _ := os.ReadDir(stage); len(ents) != 0 {
		t.Fatalf("probe temp file not cleaned up: %v", ents)
	}
}

func TestProbeHardlinkMissingDirs_cycle57(t *testing.T) {
	if p := ProbeHardlink("", "/x"); p.Checked || p.OK {
		t.Fatalf("empty staging must not be checked: %+v", p)
	}
	root := t.TempDir()
	if p := ProbeHardlink(filepath.Join(root, "nope"), root); p.Checked || p.OK || p.Reason == "" {
		t.Fatalf("missing staging must explain itself: %+v", p)
	}
}

func TestPlaceFileLowDiskExplainsHardlinkFailure_cycle57(t *testing.T) {
	media, src, _ := cycle53Fixture(t)
	withLinkFn(t, func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	})
	_, err := PlaceFile(context.Background(), media, src, filepath.Join(media, "Movies", "Y", "Y.mkv"), true)
	if !errors.Is(err, ErrLowDisk) {
		t.Fatalf("want ErrLowDisk, got %v", err)
	}
	if !strings.Contains(err.Error(), "different filesystems") {
		t.Fatalf("low-disk refusal should say why hardlink failed, got %v", err)
	}
}

func TestCopyFallbackNote_cycle57(t *testing.T) {
	if n := copyFallbackNote("hardlink", nil); n != "" {
		t.Fatalf("hardlink must have no note, got %q", n)
	}
	n := copyFallbackNote("copy", &os.LinkError{Op: "link", Err: syscall.EXDEV})
	if !strings.HasPrefix(n, "Copied instead of hardlinked.") || !strings.Contains(n, "/data") {
		t.Fatalf("unexpected note %q", n)
	}
}

func TestResolveSourceMissingPathIsActionable_cycle57(t *testing.T) {
	stage := t.TempDir()
	// Unmapped Docker path: no such directory on this host.
	_, err := ResolveSource(stage, "/downloads/complete/Movie.2024.1080p", nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("must still wrap ErrNotExist for retry logic, got %v", err)
	}
	if !strings.Contains(err.Error(), "Remote Path Mapping") {
		t.Fatalf("missing path should point at Remote Path Mapping, got %v", err)
	}
	// Mapped (with trailing slashes on both sides) but target folder missing.
	maps := []PathMap{{Remote: "/downloads/complete/", Local: stage + "/"}}
	_, err = ResolveSource(stage, "/downloads/complete/Missing.Release/", maps)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "mapped to") {
		t.Fatalf("mapped-but-missing should show mapped path, got %v", err)
	}
	// Mapped with trailing slashes and present: resolves inside staging.
	rel := filepath.Join(stage, "Present.Release")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveSource(stage, "/downloads/complete/Present.Release/", maps)
	if err != nil {
		t.Fatalf("trailing-slash mapping should resolve, got %v", err)
	}
	want, _ := filepath.EvalSymlinks(rel)
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
