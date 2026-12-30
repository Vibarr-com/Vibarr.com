package decision

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// corpusEntry is one line of testdata/corpus/*.txt (format documented in testdata/corpus/README.txt).
type corpusEntry struct {
	File   string
	Line   int
	Name   string
	Fields map[string]string
}

func (e corpusEntry) get(key, def string) string {
	if v, ok := e.Fields[key]; ok {
		return v
	}
	return def
}

func (e corpusEntry) set(key string) map[string]bool {
	out := map[string]bool{}
	for _, v := range strings.Split(e.Fields[key], ",") {
		if v = strings.TrimSpace(v); v != "" {
			out[v] = true
		}
	}
	return out
}

var corpusFiles = []string{"movies.txt", "tv.txt", "anime.txt", "misc.txt"}

func loadCorpus(t testing.TB, dir string) []corpusEntry {
	t.Helper()
	var out []corpusEntry
	for _, name := range corpusFiles {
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
			e := corpusEntry{File: name, Line: line, Name: raw[:idx], Fields: map[string]string{}}
			for _, kv := range strings.Split(raw[idx+4:], ";") {
				kv = strings.TrimSpace(kv)
				if kv == "" {
					continue
				}
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					t.Fatalf("%s:%d: bad field %q", name, line, kv)
				}
				e.Fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
			out = append(out, e)
		}
		_ = f.Close()
		if err := sc.Err(); err != nil {
			t.Fatalf("read corpus: %v", err)
		}
	}
	return out
}

func sortedKeys(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func sliceSet(items []string) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		out[it] = true
	}
	return out
}

// TestReleaseCorpusQuality checks decision.Parse against every hand-written corpus entry.
func TestReleaseCorpusQuality(t *testing.T) {
	entries := loadCorpus(t, filepath.Join("testdata", "corpus"))
	if len(entries) < 800 {
		t.Fatalf("corpus shrank to %d entries; it must keep at least 800", len(entries))
	}
	clean, knownGaps := 0, 0
	var report []string
	for _, e := range entries {
		got := Parse(e.Name, 0)
		checks := []struct{ field, want, have string }{
			{"r", e.get("r", "unknown"), got.Resolution},
			{"src", e.get("src", "unknown"), got.Source},
			{"c", e.get("c", "unknown"), got.Codec},
			{"hdr", sortedKeys(e.set("hdr")), sortedKeys(sliceSet(got.HDR))},
			{"a", sortedKeys(e.set("a")), sortedKeys(sliceSet(got.Audio))},
			{"ed", e.get("ed", "Standard"), got.Edition},
			{"f", sortedKeys(e.set("f")), sortedKeys(sliceSet(got.Flags))},
			{"g", e.get("g", ""), got.Group},
			{"svc", e.get("svc", ""), got.StreamingService},
			{"ec", e.get("ec", "0"), strconv.Itoa(got.EpisodeCount)},
		}
		if e.get("k", "") == "e" {
			checks = append(checks, struct{ field, want, have string }{"pack", e.get("pack", "0"), map[bool]string{true: "1", false: "0"}[got.SeasonPack]})
		}
		known := e.set("xq")
		bad := false
		for _, c := range checks {
			mismatch := c.want != c.have
			switch {
			case mismatch && known[c.field]:
				knownGaps++
				report = append(report, fmt.Sprintf("KNOWN %s:%d %q %s: want %q got %q", e.File, e.Line, e.Name, c.field, c.want, c.have))
			case mismatch:
				bad = true
				report = append(report, fmt.Sprintf("FAIL  %s:%d %q %s: want %q got %q", e.File, e.Line, e.Name, c.field, c.want, c.have))
				t.Errorf("%s:%d %q\n    %s: want %q, got %q", e.File, e.Line, e.Name, c.field, c.want, c.have)
			case known[c.field]:
				bad = true
				t.Errorf("%s:%d %q: field %s is listed in xq= but now parses correctly; remove the marker", e.File, e.Line, e.Name, c.field)
			}
		}
		if !bad {
			clean++
		}
	}
	t.Logf("quality corpus: %d entries, %d fully as expected (%.1f%%), %d documented known-gap fields",
		len(entries), clean, 100*float64(clean)/float64(len(entries)), knownGaps)
	if path := os.Getenv("VIBARR_CORPUS_REPORT"); path != "" {
		_ = os.WriteFile(path+".quality.txt", []byte(strings.Join(report, "\n")+"\n"), 0o644)
	}
}
