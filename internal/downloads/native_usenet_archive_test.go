package downloads

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/unpack"
)

type zipEntry struct {
	name string
	data []byte
	mode os.FileMode
}

func writeZip(t *testing.T, path string, entries []zipEntry) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An archive entry never lands outside the job folder, whatever its name says.
func TestUnpackKeepsArchiveEntriesInsideTheJobFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "job")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZip(t, filepath.Join(dir, "release.zip"), []zipEntry{
		{name: "movie.mkv", data: []byte("video")},
		{name: "../escaped.txt", data: []byte("outside")},
	})
	_ = finalizeNativeJob(context.Background(), dir, 0, 10, "")
	if _, err := os.Lstat(filepath.Join(root, "escaped.txt")); err == nil {
		t.Fatal("an archive entry was written outside the job folder")
	}
}

// Links never reach the importer, whether they arrive in an archive or are already in the folder.
func TestUnpackRemovesLinksFromARelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating links needs extra rights on Windows")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "movie.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(dir, "extras")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../etc/passwd", filepath.Join(dir, "sub", "subs.srt")); err != nil {
		t.Fatal(err)
	}
	err := finalizeNativeJob(context.Background(), dir, 0, 10, "")
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want the job to fail on the planted links, got %v", err)
	}
	for _, p := range []string{"extras", "sub/subs.srt"} {
		if _, lerr := os.Lstat(filepath.Join(dir, p)); lerr == nil {
			t.Errorf("planted link %s is still there", p)
		}
	}
	if _, serr := os.Stat("/etc/passwd"); serr != nil {
		t.Fatal("cleanup followed a link out of the job folder")
	}

	zipDir := t.TempDir()
	writeZip(t, filepath.Join(zipDir, "release.zip"), []zipEntry{
		{name: "movie.mkv", data: []byte("video")},
		{name: "extras", data: []byte("/etc"), mode: os.ModeSymlink | 0o777},
	})
	_ = finalizeNativeJob(context.Background(), zipDir, 0, 10, "")
	if info, lerr := os.Lstat(filepath.Join(zipDir, "extras")); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("a link stored in an archive was created on disk")
	}
}

// An honest archive that does not fit above the reserved free space pauses the job for the
// user; it is not the release's fault.
func TestUnpackThatDoesNotFitIsALocalFault(t *testing.T) {
	dir := t.TempDir()
	writeZip(t, filepath.Join(dir, "release.zip"), []zipEntry{{name: "movie.mkv", data: bytes.Repeat([]byte("v"), 64<<10)}})
	const moreThanAnyDrive = int64(1) << 60
	err := finalizeNativeJobReserving(context.Background(), dir, 0, 10, "", moreThanAnyDrive)
	if err == nil {
		t.Fatal("unpacking must stop when it would eat into the reserved free space")
	}
	reason, local := localUnpackFault(err)
	if !local || !strings.Contains(reason, "Low-Disk") {
		t.Fatalf("want a low-disk pause, got local=%v reason=%q err=%v", local, reason, err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "movie.mkv")); serr == nil {
		t.Fatal("the archive was unpacked despite the reserve")
	}
	if _, serr := os.Stat(filepath.Join(dir, "release.zip")); serr != nil {
		t.Fatal("the archive must stay so the job can resume after space is freed")
	}
}

// Failures that are this computer's fault pause the job with a plain reason; a damaged release
// does not.
func TestUnpackFaultsOfThisComputerPauseTheJob(t *testing.T) {
	for _, kind := range []unpack.Kind{unpack.KindNoTool, unpack.KindIO, unpack.KindDiskFull} {
		reason, local := localUnpackFault(&unpack.Error{Kind: kind, Archive: "release.rar", Detail: "detail"})
		if !local || !strings.HasPrefix(reason, "Paused") {
			t.Errorf("kind %v: want a pause, got local=%v reason=%q", kind, local, reason)
		}
	}
	if reason, local := localUnpackFault(&unpack.Error{Kind: unpack.KindCorrupt, Archive: "release.rar"}); local {
		t.Errorf("a damaged archive is the release's fault, got pause reason %q", reason)
	}
}

func TestUnpackRejectsExecutablesInRelease(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"movie.mkv": "video", "codec-setup.exe": "MZ"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := finalizeNativeJob(context.Background(), dir, 0, 10, "")
	if err == nil || !strings.Contains(err.Error(), "dangerous") {
		t.Fatalf("an executable next to the video must fail the release, got %v", err)
	}
}
