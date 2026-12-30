package importer

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestSubtitlesOfAReplacedVideoAreRemoved(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"Movie (2020) [1080p].en.srt",
		"Movie (2020) [1080p].en.forced.srt",
		"Movie (2020) [1080p].srt",
		"Movie (2020) [1080p].idx",
		"Movie (2020) [1080p].nfo",
		"Movie (2020) [1080p].Directors.Cut.Extended.Version.en.srt",
		"Movie (2020) [2160p].mkv",
		"Movie (2020) [2160p].en.srt",
		"Movie (2020) [1080p].Part2.mkv",
		"Movie (2020) [1080p].Part2.en.srt",
		"Other Movie (2019).en.srt",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removeSubtitlesOf(filepath.Join(dir, "Movie (2020) [1080p].mkv"))

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{
		"Movie (2020) [1080p].Directors.Cut.Extended.Version.en.srt",
		"Movie (2020) [1080p].Part2.en.srt",
		"Movie (2020) [1080p].Part2.mkv",
		"Movie (2020) [1080p].nfo",
		"Movie (2020) [2160p].en.srt",
		"Movie (2020) [2160p].mkv",
		"Other Movie (2019).en.srt",
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("left in folder: %q\nwant: %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("left in folder: %q\nwant: %q", got, want)
		}
	}
}
