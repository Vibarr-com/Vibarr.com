package importer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestAVIReleaseIsImported(t *testing.T) {
	job := filepath.Join(t.TempDir(), "Night.of.the.Living.Dead.1968.DVDRip")
	if err := os.MkdirAll(job, 0o755); err != nil {
		t.Fatal(err)
	}
	body := append([]byte("RIFF\x00\x00\x00\x00AVI LIST"), make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(job, "Night.of.the.Living.Dead.1968.DVDRip.avi"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	videos, err := PickVideos(job, Options{})
	if err != nil || len(videos) != 1 || filepath.Ext(videos[0].Path) != ".avi" {
		t.Fatalf("want the .avi picked, got %v err=%v", videos, err)
	}
	rel, err := BuildTarget(Target{Kind: "movie", Title: "Night of the Living Dead", Year: 1968, Ext: ".AVI"})
	if err != nil || rel != "Movies/Night of the Living Dead (1968)/Night of the Living Dead (1968).avi" {
		t.Fatalf("avi target: %q err=%v", rel, err)
	}
	if d, ok := media.DemuxerForExt(".avi"); !ok || d != "avi" {
		t.Fatalf("an imported .avi must be probed with the avi demuxer, got %q %v", d, ok)
	}
}
