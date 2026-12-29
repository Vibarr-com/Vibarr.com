package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSearchMovieByTMDBParams(t *testing.T) {
	var gotT, gotTMDB, gotCat, gotLimit string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotT = q.Get("t")
		gotTMDB = q.Get("tmdbid")
		gotCat = q.Get("cat")
		gotLimit = q.Get("limit")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><item><title>Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-GRP</title><link>https://example.invalid/getnzb/1</link><enclosure url="https://example.invalid/getnzb/1" length="5368709120" type="application/x-nzb"/></item></channel></rss>`))
	}))
	defer ts.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm, nil)
	if _, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "TestNewznab",
		Protocol: "newznab",
		BaseURL:  ts.URL,
		APIKey:   "key1",
	}); err != nil {
		t.Fatal(err)
	}

	results, verdicts, err := svc.SearchMovieByTMDB(context.Background(), 693134, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchMovieByTMDB error: %v", err)
	}
	if gotT != "movie" || gotTMDB != "693134" || gotCat != "2000" || gotLimit != "100" {
		t.Fatalf("unexpected Newznab params: t=%q tmdbid=%q cat=%q limit=%q", gotT, gotTMDB, gotCat, gotLimit)
	}
	if len(results) != 1 || len(verdicts) != 1 {
		t.Fatalf("expected 1 result & verdict, got %d / %d", len(results), len(verdicts))
	}
}
