package decision

import (
	"strings"
	"testing"
	"time"
)

// Indexers control release titles, so Parse must stay close to linear on hostile 100 KB input.
// Each shape is compared with a plain title of the same length, which keeps the check meaningful on
// a slow or busy machine; the quadratic case this guards against was over 1000 times slower.
func TestParseStaysFastOnLongAdversarialTitles(t *testing.T) {
	n := 100 * 1024
	if raceEnabled {
		n = 16 * 1024
	}
	plain := strings.Repeat("a", n)
	baseline := time.Hour
	for i := 0; i < 3; i++ {
		start := time.Now()
		Parse(plain, 1)
		baseline = min(baseline, time.Since(start))
	}
	limit := max(40*baseline, 2*time.Second)
	shapes := map[string]string{
		"duplicate counters":        "x" + strings.Repeat("(1)", n/3),
		"spaced duplicate counters": "x" + strings.Repeat(" (1)", n/4),
		"repost suffixes":           "x" + strings.Repeat("-obfuscated", n/11),
		"tracker brackets":          "x" + strings.Repeat(" [x265]", n/7),
		"mixed trailing tags":       "x" + strings.Repeat("[x265](1)-obfuscated", n/20),
		"episode tokens":            strings.Repeat("S01E01.", n/7),
		"multi-episode chain":       "S01E01" + strings.Repeat("-E02", n/4),
		"years":                     strings.Repeat("2001.", n/5),
		"resolutions":               strings.Repeat("1080p.", n/6),
		"open brackets":             strings.Repeat("[", n/2) + strings.Repeat("]", n/2),
		"bracket groups":            strings.Repeat("[a]", n/3),
		"hyphenated groups":         strings.Repeat("x264-ab-", n/8),
		"season words":              strings.Repeat("Season 1 ", n/9),
	}
	for name, in := range shapes {
		start := time.Now()
		Parse(in, 1)
		if d := time.Since(start); d > limit {
			t.Errorf("%s: Parse took %v on %d bytes, limit %v (plain title: %v)", name, d.Round(time.Millisecond), len(in), limit.Round(time.Millisecond), baseline.Round(time.Millisecond))
		}
	}
}

func TestTrailingTagsAreStrippedBeforeTheGroup(t *testing.T) {
	cases := map[string]string{
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP (1)":                    "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP(1)(2)":                  "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP-Obfuscated":             "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP-AsRequested-Obfuscated": "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP [rartv]":                "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP[rartv] (1)-xpost":       "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP-Scrambled (3) [1080p]":  "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP-postbot [x265] (12)":    "GRP",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP - Obfuscated":           "",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP (2020)":                 "",
		"Movie.Title.2020.1080p.WEB-DL.x264-GRP-Obfuscated.Extra.Words": "",
		"Movie.Title.2020.1080p.WEB-DL.x264 [rartv]":                    "",
	}
	for title, want := range cases {
		if got := Parse(title, 2).Group; got != want {
			t.Errorf("Parse(%q).Group = %q, want %q", title, got, want)
		}
	}
}
