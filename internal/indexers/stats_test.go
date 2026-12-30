package indexers_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
)

const sampleRSSFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Public.Domain.Film.1928.1080p.WEB.H264</title>
    <link>https://indexer.example.test/getnzb/1</link>
    <enclosure url="https://indexer.example.test/getnzb/1" length="1073741824" type="application/x-nzb" />
  </item>
</channel></rss>`

func openStatsTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func TestIndexerLeaderboardStatsAndSecretExclusion(t *testing.T) {
	dbm := openStatsTestDB(t)
	ctx := context.Background()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(sampleRSSFeed))
	}))
	defer fastSrv.Close()

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failure", http.StatusBadGateway)
	}))
	defer failSrv.Close()

	svc := indexers.NewService(dbm, nil)

	secretKeyA := "CANARY_INDEXER_KEY_ALPHA_9911"
	secretKeyB := "CANARY_INDEXER_KEY_BETA_8822"
	idxA, err := svc.Add(ctx, indexers.AddIndexerInput{
		Name:     "Alpha Usenet",
		Protocol: "newznab",
		BaseURL:  fastSrv.URL,
		APIKey:   secretKeyA,
	})
	if err != nil {
		t.Fatalf("Add idxA: %v", err)
	}
	idxB, err := svc.Add(ctx, indexers.AddIndexerInput{
		Name:     "Beta Usenet",
		Protocol: "newznab",
		BaseURL:  failSrv.URL,
		APIKey:   secretKeyB,
	})
	if err != nil {
		t.Fatalf("Add idxB: %v", err)
	}

	// Run two live searches: Alpha succeeds twice, Beta fails twice.
	for range 2 {
		if _, _, err := svc.SearchAll(ctx, "Public Domain Film", ""); err != nil {
			t.Fatalf("SearchAll: %v", err)
		}
	}

	// Cancelled caller context must NOT record queries or failures.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, _, _ = svc.SearchAll(cancelCtx, "Cancelled Search", "")
	if err := indexers.RecordQueryOutcome(cancelCtx, dbm, idxA.ID, 50*time.Millisecond, true); err != nil {
		t.Fatalf("RecordQueryOutcome cancelled: %v", err)
	}

	// Record grabs and import outcomes (Alpha: 3 grabs, 2 imports; Beta: 1 grab, 1 import fail).
	for range 3 {
		if err := indexers.RecordGrab(ctx, dbm, idxA.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := indexers.RecordGrab(ctx, dbm, idxB.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := indexers.RecordImportOutcome(ctx, dbm, idxA.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := indexers.RecordImportOutcome(ctx, dbm, idxB.ID, false); err != nil {
		t.Fatal(err)
	}

	// Also verify downloads.Service.Grab persists indexer_id on downloads and RecordDownloadImportOutcome attributes it.
	dlSvc := downloads.NewService(dbm)
	defer dlSvc.Close()
	item, _, err := dlSvc.Grab(ctx, downloads.GrabInput{
		ReleaseTitle: "Public.Domain.Film.1928.1080p.WEB.H264",
		Link:         "https://indexer.example.test/getnzb/1",
		Protocol:     "usenet",
		SizeBytes:    1024 * 1024,
		IndexerID:    idxA.ID,
	})
	if err != nil {
		t.Fatalf("dlSvc.Grab (no client): %v", err)
	}
	if item.IndexerID != idxA.ID {
		t.Fatalf("persisted DownloadItem.IndexerID = %d, want %d", item.IndexerID, idxA.ID)
	}
	loaded, err := dlSvc.GetDownload(ctx, item.ID)
	if err != nil || loaded.IndexerID != idxA.ID {
		t.Fatalf("GetDownload IndexerID = %d (err %v), want %d", loaded.IndexerID, err, idxA.ID)
	}
	if err := indexers.RecordDownloadImportOutcome(ctx, dbm, item.ID, true); err != nil {
		t.Fatalf("RecordDownloadImportOutcome: %v", err)
	}

	board, err := indexers.Leaderboard(ctx, dbm, 30)
	if err != nil {
		t.Fatalf("Leaderboard: %v", err)
	}
	if len(board) != 2 {
		t.Fatalf("len(board) = %d, want 2", len(board))
	}

	// Alpha must lead with 3/4 grabs = 75.0% win rate, 2 queries, 0 failures, 3 imports, 100.0% reliability.
	top := board[0]
	if top.IndexerID != idxA.ID || top.Grabs != 3 || top.Imports != 3 || top.Queries != 2 || top.Failures != 0 {
		t.Fatalf("unexpected top entry: %+v", top)
	}
	if top.WinRatePct != 75.0 || top.ReliabilityPct != 100.0 {
		t.Fatalf("unexpected Alpha percentages: %+v", top)
	}

	second := board[1]
	if second.IndexerID != idxB.ID || second.Grabs != 1 || second.ImportFails != 1 || second.Failures != 2 {
		t.Fatalf("unexpected second entry: %+v", second)
	}
	if second.WinRatePct != 25.0 || second.ReliabilityPct != 0.0 {
		t.Fatalf("unexpected Beta percentages: %+v", second)
	}

	// Verify JSON response contains ZERO occurrences of base_url or api_key.
	rawJSON, err := json.Marshal(board)
	if err != nil {
		t.Fatal(err)
	}
	jsonStr := string(rawJSON)
	for _, forbidden := range []string{secretKeyA, secretKeyB, fastSrv.URL, failSrv.URL, "api_key", "base_url"} {
		if strings.Contains(jsonStr, forbidden) {
			t.Fatalf("leaderboard JSON leaked forbidden value %q: %s", forbidden, jsonStr)
		}
	}
}

func TestIndexerStats180DayMaintenancePruneAndResetAllData(t *testing.T) {
	dbm := openStatsTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc := indexers.NewService(dbm, nil)
	idx, err := svc.Add(ctx, indexers.AddIndexerInput{
		Name:     "MaintIdx",
		Protocol: "newznab",
		BaseURL:  "https://indexer.example.org",
		APIKey:   "key123456",
	})
	if err != nil {
		t.Fatal(err)
	}

	oldDay := now.AddDate(0, 0, -200).Format("2006-01-02")
	recentDay := now.AddDate(0, 0, -10).Format("2006-01-02")
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO indexer_daily_stats (indexer_id, stat_day, queries_count, grabs_count, updated_at) VALUES (?, ?, 5, 2, ?), (?, ?, 8, 4, ?)",
			idx.ID, oldDay, now.Format(time.RFC3339),
			idx.ID, recentDay, now.Format(time.RFC3339),
		); err != nil {
			return err
		}
		var titleID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (tmdb_id, media_type, title, year, created_at, updated_at) VALUES (101, 'tv', 'Show', 2025, ?, ?) RETURNING id",
			now.Format(time.RFC3339), now.Format(time.RFC3339),
		).Scan(&titleID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO pilot_prefetch_state (title_id, season_number, triggered_by_ep_id, triggered_at) VALUES (?, 1, 1, ?)",
			titleID, now.Format(time.RFC3339),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rep := dbm.Maintain(ctx, now)
	if rep.OldIndexerStatsPruned != 1 {
		t.Fatalf("OldIndexerStatsPruned = %d, want 1", rep.OldIndexerStatsPruned)
	}
	var remaining int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM indexer_daily_stats").Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("remaining indexer_daily_stats = %d (err %v), want 1", remaining, err)
	}

	if err := dbm.ResetAllData(ctx); err != nil {
		t.Fatalf("ResetAllData: %v", err)
	}
	var statsAfter, pilotAfter int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM indexer_daily_stats").Scan(&statsAfter)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM pilot_prefetch_state").Scan(&pilotAfter)
	if statsAfter != 0 || pilotAfter != 0 {
		t.Fatalf("after ResetAllData: stats=%d pilot=%d, want 0 and 0", statsAfter, pilotAfter)
	}
}
