package hunt

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/vibarr/vibarr/internal/scanner"
)

// identityEntry is one line of ../decision/testdata/corpus/*.txt (format in README.txt there).
type identityEntry struct {
	File   string
	Line   int
	Name   string
	Fields map[string]string
}

func (e identityEntry) get(key, def string) string {
	if v, ok := e.Fields[key]; ok {
		return v
	}
	return def
}

func (e identityEntry) num(key string) int {
	n, _ := strconv.Atoi(e.get(key, "0"))
	return n
}

func (e identityEntry) known(field string) bool {
	for _, v := range strings.Split(e.Fields["xi"], ",") {
		if strings.TrimSpace(v) == field {
			return true
		}
	}
	return false
}

func loadIdentityCorpus(t testing.TB) []identityEntry {
	t.Helper()
	dir := filepath.Join("..", "decision", "testdata", "corpus")
	var out []identityEntry
	for _, name := range []string{"movies.txt", "tv.txt", "anime.txt", "misc.txt"} {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("open corpus: %v", err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		line := 0
		for sc.Scan() {
			line++
			raw := sc.Text()
			if strings.TrimSpace(raw) == "" || strings.HasPrefix(raw, "#") {
				continue
			}
			idx := strings.Index(raw, " ## ")
			if idx < 0 {
				t.Fatalf("%s:%d: missing ' ## ' separator", name, line)
			}
			e := identityEntry{File: name, Line: line, Name: raw[:idx], Fields: map[string]string{}}
			for _, kv := range strings.Split(raw[idx+4:], ";") {
				if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
					e.Fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
			out = append(out, e)
		}
		_ = f.Close()
	}
	return out
}

// corpusTitleKey compares titles ignoring case, punctuation, spacing and Latin diacritics, so the
// corpus asserts WHICH words form the title rather than how a parser happens to punctuate them.
func corpusTitleKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(scanner.FoldLatinDiacritics(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// parseLikeHunt parses a release title exactly the way MatchIdentity does.
func parseLikeHunt(releaseTitle string) scanner.Parsed {
	safeRel := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(releaseTitle)
	return scanner.ParseFilename(safeRel+".mkv", 0)
}

// TestReleaseCorpusIdentity checks title / year / season / episode extraction for every corpus entry
// through the same call path hunt uses, then round-trips each clean entry through MatchIdentity.
func TestReleaseCorpusIdentity(t *testing.T) {
	entries := loadIdentityCorpus(t)
	if len(entries) < 600 {
		t.Fatalf("corpus shrank to %d entries; it must keep at least 600", len(entries))
	}
	asserted, clean, knownGaps := 0, 0, 0
	var report []string
	for _, e := range entries {
		kind := e.get("k", "?")
		if kind == "?" {
			continue
		}
		asserted++
		p := parseLikeHunt(e.Name)
		wantKind := map[string]scanner.Kind{"m": scanner.KindMovie, "e": scanner.KindEpisode, "u": scanner.KindUnknown}[kind]
		b2s := func(b bool) string {
			if b {
				return "1"
			}
			return "0"
		}
		checks := []struct{ field, want, have string }{
			{"k", string(wantKind), string(p.Kind)},
			{"t", corpusTitleKey(e.get("t", "")), corpusTitleKey(p.Title)},
			{"y", e.get("y", "0"), strconv.Itoa(p.Year)},
			{"s", e.get("s", "0"), strconv.Itoa(p.Season)},
			{"e", e.get("e", "0"), strconv.Itoa(p.Episode)},
			{"ee", e.get("ee", "0"), strconv.Itoa(p.EpisodeEnd)},
			{"se", e.get("se", "0"), strconv.Itoa(p.SeasonEnd)},
			{"pack", e.get("pack", "0"), b2s(p.IsSeasonPack)},
			{"abs", e.get("abs", "0"), strconv.Itoa(p.Absolute)},
			{"date", e.get("date", ""), p.AirDate},
		}
		bad, gap := false, false
		for _, c := range checks {
			mismatch := c.want != c.have
			switch {
			case mismatch && e.known(c.field):
				gap = true
				knownGaps++
				report = append(report, fmt.Sprintf("KNOWN %s:%d %q %s: want %q got %q", e.File, e.Line, e.Name, c.field, c.want, c.have))
			case mismatch:
				bad = true
				report = append(report, fmt.Sprintf("FAIL  %s:%d %q %s: want %q got %q", e.File, e.Line, e.Name, c.field, c.want, c.have))
				t.Errorf("%s:%d %q\n    %s: want %q, got %q", e.File, e.Line, e.Name, c.field, c.want, c.have)
			case e.known(c.field):
				// The filename parser lives in another package; a fixed gap only needs its marker removed.
				t.Logf("%s:%d %q: field %s is listed in xi= but now parses correctly; remove the marker", e.File, e.Line, e.Name, c.field)
			}
		}
		if bad {
			continue
		}
		clean++
		if gap || e.num("ee")-e.num("e") > 6 {
			// Known-gap entries cannot round-trip; wide batches are refused for single-episode hunts by design.
			continue
		}

		// Round trip: the release must match its own identity and must not match a different one.
		title := e.get("t", "")
		var tgt TargetIdentity
		if kind == "m" {
			tgt = TargetIdentity{Kind: TargetMovieSlot, Title: title, Year: e.num("y")}
		} else {
			tgt = TargetIdentity{Kind: TargetEpisode, Title: title, Season: e.num("s"), Episode: e.num("e"), Absolute: e.num("abs"), AirDate: e.get("date", "")}
			if e.get("pack", "0") == "1" {
				tgt.Episode = 3
			}
		}
		if ok, reason := MatchIdentity(e.Name, tgt); !ok {
			t.Errorf("%s:%d %q does not match its own identity %+v: %s", e.File, e.Line, e.Name, tgt, reason)
		}
		other := tgt
		other.Title = "Completely Unrelated Other Title"
		if ok, _ := MatchIdentity(e.Name, other); ok {
			t.Errorf("%s:%d %q matched an unrelated title", e.File, e.Line, e.Name)
		}
		if kind == "m" && tgt.Year > 0 {
			wrongYear := tgt
			wrongYear.Year += 7
			if ok, _ := MatchIdentity(e.Name, wrongYear); ok {
				t.Errorf("%s:%d %q matched the same title with a release year 7 years off", e.File, e.Line, e.Name)
			}
		}
		if kind == "e" && e.get("pack", "0") != "1" && e.get("date", "") == "" {
			wrongEp := tgt
			wrongEp.Episode = max(e.num("e"), e.num("ee")) + 1
			wrongEp.Absolute = 0
			if e.num("abs") > 0 {
				wrongEp.Absolute = max(e.num("abs"), e.num("ee")) + 1
			}
			if ok, _ := MatchIdentity(e.Name, wrongEp); ok {
				t.Errorf("%s:%d %q matched the next episode (%d)", e.File, e.Line, e.Name, wrongEp.Episode)
			}
			wrongSeason := tgt
			wrongSeason.Season += 1
			wrongSeason.Absolute = 0
			if ok, _ := MatchIdentity(e.Name, wrongSeason); ok && e.num("abs") == 0 {
				t.Errorf("%s:%d %q matched the same episode number of the next season", e.File, e.Line, e.Name)
			}
		}
	}
	t.Logf("identity corpus: %d entries, %d with asserted identity, %d as expected (%.1f%%), %d documented known-gap fields",
		len(entries), asserted, clean, 100*float64(clean)/float64(asserted), knownGaps)
	if path := os.Getenv("VIBARR_CORPUS_REPORT"); path != "" {
		_ = os.WriteFile(path+".identity.txt", []byte(strings.Join(report, "\n")+"\n"), 0o644)
	}
}
