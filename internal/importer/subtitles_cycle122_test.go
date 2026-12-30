package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCycle122SubtitleTagHIAndExtendedLanguagesAndTechCut(t *testing.T) {
	cases := map[string]string{
		"2_HI_English":                           "en.sdh",
		"HI.English":                             "en.sdh",
		"English_HI":                             "en.sdh",
		"3_HI":                                   "hi",
		"Hindi":                                  "hi",
		"It.2026.12.10.en":                       "en",
		"One.Piece.S21E1105.en.forced":           "en.forced",
		"Show.S01E01.1080i.DDP5.1.es-419.forced": "es-419.forced",
		"Film.2025.FRENCH.CA":                    "fr-CA",
		"Film.2025.en-US.sdh":                    "en.sdh",
		"4_Czech":                                "cs",
		"5_Turkish_Forced":                       "tr.forced",
		"6_Ukrainian":                            "uk",
		"7_Norwegian_nb":                         "no",
	}
	for raw, want := range cases {
		got := normalizeSubtitleTag(subtitleSuffixFromFullStem(raw))
		if got != want {
			t.Errorf("subtitle tag(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCycle122SingleEpisodeFlatSubsAndSeasonPackIsolationAndPGS(t *testing.T) {
	root := t.TempDir()
	mediaDir := filepath.Join(root, "media")

	// 1. Single-episode release with flat Subs/ (no nested episode dir) + a sample video in srcDir
	// MUST import full English, Forced, HI->SDH, and Blu-ray PGS .sup sidecars without collision.
	epSrc := filepath.Join(root, "staging", "Severance.S02E03.1080p.WEB-DL")
	epSubs := filepath.Join(epSrc, "Subs")
	epDstDir := filepath.Join(mediaDir, "TV", "Severance", "Season 02")
	_ = os.MkdirAll(epSubs, 0o755)
	_ = os.MkdirAll(epDstDir, 0o755)

	epVid := filepath.Join(epSrc, "Severance.S02E03.1080p.WEB-DL.mkv")
	_ = os.WriteFile(epVid, []byte("episode-video"), 0o644)
	_ = os.WriteFile(filepath.Join(epSrc, "Severance.S02E03.1080p.WEB-DL-sample.mkv"), []byte("sample"), 0o644)
	_ = os.WriteFile(filepath.Join(epSubs, "2_English.srt"), []byte("en"), 0o644)
	_ = os.WriteFile(filepath.Join(epSubs, "3_English_Forced.srt"), []byte("en-forced"), 0o644)
	_ = os.WriteFile(filepath.Join(epSubs, "4_HI_English.srt"), []byte("en-sdh"), 0o644)
	_ = os.WriteFile(filepath.Join(epSubs, "5_Spanish.sup"), []byte("pgs-bytes"), 0o644)

	epDst := filepath.Join(epDstDir, "Severance - S02E03.mkv")
	got := importSidecarSubtitles(context.Background(), mediaDir, epVid, epDst, false)
	if got != 4 {
		t.Fatalf("single-episode flat Subs: imported = %d, want 4", got)
	}
	for _, want := range []string{
		"Severance - S02E03.en.srt",
		"Severance - S02E03.en.forced.srt",
		"Severance - S02E03.en.sdh.srt",
		"Severance - S02E03.es.sup",
	} {
		if _, err := os.Stat(filepath.Join(epDstDir, want)); err != nil {
			t.Fatalf("expected sidecar %s: %v", want, err)
		}
	}

	// 2. Multi-video season pack with bare Subs/2_English.srt must NOT leak the bare subtitle
	// to S01E01, while still importing episode-matched Subs/Show.S01E01.en.srt.
	packSrc := filepath.Join(root, "staging", "Show.S01.1080p.WEB-DL")
	packSubs := filepath.Join(packSrc, "Subs")
	packDstDir := filepath.Join(mediaDir, "TV", "Show", "Season 01")
	_ = os.MkdirAll(packSubs, 0o755)
	_ = os.MkdirAll(packDstDir, 0o755)

	p1 := filepath.Join(packSrc, "Show.S01E01.1080p.WEB-DL.mkv")
	p2 := filepath.Join(packSrc, "Show.S01E02.1080p.WEB-DL.mkv")
	_ = os.WriteFile(p1, []byte("ep1"), 0o644)
	_ = os.WriteFile(p2, []byte("ep2"), 0o644)
	_ = os.WriteFile(filepath.Join(packSubs, "2_French.srt"), []byte("ambiguous"), 0o644)
	_ = os.WriteFile(filepath.Join(packSubs, "Show.S01E01.1080p.en.srt"), []byte("ep1-en"), 0o644)
	_ = os.WriteFile(filepath.Join(packSubs, "Show.S01E02.1080p.es.srt"), []byte("ep2-es"), 0o644)

	p1Dst := filepath.Join(packDstDir, "Show - S01E01.mkv")
	gotPack := importSidecarSubtitles(context.Background(), mediaDir, p1, p1Dst, false)
	if gotPack != 1 {
		t.Fatalf("season pack isolation: imported = %d, want 1", gotPack)
	}
	if _, err := os.Stat(filepath.Join(packDstDir, "Show - S01E01.en.srt")); err != nil {
		t.Fatalf("expected Show - S01E01.en.srt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(packDstDir, "Show - S01E01.fr.srt")); !os.IsNotExist(err) {
		t.Fatalf("ambiguous bare Subs/2_French.srt must NOT leak in multi-video season pack")
	}

	// 3. Anime absolute-numbered episode matches nested Subs/<ep>/eng.ass by absolute episode number.
	animeSrc := filepath.Join(root, "staging", "One.Piece.Batch")
	animeSubDir := filepath.Join(animeSrc, "Subs", "[SubsPlease] One Piece - 1105 (1080p)")
	animeDstDir := filepath.Join(mediaDir, "TV", "One Piece", "Season 21")
	_ = os.MkdirAll(animeSubDir, 0o755)
	_ = os.MkdirAll(animeDstDir, 0o755)

	a1 := filepath.Join(animeSrc, "[SubsPlease] One Piece - 1105 [1080p].mkv")
	a2 := filepath.Join(animeSrc, "[SubsPlease] One Piece - 1106 [1080p].mkv")
	_ = os.WriteFile(a1, []byte("ep1105"), 0o644)
	_ = os.WriteFile(a2, []byte("ep1106"), 0o644)
	_ = os.WriteFile(filepath.Join(animeSubDir, "eng.ass"), []byte("ass-sub"), 0o644)

	a1Dst := filepath.Join(animeDstDir, "One Piece - S21E1105.mkv")
	if gotAnime := importSidecarSubtitles(context.Background(), mediaDir, a1, a1Dst, false); gotAnime != 1 {
		t.Fatalf("anime absolute nested sub: imported = %d, want 1", gotAnime)
	}
	if _, err := os.Stat(filepath.Join(animeDstDir, "One Piece - S21E1105.en.ass")); err != nil {
		t.Fatalf("expected One Piece - S21E1105.en.ass: %v", err)
	}
}
