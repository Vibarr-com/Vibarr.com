package scanner

import "testing"

func FuzzParseFilename(f *testing.F) {
	for _, s := range []string{
		"Movies/Dune Part Two (2024)/Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC-GRP.mkv",
		"TV/The Office (US)/Season 05/The.Office.US.S05E14E15.720p.BluRay.x264-DEMUND.mkv",
		"Anime/[SubsNow] Sousou no Frieren - 28 (1080p) [8D9B6A5C].mkv",
		"TV/Daily Show/The.Daily.Show.2026.12.11.Guest.1080p.WEB.h264.mkv",
		"Movies/9f8e7d6c5b4a3210fedcba9876543210.mkv",
		"Show/Season 99999999999/S99999999999E99999999999.mkv",
		"a/b/c/../../.mkv",
		"",
	} {
		f.Add(s, int64(1<<30))
	}
	f.Fuzz(func(t *testing.T, rel string, size int64) {
		p := ParseFilename(rel, size)
		if p.Season < 0 || p.Episode < 0 || p.EpisodeEnd < 0 {
			t.Fatalf("negative numbers %+v", p)
		}
		_, _ = IsSampleOrExtraPath(rel, true)
		_ = LooksObfuscatedStem(rel)
	})
}
