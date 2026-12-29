package scanner

import (
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
)

func TestCycle144ShowFolderYearReconciliationAndYearInTitleScoring(t *testing.T) {
	// 1. Year-like number inside TV show title reconciled with parent folder.
	p1 := ParseFilename("TV/Space 1999 (1975)/Season 01/Space.1999.S01E01.1080p.BluRay.mkv", 0)
	if p1.Kind != KindEpisode || p1.Title != "Space 1999" || p1.Year != 1975 || p1.Season != 1 || p1.Episode != 1 {
		t.Fatalf("Space 1999 folder reconciliation failed: %+v", p1)
	}

	// 2. Numeric year-title show inherits release year from parent folder.
	p2 := ParseFilename("TV/1923 (2022)/Season 01/1923.S01E02.1080p.WEB-DL.mkv", 0)
	if p2.Kind != KindEpisode || p2.Title != "1923" || p2.Year != 2022 || p2.Season != 1 || p2.Episode != 2 {
		t.Fatalf("1923 folder year inheritance failed: %+v", p2)
	}

	// 3. NxNN format also reconciles year-in-title with parent folder.
	p3 := ParseFilename("TV/Space 1999 (1975)/Season 01/Space.1999.1x03.mkv", 0)
	if p3.Kind != KindEpisode || p3.Title != "Space 1999" || p3.Year != 1975 || p3.Season != 1 || p3.Episode != 3 {
		t.Fatalf("NxNN folder reconciliation failed: %+v", p3)
	}

	// 4. Unrelated parent folder must NOT overwrite filename title or inject wrong year.
	p4 := ParseFilename("TV/Other Show (2020)/Season 01/Severance.S01E01.1080p.mkv", 0)
	if p4.Kind != KindEpisode || p4.Title != "Severance" || p4.Year != 0 {
		t.Fatalf("unrelated folder leaked into Severance parse: %+v", p4)
	}

	// 5. Standalone file without folder still scores high against the true year-in-title TMDB hit.
	standaloneTV := ParseFilename("Space.1999.S01E01.1080p.mkv", 0)
	scTV := scoreMatch(standaloneTV, metadata.MovieSearchHit{TMDBID: 1234, MediaType: "tv", Title: "Space 1999", Year: 1975, Rating: 7.4})
	if scTV < 85 {
		t.Fatalf("expected Space 1999 standalone score >= 85, got %d (parsed=%+v)", scTV, standaloneTV)
	}

	standaloneMovie := ParseFilename("Wonder.Woman.1984.1080p.WEB-DL.mkv", 0)
	scGood := scoreMatch(standaloneMovie, metadata.MovieSearchHit{TMDBID: 464052, MediaType: "movie", Title: "Wonder Woman 1984", Year: 2020, Rating: 6.5})
	scWrong := scoreMatch(standaloneMovie, metadata.MovieSearchHit{TMDBID: 297762, MediaType: "movie", Title: "Wonder Woman", Year: 2017, Rating: 7.2})
	if scGood <= scWrong || scGood < 85 {
		t.Fatalf("expected Wonder Woman 1984 (%d) to beat Wonder Woman 2017 (%d)", scGood, scWrong)
	}
}
