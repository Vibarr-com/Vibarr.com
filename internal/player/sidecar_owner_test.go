package player

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSidecarSubtitleBelongsToTheLongestMatchingVideo(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Film (2001)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"Film.mkv", "Film.Extended.mkv", "Film 2.mkv",
		"Film.en.srt", "Film.Extended.en.srt", "Film 2.en.srt",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][]string{
		"Film.mkv":          {"Film (2001)/Film.en.srt"},
		"Film.Extended.mkv": {"Film (2001)/Film.Extended.en.srt"},
		"Film 2.mkv":        {"Film (2001)/Film 2.en.srt"},
	}
	for video, subs := range want {
		if got := SidecarSubtitles(root, "Film (2001)/"+video); !reflect.DeepEqual(got, subs) {
			t.Errorf("SidecarSubtitles(%s) = %v, want %v", video, got, subs)
		}
	}
	files, err := ScanLibrary(root, 0)
	if err != nil || len(files) != 3 {
		t.Fatalf("scan: %v, %d files", err, len(files))
	}
	for _, f := range files {
		if !reflect.DeepEqual(f.Subtitles, want[f.Name]) {
			t.Errorf("scan %s subtitles = %v, want %v", f.Name, f.Subtitles, want[f.Name])
		}
	}
}
