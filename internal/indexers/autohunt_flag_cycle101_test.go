package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestAutoHuntOnlyExcludesManualOnlyIndexersWhileKeepingManualSearch(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	svc := NewService(dbm, movSvc)
	ctx := context.Background()

	var autoHits, manualHits atomic.Int32
	mkFeed := func(counter *atomic.Int32, tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Arrival.2016.1080p.WEB-DL.%s</title><link>http://%s/dl.nzb</link></item></channel></rss>`, tag, r.Host)
		}))
	}
	autoSrv := mkFeed(&autoHits, "AUTO")
	defer autoSrv.Close()
	manualSrv := mkFeed(&manualHits, "MANUALONLY")
	defer manualSrv.Close()

	ixAuto, err := svc.Add(ctx, AddIndexerInput{Name: "AutoIdx", Protocol: "newznab", BaseURL: autoSrv.URL, APIKey: "k1"})
	if err != nil || !ixAuto.AutoHunt {
		t.Fatalf("expected default auto_hunt=true, got %+v err=%v", ixAuto, err)
	}
	ixManual, err := svc.Add(ctx, AddIndexerInput{Name: "StrictTracker", Protocol: "torznab", BaseURL: manualSrv.URL, APIKey: "k2"})
	if err != nil {
		t.Fatalf("Add manual idx: %v", err)
	}

	// Patch StrictTracker to auto_hunt=false and verify secret is preserved.
	off := false
	patched, err := svc.Patch(ctx, ixManual.ID, PatchIndexerInput{AutoHunt: &off})
	if err != nil || patched.AutoHunt || !patched.HasAPIKey {
		t.Fatalf("Patch auto_hunt=false failed: %+v err=%v", patched, err)
	}

	// 1. EnabledCount: normal sees 2; WithAutoHuntOnly sees 1.
	totAll, _, err := svc.EnabledCount(ctx)
	if err != nil || totAll != 2 {
		t.Fatalf("expected 2 enabled indexers normally, got %d err=%v", totAll, err)
	}
	totAuto, _, err := svc.EnabledCount(WithAutoHuntOnly(ctx))
	if err != nil || totAuto != 1 {
		t.Fatalf("expected 1 enabled indexer under WithAutoHuntOnly, got %d err=%v", totAuto, err)
	}

	// 2. Automated hunt search hits ONLY AutoIdx (manualHits remains 0).
	autoRes, _, err := svc.SearchAllCats(WithAutoHuntOnly(ctx), "Arrival", []int{2000}, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchAllCats auto: %v", err)
	}
	if len(autoRes) != 1 || autoRes[0].IndexerName != "AutoIdx" || manualHits.Load() != 0 {
		t.Fatalf("expected only AutoIdx hit in auto hunt, got res=%+v manualHits=%d", autoRes, manualHits.Load())
	}

	// 3. Manual interactive search hits BOTH indexers.
	manRes, _, err := svc.SearchAllCats(ctx, "Arrival", []int{2000}, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchAllCats manual: %v", err)
	}
	if len(manRes) != 2 || manualHits.Load() != 1 {
		t.Fatalf("expected both indexers hit in manual search, got len=%d manualHits=%d", len(manRes), manualHits.Load())
	}
}
