package indexers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

const sampleNewznabXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <item>
      <title>Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-FraMeSToR</title>
      <link>https://example.invalid/dl/1</link>
      <enclosure url="https://example.invalid/dl/1" length="73229189120" type="application/x-nzb" />
    </item>
    <item>
      <title>Dune.Part.Two.2024.HDCAM.x264-BAD</title>
      <link>https://example.invalid/dl/2</link>
      <enclosure url="https://example.invalid/dl/2" length="2147483648" type="application/x-nzb" />
    </item>
  </channel>
</rss>`

func TestIndexerCapsSearchAndNetworkLedger(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("t") {
		case "caps":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<caps><server title="MockIndexer"/></caps>`))
		case "search":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(sampleNewznabXML))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer mock.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	movieSvc := movies.NewService(dbm)
	svc := indexers.NewService(dbm, movieSvc)
	ctx := context.Background()

	ix, err := svc.Add(ctx, indexers.AddIndexerInput{
		Name:     "MockNZB",
		Protocol: "newznab",
		BaseURL:  mock.URL,
		APIKey:   "secret-key-123",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	tested, err := svc.Test(ctx, ix.ID)
	if err != nil || tested.HealthStatus != "healthy" {
		t.Fatalf("expected healthy after Test, got status=%s err=%v", tested.HealthStatus, err)
	}

	results, verdicts, err := svc.SearchAll(ctx, "Dune Part Two", "2160p-dv-remux")
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) != 2 || len(verdicts) != 2 {
		t.Fatalf("expected 2 results and 2 verdicts, got %d/%d", len(results), len(verdicts))
	}
	if !verdicts[0].Accepted || verdicts[1].Accepted {
		t.Fatalf("expected #1 Remux accepted and #2 HDCAM rejected, got %+v", verdicts)
	}

	ledger, err := movieSvc.ListNetworkLedger(ctx)
	if err != nil || len(ledger) == 0 {
		t.Fatalf("expected mock indexer host recorded in Network Ledger, got %v err=%v", ledger, err)
	}
}
