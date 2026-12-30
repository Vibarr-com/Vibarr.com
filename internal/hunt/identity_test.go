package hunt_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/hunt"
)

func TestMatchIdentityMoviesAndEpisodes(t *testing.T) {
	movieTgt := hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Dune", Year: 2021}
	if ok, reason := hunt.MatchIdentity("Dune.2021.2160p.UHD.BluRay.REMUX.DV-FraMeSToR", movieTgt); !ok {
		t.Fatalf("expected Dune 2021 match, got rejected: %s", reason)
	}
	if ok, _ := hunt.MatchIdentity("Dune.Part.Two.2024.2160p.WEB-DL-FLUX", movieTgt); ok {
		t.Fatalf("Dune (2021) must reject Dune Part Two (2024)")
	}
	if ok, _ := hunt.MatchIdentity("Dune.1984.2160p.REMUX-OLD", movieTgt); ok {
		t.Fatalf("Dune (2021) must reject Dune (1984)")
	}
	if ok, _ := hunt.MatchIdentity("Dune.Prophecy.S01E01.2160p.WEB-DL", movieTgt); ok {
		t.Fatalf("movie target must reject TV episode")
	}

	epTgt := hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Severance", Season: 1, Episode: 2}
	if ok, reason := hunt.MatchIdentity("Severance.S01E02.2160p.WEB-DL.DDP5.1.DV-NTb", epTgt); !ok {
		t.Fatalf("expected Severance S01E02 match, got rejected: %s", reason)
	}
	if ok, reason := hunt.MatchIdentity("Severance.S01E01-E02.1080p.WEB-DL", epTgt); !ok {
		t.Fatalf("expected multi-episode S01E01-E02 to match E02, got rejected: %s", reason)
	}
	if ok, reason := hunt.MatchIdentity("Severance.S01.2160p.WEB-DL", epTgt); !ok {
		t.Fatalf("expected S01 season pack to match S01E02, got rejected: %s", reason)
	}
	if ok, _ := hunt.MatchIdentity("Severance.S01E05.2160p.WEB-DL", epTgt); ok {
		t.Fatalf("S01E02 target must reject S01E05")
	}
	if ok, _ := hunt.MatchIdentity("Silo.S01E02.2160p.WEB-DL", epTgt); ok {
		t.Fatalf("Severance target must reject Silo S01E02")
	}

	// Pipe-separated alternate title matches cleanly
	altTgt := hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Attack on Titan", Season: 4, Episode: 1}
	if ok, reason := hunt.MatchIdentity("Shingeki no Kyojin | Attack on Titan S04E01 1080p", altTgt); !ok {
		t.Fatalf("expected pipe alt title to match Attack on Titan, got rejected: %s", reason)
	}
}

func TestTitlesMatchRealWorldAndAnime(t *testing.T) {
	cases := []struct {
		name    string
		tgt     hunt.TargetIdentity
		release string
		want    bool
	}{
		{"apostrophe", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Grey's Anatomy", Season: 20, Episode: 1}, "Greys.Anatomy.S20E01.1080p.WEB-DL", true},
		{"ampersand", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Law & Order", Season: 23, Episode: 2}, "Law.and.Order.S23E02.1080p.WEB-DL", true},
		{"article_and_country", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "The Office", Season: 3, Episode: 4}, "Office.US.S03E04.1080p.WEB-DL", true},
		{"dotted_acronym", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "S.W.A.T.", Season: 7, Episode: 1}, "SWAT.S07E01.1080p.WEB-DL", true},
		{"diacritic_french", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Amélie", Year: 2001}, "Amelie.2001.1080p.BluRay.x265", true},
		{"german_umlaut_ae", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Ärger", Year: 2022}, "Aerger.2022.1080p.WEB-DL", true},
		{"german_umlaut_a", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Ärger", Year: 2022}, "Arger.2022.1080p.WEB-DL", true},
		{"disambig_series_year", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Doctor Who", Season: 13, Episode: 1}, "Doctor.Who.2005.S13E01.1080p.WEB-DL", true},
		{"slash_alt_title", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Money Heist", Season: 1, Episode: 1}, "La Casa de Papel / Money Heist S01E01 1080p", true},
		{"whole_title_year_1917", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "1917", Year: 2019}, "1917.2019.2160p.UHD.BluRay", true},
		{"whole_title_year_2012", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "2012", Year: 2009}, "2012.2009.1080p.BluRay", true},
		{"sequel_guard_dune", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Dune", Year: 2021}, "Dune.Part.Two.2021.1080p.WEB-DL", false},
		{"sequel_guard_blade_runner_target_2049", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Blade Runner 2049", Year: 2017}, "Blade.Runner.2017.1080p.BluRay", false},
		{"sequel_guard_blade_runner_cand_2049", hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: "Blade Runner", Year: 1982}, "Blade.Runner.2049.1982.1080p.BluRay", false},
		{"anime_abs_mismatch_blocks_s01e05", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Frieren", Season: 1, Episode: 5, Absolute: 17}, "[SubsPlease] Frieren - 05 [1080p]", false},
		{"anime_abs_match", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Frieren", Season: 1, Episode: 5, Absolute: 17}, "[SubsPlease] Frieren - 17 [1080p]", true},
		{"scene_episode_match", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Show", Season: 2, Episode: 1, SceneSeason: 1, SceneEpisode: 13}, "Show.S01E13.1080p.WEB-DL", true},
		{"multi_season_pack_hit", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Show", Season: 2, Episode: 4}, "Show.S01-S03.1080p.BluRay", true},
		{"single_season_pack_miss", hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: "Show", Season: 2, Episode: 4}, "Show.S01.1080p.BluRay", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := hunt.MatchIdentity(tc.release, tc.tgt)
			if got != tc.want {
				t.Fatalf("MatchIdentity(%q, %+v) = %v (%s), want %v", tc.release, tc.tgt, got, reason, tc.want)
			}
		})
	}
}

func TestBuildMovieQueriesUnicodeAndRuneCap(t *testing.T) {
	q1 := hunt.BuildMovieQueries("Amélie", 2001)
	if len(q1) == 0 || q1[0] != "Amelie 2001" {
		t.Fatalf("expected Amelie 2001, got %v", q1)
	}
	q2 := hunt.BuildMovieQueries("Pokémon: Detective Pikachu", 2019)
	if len(q2) == 0 || q2[0] != "Pokemon Detective Pikachu 2019" {
		t.Fatalf("expected Pokemon Detective Pikachu 2019, got %v", q2)
	}
	q3 := hunt.BuildMovieQueries("千と千尋の神隠し", 2001)
	if len(q3) == 0 || !strings.Contains(q3[0], "千と千尋の神隠し") {
		t.Fatalf("expected CJK query preserved, got %v", q3)
	}
	longTitle := strings.Repeat("あ", 200)
	q4 := hunt.BuildMovieQueries(longTitle, 0)
	if len(q4) == 0 || !utf8.ValidString(q4[0]) || utf8.RuneCountInString(q4[0]) > 120 {
		t.Fatalf("expected valid UTF-8 <= 120 runes, got len=%d valid=%v", utf8.RuneCountInString(q4[0]), utf8.ValidString(q4[0]))
	}
}
