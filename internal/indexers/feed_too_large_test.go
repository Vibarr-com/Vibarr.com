package indexers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
)

func TestOversizedFeedIsReportedWithoutCountingAsFailure(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()

	item := `<item><title>Some.Movie.2020.720p.WEB-DL-GRP</title><enclosure url="https://dl.example.invalid/1.nzb" length="1000" type="application/x-nzb"/><description>` +
		strings.Repeat("x", 64<<10) + `</description></item>`
	body := `<?xml version="1.0"?><rss version="2.0"><channel>` + strings.Repeat(item, 70) + `</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	ix, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "BigFeed", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, _, err := svc.SearchAll(ctx, "movie", ""); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range list {
		if got.ID != ix.ID {
			continue
		}
		if got.ConsecutiveFailures != 0 || got.HealthStatus == "cooldown" {
			t.Fatalf("oversized feed counted as failure: failures=%d status=%q", got.ConsecutiveFailures, got.HealthStatus)
		}
		if !strings.Contains(got.LastError, "larger than 4 MB") {
			t.Fatalf("last_error = %q, want a feed-size message", got.LastError)
		}
		return
	}
	t.Fatal("indexer not listed")
}
