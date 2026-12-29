package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A "Specials" folder is the usual home of season 0. Episodes in it belong to the series named by
// the folder above, with that folder's year, not to a second series without a year.
func TestSpecialsFolderEpisodeKeepsSeriesTitleAndYear(t *testing.T) {
	regular := ParseFilename("TV/The Twilight Zone (1959)/Season 01/The Twilight Zone - S01E01 - Where Is Everybody.mkv", 0)
	special := ParseFilename("TV/The Twilight Zone (1959)/Specials/The Twilight Zone - S00E01 - Pilot.mkv", 0)
	if special.Kind != KindEpisode || special.Season != 0 || special.Episode != 1 {
		t.Fatalf("special parsed as kind=%s S%02dE%02d", special.Kind, special.Season, special.Episode)
	}
	if special.Title != regular.Title || special.Year != regular.Year || special.Year != 1959 {
		t.Fatalf("special = %q (%d), regular episode = %q (%d): must be the same series", special.Title, special.Year, regular.Title, regular.Year)
	}

	// A series that is itself called "Specials" keeps its name.
	own := ParseFilename("TV/Specials/01.mkv", 0)
	if own.Title == "" {
		t.Fatalf("series folder named Specials lost its title: %+v", own)
	}
}

// A zero-byte video file holds nothing to play and must not be offered for import.
func TestWalkSkipsZeroByteVideoFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, size int) {
		t.Helper()
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Movies/Real Movie (2001)/Real Movie (2001).mkv", 4096)
	write("Movies/Empty Movie (2002)/Empty Movie (2002).mkv", 0)

	cands, stats, err := Walk(context.Background(), root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || cands[0].RelPath != "Movies/Real Movie (2001)/Real Movie (2001).mkv" {
		t.Fatalf("want only the real movie as a candidate, got %+v", cands)
	}
	if stats.SkippedSmall != 1 {
		t.Fatalf("zero-byte file must be counted as skipped_small, got %+v", stats)
	}
}
