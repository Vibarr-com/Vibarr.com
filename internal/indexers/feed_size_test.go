package indexers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
)

func TestSearchPrefersSizeAttrOverEnclosureLength(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
  <channel>
    <item>
      <title>Some.Movie.2020.720p.WEB-DL-GRP</title>
      <enclosure url="https://dl.example.invalid/1.nzb" length="183402" type="application/x-nzb"/>
      <newznab:attr name="size" value="8589934592"/>
    </item>
    <item>
      <title>Other.Movie.2020.720p.WEB-DL-GRP</title>
      <enclosure url="https://dl.example.invalid/2.nzb" length="2147483648" type="application/x-nzb"/>
    </item>
  </channel>
</rss>`))
	}))
	defer srv.Close()

	if _, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "SizeNZB", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	results, _, err := svc.SearchAll(ctx, "movie", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}
	want := map[string]float64{"Some.Movie.2020.720p.WEB-DL-GRP": 8, "Other.Movie.2020.720p.WEB-DL-GRP": 2}
	for _, r := range results {
		if r.SizeGB != want[r.Title] {
			t.Errorf("%s: size %.4f GB, want %.0f GB", r.Title, r.SizeGB, want[r.Title])
		}
	}
}
