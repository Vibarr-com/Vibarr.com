package importer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPickVideosNamesAnUnsupportedVideoFormat(t *testing.T) {
	dir := t.TempDir()
	job := filepath.Join(dir, "Some.Movie.2008.1080p")
	if err := os.MkdirAll(job, 0o755); err != nil {
		t.Fatal(err)
	}
	body := append([]byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11}, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(job, "Some.Movie.2008.1080p.wmv"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(job, "readme.nfo"), []byte("info"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := PickVideos(job, Options{})
	if !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("want ErrUnsupportedFormat for a folder that only holds a .wmv, got %v", err)
	}

	// A supported video beside it is imported as before.
	mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(job, "Some.Movie.2008.1080p.mkv"), mkv, 0o644); err != nil {
		t.Fatal(err)
	}
	videos, err := PickVideos(job, Options{})
	if err != nil || len(videos) != 1 || filepath.Ext(videos[0].Path) != ".mkv" {
		t.Fatalf("want the .mkv picked, got %v err=%v", videos, err)
	}

	// A folder with no video at all keeps the old answer, which is retried.
	empty := filepath.Join(dir, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PickVideos(empty, Options{}); !errors.Is(err, ErrNoPlayableVideo) {
		t.Fatalf("want ErrNoPlayableVideo for an empty folder, got %v", err)
	}
}

func TestUnsupportedFormatSaysWhyPerFileType(t *testing.T) {
	cases := map[string]string{
		".wmv": "Windows Media", ".asf": "Windows Media", ".flv": "Flash",
		".mpg": "MPEG program stream", ".mpeg": "MPEG program stream",
		".ts": "transport stream", ".m2ts": "transport stream", ".mts": "transport stream",
		".vob": "DVD", ".rmvb": "RealMedia", ".ogv": "Ogg", ".3gp": "phone video", ".divx": "DivX",
	}
	for ext, want := range cases {
		dir := t.TempDir()
		name := "Some.Movie.2008.1080p" + strings.ToUpper(ext)
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := PickVideos(dir, Options{})
		if !errors.Is(err, ErrUnsupportedFormat) {
			t.Fatalf("%s: want ErrUnsupportedFormat, got %v", ext, err)
		}
		msg := err.Error()
		if !strings.Contains(msg, name) || !strings.Contains(msg, want) {
			t.Errorf("%s: message should name the file and say %q, got %q", ext, want, msg)
		}
		if !strings.Contains(msg, "and import that") {
			t.Errorf("%s: message should say what to do, got %q", ext, msg)
		}
	}
	for ext := range otherVideoExts {
		if unsupportedFormatReason(ext) == "" {
			t.Errorf("%s is refused without a reason", ext)
		}
	}
}
