package hunt

import (
	"strings"
	"testing"
	"time"
)

func FuzzTitlesMatch(f *testing.F) {
	seeds := [][2]string{
		{"The Office", "The Office US"},
		{"Amélie", "Amélie"},
		{"Mr. & Mrs. Smith", "Mr and Mrs Smith"},
		{"Rocky II", "Rocky 2"},
		{"Doctor Who (2005)", "Doctor Who 2005"},
		{"Shingeki no Kyojin | Attack on Titan", "Attack on Titan"},
		{"2001: A Space Odyssey", "2001 A Space Odyssey"},
		{"", ""},
		{"The", "A"},
		{"S.W.A.T.", "SWAT"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, target, parsed string) {
		if len(target) > 100<<10 || len(parsed) > 100<<10 {
			return
		}
		start := time.Now()
		got := titlesMatch(target, parsed, nil)
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("titlesMatch took %s on %d+%d bytes", d, len(target), len(parsed))
		}
		if again := titlesMatch(target, parsed, nil); again != got {
			t.Fatalf("titlesMatch not deterministic for %q vs %q", target, parsed)
		}
		// Reflexive: a non-blank title always matches itself.
		if strings.TrimSpace(target) != "" && !titlesMatch(target, target, nil) {
			t.Fatalf("title does not match itself: %q", target)
		}
	})
}

func FuzzMatchIdentity(f *testing.F) {
	seeds := []string{
		"Dune.Part.Two.2024.2160p.WEB-DL.DV.HDR.DDP5.1.Atmos.H.265-KLYX",
		"The.Office.US.S05E14E15.720p.BluRay.x264-DEMUND",
		"[SubsNow] Sousou no Frieren - 28 (1080p) [8D9B6A5C]",
		"The.Daily.Show.2026.12.11.Guest.Name.1080p.WEB.h264-EDITA",
		"Show Season 1-3 Complete 1080p WEB-DL",
		"Face/Off (1997) 1080p BluRay",
		"A | B | C S01E01",
		"../../etc/passwd S01E01",
		"",
	}
	for _, s := range seeds {
		f.Add(s, "Dune: Part Two", 2024, 1, 1)
	}
	f.Fuzz(func(t *testing.T, release, title string, year, season, episode int) {
		if len(release) > 100<<10 || len(title) > 4<<10 {
			return
		}
		for _, kind := range []TargetKind{TargetMovieSlot, TargetEpisode} {
			tgt := TargetIdentity{Kind: kind, Title: title, Year: year, Season: season, Episode: episode}
			start := time.Now()
			ok, reason := MatchIdentity(release, tgt)
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("MatchIdentity took %s on %d-byte release", d, len(release))
			}
			if !ok && strings.TrimSpace(reason) == "" {
				t.Fatalf("rejected without a reason: %q vs %q", release, title)
			}
			if ok && reason != "" {
				t.Fatalf("accepted with a reason %q", reason)
			}
			ok2, reason2 := MatchIdentity(release, tgt)
			if ok2 != ok || reason2 != reason {
				t.Fatalf("MatchIdentity not deterministic for %q", release)
			}
		}
	})
}
