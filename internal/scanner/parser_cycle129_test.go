package scanner_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/scanner"
)

func TestCycle129FansubBracketsYearSeasonsCompletePacksAndNxNNAltTitle(t *testing.T) {
	// 1. Leading fansub/group tags stripped on SxxExx, multi-season batches, and movies (preserving [2021] leading year).
	p1 := scanner.ParseFilename("[Judas] Black Clover (Seasons 1-4 + Extras) [1080p].mkv", 0)
	if p1.Kind != scanner.KindEpisode || !p1.IsSeasonPack || p1.Title != "Black Clover" || p1.Season != 1 || p1.SeasonEnd != 4 {
		t.Fatalf("multi-season fansub batch: got %+v", p1)
	}

	p2 := scanner.ParseFilename("[SubsPlease] Frieren S01E05 [1080p].mkv", 0)
	if p2.Kind != scanner.KindEpisode || p2.Title != "Frieren" || p2.Season != 1 || p2.Episode != 5 {
		t.Fatalf("SxxExx fansub tag: got %+v", p2)
	}

	p3 := scanner.ParseFilename("[YTS.MX] Dune (2021) 1080p.BluRay.mkv", 0)
	if p3.Kind != scanner.KindMovie || p3.Title != "Dune" || p3.Year != 2021 {
		t.Fatalf("movie group bracket: got %+v", p3)
	}

	p4 := scanner.ParseFilename("[2021] Dune.1080p.WEB-DL.mkv", 0)
	if p4.Kind != scanner.KindMovie || p4.Title != "Dune" || p4.Year != 2021 {
		t.Fatalf("leading bracketed year must stay preserved: got %+v", p4)
	}

	// 2. Year-numbered seasons (e.g. PBS Nova, MythBusters, Formula 1) in both S2024E05 and Season 2024/05.mkv layouts.
	p5 := scanner.ParseFilename("Nova.S2024E05.1080p.WEB-DL.mkv", 0)
	if p5.Kind != scanner.KindEpisode || p5.Title != "Nova" || p5.Season != 2024 || p5.Episode != 5 {
		t.Fatalf("year-season S2024E05: got %+v", p5)
	}

	p6 := scanner.ParseFilename("TV/Nova/Season 2024/05.mkv", 0)
	if p6.Kind != scanner.KindEpisode || p6.Title != "Nova" || p6.Season != 2024 || p6.Episode != 5 {
		t.Fatalf("year-season folder Season 2024/05.mkv: got %+v", p6)
	}

	// 3. Single-season COMPLETE packs without explicit resolution token.
	p7 := scanner.ParseFilename("Severance.S01.COMPLETE.mkv", 0)
	if p7.Kind != scanner.KindEpisode || !p7.IsSeasonPack || p7.Title != "Severance" || p7.Season != 1 {
		t.Fatalf("S01.COMPLETE pack: got %+v", p7)
	}

	p8 := scanner.ParseFilename("Nova.Season.2024.Complete.mkv", 0)
	if p8.Kind != scanner.KindEpisode || !p8.IsSeasonPack || p8.Title != "Nova" || p8.Season != 2024 {
		t.Fatalf("year-season complete pack: got %+v", p8)
	}

	// 4. NxNN preserves pipe-separated AltTitles.
	p9 := scanner.ParseFilename("[Group] Shingeki no Kyojin | Attack on Titan 1x02.mkv", 0)
	if p9.Kind != scanner.KindEpisode || p9.Title != "Shingeki no Kyojin" || len(p9.AltTitles) != 1 || p9.AltTitles[0] != "Attack on Titan" || p9.Season != 1 || p9.Episode != 2 {
		t.Fatalf("NxNN alt title + group strip: got %+v", p9)
	}
}
