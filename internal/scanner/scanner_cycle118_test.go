package scanner

import (
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
)

func TestExternalIDTagsParentEditionAnd4DigitEpisodes_Cycle118(t *testing.T) {
	// 1. Jellyfin [tmdb-...] and Plex {imdb-...} / {tvdb-...} tags never pollute Title.
	p1 := ParseFilename("Movies/Dune (2021) [tmdb-438631]/Dune (2021) [tmdb-438631].mkv", 4e9)
	if p1.Kind != KindMovie || p1.Title != "Dune" || p1.Year != 2021 || p1.TMDBID != 438631 {
		t.Fatalf("[tmdb-...] parse failed: %+v", p1)
	}
	p2 := ParseFilename("Movies/Dune (2021) {imdb-tt1160419}/Dune (2021) {imdb-tt1160419}.mkv", 4e9)
	if p2.Kind != KindMovie || p2.Title != "Dune" || p2.Year != 2021 {
		t.Fatalf("{imdb-...} leaked into title: %+v", p2)
	}
	p3 := ParseFilename("TV/Severance (2022) {tvdb-371980}/Season 01/S01E01.mkv", 2e9)
	if p3.Kind != KindEpisode || p3.Title != "Severance" || p3.Year != 2022 || p3.Season != 1 || p3.Episode != 1 {
		t.Fatalf("{tvdb-...} leaked into TV show title: %+v", p3)
	}

	// 2. Parent folder {edition-Final Cut} is inherited when filename omits it.
	pEd := ParseFilename("Movies/Blade Runner (1982) {edition-Final Cut}/Blade Runner (1982).mkv", 12e9)
	if pEd.Title != "Blade Runner" || pEd.Year != 1982 || pEd.Edition != "Final Cut" {
		t.Fatalf("parent folder edition not inherited: %+v", pEd)
	}

	// 3. 4-digit episode numbers (One Piece E1105+) parse as episodes (not movies!).
	p4 := ParseFilename("TV/One Piece/Season 21/One.Piece.S21E1105.1080p.WEB-DL.mkv", 1.5e9)
	if p4.Kind != KindEpisode || p4.Season != 21 || p4.Episode != 1105 || p4.Title != "One Piece" {
		t.Fatalf("4-digit episode S21E1105 failed: %+v", p4)
	}
	p4Range := ParseFilename("TV/One Piece/Season 21/One.Piece.S21E1105-E1106.1080p.mkv", 3e9)
	if p4Range.Kind != KindEpisode || p4Range.Episode != 1105 || p4Range.EpisodeEnd != 1106 {
		t.Fatalf("4-digit multi-episode S21E1105-E1106 failed: %+v", p4Range)
	}
	p4Dir := ParseFilename("TV/One Piece/Season 21/1105.mkv", 1.5e9)
	if p4Dir.Kind != KindEpisode || p4Dir.Season != 21 || p4Dir.Episode != 1105 || p4Dir.Title != "One Piece" {
		t.Fatalf("4-digit bare episode in Season 21 folder failed: %+v", p4Dir)
	}

	// 4. reQualCut stops movie titles cleanly before 1080i / 576p / DVDRip / Open Matte / Final Cut.
	pCut := ParseFilename("Movies/Blade.Runner.Final.Cut.1080i.HDTV.H.264.mkv", 5e9)
	if pCut.Title != "Blade Runner" {
		t.Fatalf("expected reQualCut to strip Final Cut / 1080i, got %q", pCut.Title)
	}
	pMatte := ParseFilename("Movies/Spider-Man.Open.Matte.576p.DVDRip.mkv", 2e9)
	if pMatte.Title != "Spider-Man" {
		t.Fatalf("expected reQualCut to strip Open Matte / 576p / DVDRip, got %q", pMatte.Title)
	}

	// 5. Plex inline & folder extras skipped cleanly.
	for _, extraPath := range []string{
		"Movies/Dune (2021)/Dune-behindthescenes.mkv",
		"Movies/Dune (2021)/Dune-proof.mkv",
		"Movies/Dune (2021)/Proof/proof.mp4",
		"Movies/Dune (2021)/Bonus Features/making_of.mkv",
	} {
		if skip, _ := IsSampleOrExtraPath(extraPath, false); !skip {
			t.Errorf("expected extra path %q to be skipped", extraPath)
		}
	}
}

func TestUnicodeDiceAndAltTitleScoring_Cycle118(t *testing.T) {
	// 1. Non-Latin CJK & Korean & accented titles compute real Unicode bigram similarity (not 0.0!).
	if sim := diceSimilarity("千と千尋の神隠し", "千と千尋の神隠し"); sim != 1.0 {
		t.Fatalf("exact Japanese diceSimilarity = %v, want 1.0", sim)
	}
	if sim := diceSimilarity("千と千尋の神隠し", "千と千尋"); sim < 0.5 {
		t.Fatalf("partial Japanese diceSimilarity = %v, want >= 0.5", sim)
	}
	if sim := diceSimilarity("기생충", "기생충"); sim != 1.0 {
		t.Fatalf("Korean diceSimilarity = %v, want 1.0", sim)
	}
	if sim := diceSimilarity("Amélie", "Amélie"); sim != 1.0 {
		t.Fatalf("accented European diceSimilarity = %v, want 1.0", sim)
	}

	// 2. scoreMatch uses AltTitles so pipe-separated dual-title anime matches English TMDB title with high score!
	p := ParseFilename("Shingeki no Kyojin | Attack on Titan S04E01 1080p.mkv", 1e9)
	hit := metadata.MovieSearchHit{TMDBID: 1429, MediaType: "tv", Title: "Attack on Titan", Year: 2013, Rating: 8.7}
	score := scoreMatch(p, hit)
	if score < 85 {
		t.Fatalf("expected AltTitle match score >= 85 for Attack on Titan, got %d (parsed=%+v)", score, p)
	}
}
