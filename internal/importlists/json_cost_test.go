package importlists

import (
	"runtime"
	"strings"
	"testing"
)

func TestJSONFeedOfEmptyValuesStaysCheapToParse(t *testing.T) {
	for name, doc := range map[string]string{
		"empty objects": "[" + strings.Repeat("{},", (MaxFeedBytes-4)/3) + "{}]",
		"nested arrays": `[{"a":[` + strings.Repeat("[],", (MaxFeedBytes-16)/3) + `[]]}]`,
		"many keys":     `[{"k` + strings.Repeat(`":1,"k`, (MaxFeedBytes-16)/6) + `":1}]`,
	} {
		raw := []byte(doc)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, _ = ParseFeed(raw, "json")
		runtime.ReadMemStats(&after)
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 16<<20 {
			t.Errorf("%s: parsing a %d byte feed allocated %d MiB", name, len(raw), grew>>20)
		}
	}
}

func TestJSONFeedShapesStillParse(t *testing.T) {
	for _, doc := range []string{
		`[{"movie":{"title":"Inception","year":2010,"ids":{"tmdb":27205,"imdb":"tt1375666"}}}, 7, {}, {"genres":[1,2]}]`,
		`{"page":1,"results":[{"id":27205,"title":"Inception","release_date":"2010-07-15","genre_ids":[28]}]}`,
	} {
		cands, err := ParseFeed([]byte(doc), "json")
		if err != nil || len(cands) != 1 {
			t.Fatalf("ParseFeed(%s) = %+v, err=%v", doc, cands, err)
		}
		c := cands[0]
		if c.TMDBID != 27205 || c.Title != "Inception" || c.Year != 2010 || (c.MediaType != "" && c.MediaType != "movie") {
			t.Fatalf("unexpected candidate %+v from %s", c, doc)
		}
	}
	for _, bad := range []string{`[{"title":"x"}`, `{"items":[{"title":"x"}`, `{"items":{}}`, `[{"title":}]`} {
		if _, err := ParseFeed([]byte(bad), "json"); err == nil {
			t.Fatalf("ParseFeed(%s) succeeded, want an error", bad)
		}
	}
}
