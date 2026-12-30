package indexers

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestParseFeedSize(t *testing.T) {
	const gib = int64(1) << 30
	cases := map[string]int64{
		"":                 0,
		"1073741824":       gib,
		" 1073741824 ":     gib,
		"1073741824.0":     gib,
		"1.073741824e9":    gib,
		"3,221,225,472":    3 * gib,
		"1.5 GB":           gib + gib/2,
		"1,5 GB":           gib + gib/2,
		"0,500 GB":         gib / 2,
		"1,234 MB":         1234 << 20,
		"1.5GiB":           gib + gib/2,
		"700 MB":           700 << 20,
		"2 TB":             2 << 40,
		"512 kB":           512 << 10,
		"900 bytes":        900,
		"-5":               0,
		"-1.5 GB":          0,
		"NaN":              0,
		"Inf":              0,
		"1e40":             0,
		"99999999999 TB":   0,
		"big":              0,
		"12 parsecs":       0,
		"0x40000000":       0,
		"9223372036854775": 9223372036854775,
	}
	for in, want := range cases {
		if got := parseFeedSize(in); got != want {
			t.Errorf("parseFeedSize(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestSearchKeepsSizesWrittenAsText(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
<channel>
  <item><title>Attr.As.Float.1080p</title><link>http://example.test/a.nzb</link>
    <newznab:attr name="size" value="4294967296.0"/></item>
  <item><title>Attr.With.Unit.2160p</title><link>http://example.test/b.nzb</link>
    <newznab:attr name="size" value="45.5 GB"/></item>
  <item><title>Enclosure.With.Commas.720p</title>
    <enclosure url="http://example.test/c.nzb" length="2,147,483,648" type="application/x-nzb"/></item>
  <item><title>Size.Element.With.Unit.1080p</title><link>http://example.test/d.nzb</link>
    <size>8 GiB</size></item>
  <item><title>Nonsense.Size.1080p</title><link>http://example.test/e.nzb</link>
    <newznab:attr name="size" value="huge"/></item>
</channel></rss>`))
	}))
	defer srv.Close()

	svc := NewService(dbm, nil)
	svc.client = srv.Client()
	ctx := context.Background()
	if _, err := svc.Add(ctx, AddIndexerInput{Name: "TextSizes", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	results, _, err := svc.SearchAll(ctx, "anything", "")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	want := map[string]float64{
		"Attr.As.Float.1080p":          4,
		"Attr.With.Unit.2160p":         45.5,
		"Enclosure.With.Commas.720p":   2,
		"Size.Element.With.Unit.1080p": 8,
		"Nonsense.Size.1080p":          0,
	}
	if len(results) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(results), len(want), results)
	}
	for _, r := range results {
		if w, ok := want[r.Title]; !ok || math.Abs(r.SizeGB-w) > 0.001 {
			t.Errorf("%s: size %.3f GB, want %.3f GB", r.Title, r.SizeGB, w)
		}
	}
}
