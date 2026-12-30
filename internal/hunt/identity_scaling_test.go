package hunt

import (
	"strings"
	"testing"
	"time"
)

func matchAllWays(in string) {
	MatchIdentity(in, TargetIdentity{Kind: TargetEpisode, Title: in, Season: 1, Episode: 1})
	MatchIdentity(in, TargetIdentity{Kind: TargetMovieSlot, Title: "Some Movie", Year: 2001})
	titlesMatch(in, in, []string{in})
}

// Release titles come from indexers, so matching must stay close to linear on hostile 100 KB input.
// Each shape is compared with a plain title of the same length, which keeps the check meaningful on
// a slow or busy machine.
func TestMatchIdentityStaysFastOnLongAdversarialTitles(t *testing.T) {
	n := 100 * 1024
	if raceEnabled {
		n = 16 * 1024
	}
	plain := strings.Repeat("plain words ", n/12)
	baseline := time.Hour
	for i := 0; i < 3; i++ {
		start := time.Now()
		matchAllWays(plain)
		baseline = min(baseline, time.Since(start))
	}
	limit := max(40*baseline, 3*time.Second)
	shapes := map[string]string{
		"single letters":      strings.Repeat("a ", n/2),
		"alternative titles":  strings.Repeat("ab | ", n/5),
		"slash titles":        strings.Repeat("ab / ", n/5),
		"aka chain":           strings.Repeat("a AKA b ", n/8),
		"ignorable words":     strings.Repeat("the and of ", n/11),
		"paren years":         strings.Repeat("(2001) ", n/7),
		"episode tokens":      strings.Repeat("S01E01.", n/7),
		"multi-episode chain": "S01E01" + strings.Repeat("-E02", n/4),
		"absolute numbers":    strings.Repeat("x - 01 ", n/7),
		"bracket groups":      strings.Repeat("[a]", n/3),
		"combining marks":     strings.Repeat("é", n/3),
		"duplicate counters":  "x" + strings.Repeat("(1)", n/3),
		"dots":                strings.Repeat(".", n),
		"digits":              strings.Repeat("12 ", n/3),
		"extensions":          "x" + strings.Repeat(".mkv", n/4),
	}
	for name, in := range shapes {
		start := time.Now()
		matchAllWays(in)
		if d := time.Since(start); d > limit {
			t.Errorf("%s: matching took %v on %d bytes, limit %v (plain title: %v)", name, d.Round(time.Millisecond), len(in), limit.Round(time.Millisecond), baseline.Round(time.Millisecond))
		}
	}
}
