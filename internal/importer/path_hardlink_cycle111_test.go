package importer

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestApplyPathMapsWindowsExtendedUNC(t *testing.T) {
	maps := []PathMap{
		{Remote: `\\nas\downloads`, Local: `/data/staging`},
	}
	got := ApplyPathMaps(`\\?\UNC\nas\downloads\Dune.2024\movie.mkv`, maps)
	want := filepath.Join("/data/staging", "Dune.2024", "movie.mkv")
	if got != want {
		t.Fatalf("ApplyPathMaps extended UNC = %q, want %q", got, want)
	}
}

func TestProbeHardlinkRejectsOverlappingDirsAndExplainsEROFS(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "media")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	// Same directory
	pSame := ProbeHardlink(dir, dir)
	if pSame.OK || !strings.Contains(strings.ToLower(pSame.Reason), "same directory") {
		t.Fatalf("expected same-directory error, got %+v", pSame)
	}

	// Nested directory
	pNested := ProbeHardlink(dir, sub)
	if pNested.OK || !strings.Contains(strings.ToLower(pNested.Reason), "nested") {
		t.Fatalf("expected nested-directory error, got %+v", pNested)
	}

	// EROFS plain-English hint
	reason, hint := DescribeLinkError(syscall.EROFS)
	if !strings.Contains(strings.ToLower(reason), "read-only") || !strings.Contains(hint, ":ro") {
		t.Fatalf("expected read-only reason and :ro hint, got reason=%q hint=%q", reason, hint)
	}
}
