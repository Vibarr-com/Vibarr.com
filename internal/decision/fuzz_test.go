package decision

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

var fuzzSeedTitles = []string{
	"Movie.Title.2020.1080p.WEB-DL.x264-GRP(1)(2) (3)-Obfuscated-xpost [rartv][x265]",
	"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC.TrueHD.7.1.Atmos-VXT",
	"The.Office.US.S05E14E15.720p.BluRay.x264-DEMUND",
	"[SubsNow] Sousou no Frieren - 28 (1080p) [8D9B6A5C].mkv",
	"The.Daily.Show.2026.12.11.Guest.Name.1080p.WEB.h264-EDITA",
	"Show Season 1-3 Complete 1080p WEB-DL DDP5 1 H 264-GRP",
	"Movie (2020) [1080p] [BluRay] [5.1] [YTS.MX]",
	"9f8e7d6c5b4a3210fedcba9876543210",
	"Amélie.2001.FRENCH.1080p.BluRay.x264-GRP",
	"Movie.2020.1080p.WEB-DL.x264-GRP-Obfuscated-xpost (1) (2) [rarbg]",
	"",
	"-",
	"[]",
	"S01E01",
	"\x00\xff\xfe.2020.1080p",
}

var (
	validResolutions = map[string]bool{"2160p": true, "1080p": true, "720p": true, "480p": true, "unknown": true}
	validSources     = map[string]bool{"remux": true, "bluray": true, "web-dl": true, "webrip": true, "hdtv": true, "br_disk": true, "cam": true, "screener": true, "dvdrip": true, "unknown": true}
	validCodecs      = map[string]bool{"vvc": true, "av1": true, "hevc": true, "h264": true, "unknown": true}
)

// checkParseInvariants asserts the structural guarantees every caller of Parse relies on.
func checkParseInvariants(t *testing.T, raw string, p ParsedRelease) {
	t.Helper()
	if p.Raw != raw {
		t.Fatalf("Raw not preserved")
	}
	if !validResolutions[p.Resolution] {
		t.Fatalf("invalid resolution %q for %q", p.Resolution, raw)
	}
	if !validSources[p.Source] {
		t.Fatalf("invalid source %q for %q", p.Source, raw)
	}
	if !validCodecs[p.Codec] {
		t.Fatalf("invalid codec %q for %q", p.Codec, raw)
	}
	if p.HDR == nil || p.Audio == nil || p.Flags == nil {
		t.Fatalf("nil slice in parse result for %q", raw)
	}
	for _, list := range [][]string{p.HDR, p.Audio, p.Flags} {
		seen := map[string]bool{}
		for _, v := range list {
			if seen[v] {
				t.Fatalf("duplicate entry %q in %v for %q", v, list, raw)
			}
			seen[v] = true
		}
	}
	if p.EpisodeCount < 0 || p.EpisodeCount > maxPackEpisodes {
		t.Fatalf("episode count %d out of range for %q", p.EpisodeCount, raw)
	}
	if p.SeasonCount < 0 || p.SeasonCount > 100 {
		t.Fatalf("season count %d out of range for %q", p.SeasonCount, raw)
	}
	if strings.ContainsAny(p.Group, " \t\r\n") && !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		t.Fatalf("group %q contains whitespace for %q", p.Group, raw)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range fuzzSeedTitles {
		f.Add(s, 4.5)
	}
	profiles := BuiltinProfiles()
	f.Fuzz(func(t *testing.T, raw string, size float64) {
		if len(raw) > 100<<10 {
			return
		}
		start := time.Now()
		p := Parse(raw, size)
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("Parse took %s on %d-byte input", d, len(raw))
		}
		checkParseInvariants(t, raw, p)
		if again := Parse(raw, size); !reflect.DeepEqual(p, again) && size == size {
			t.Fatalf("Parse not deterministic for %q", raw)
		}
		for _, prof := range profiles {
			v := Evaluate(p, prof)
			if v.Accepted {
				for _, fl := range p.Flags {
					if containsSlice(prof.HardRejectFlags, fl) {
						t.Fatalf("accepted release carrying hard-reject flag %q: %q", fl, raw)
					}
				}
				if len(prof.AllowedRes) > 0 && !containsSlice(prof.AllowedRes, p.Resolution) {
					t.Fatalf("accepted disallowed resolution %q: %q", p.Resolution, raw)
				}
			} else if len(v.Reasons) == 0 {
				t.Fatalf("rejected without a reason: %q", raw)
			}
		}
	})
}
