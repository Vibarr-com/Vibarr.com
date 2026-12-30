package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSearchTVByTMDBParams(t *testing.T) {
	var gotT, gotTMDB, gotSeason, gotEp, gotCat string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotT = q.Get("t")
		gotTMDB = q.Get("tmdbid")
		gotSeason = q.Get("season")
		gotEp = q.Get("ep")
		gotCat = q.Get("cat")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><item><title>Severance.S02E01.1080p.WEB-DL.DDP5.1.H.264-GRP</title><link>https://example.invalid/getnzb/2</link><enclosure url="https://example.invalid/getnzb/2" length="2147483648" type="application/x-nzb"/></item></channel></rss>`))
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
		Name:     "TestTVNewznab",
		Protocol: "newznab",
		BaseURL:  ts.URL,
		APIKey:   "key1",
	}); err != nil {
		t.Fatal(err)
	}

	results, verdicts, err := svc.SearchTVByTMDB(context.Background(), 95396, 2, 1, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchTVByTMDB error: %v", err)
	}
	if gotT != "tvsearch" || gotTMDB != "95396" || gotSeason != "2" || gotEp != "1" || gotCat != "5000" {
		t.Fatalf("unexpected params: t=%q tmdbid=%q season=%q ep=%q cat=%q", gotT, gotTMDB, gotSeason, gotEp, gotCat)
	}
	if len(results) != 1 || len(verdicts) != 1 {
		t.Fatalf("expected 1 result & verdict, got %d / %d", len(results), len(verdicts))
	}
}
