package iptv

import (
	"context"
	"testing"
)

func TestGuideDeletedDuringSyncLeavesNoListings(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	ts, started, release := slowSource(t, sampleXMLTV())
	src, err := svc.CreateEPGSource(ctx, SourceInput{Name: "Slow guide", URL: ts.URL + "/guide.xml"})
	if err != nil {
		t.Fatalf("CreateEPGSource: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = svc.SyncEPG(ctx, src.ID)
	}()
	<-started
	if err := svc.DeleteEPGSource(ctx, src.ID); err != nil {
		t.Fatalf("DeleteEPGSource: %v", err)
	}
	close(release)
	<-done
	var rows int
	if err := svc.db.Cache.QueryRowContext(ctx, `SELECT COUNT(*) FROM iptv_epg_programs WHERE source_id = ?`, src.ID).Scan(&rows); err != nil {
		t.Fatalf("count listings: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d listings kept for a deleted guide", rows)
	}
	if n := sourceBookkeeping(svc); n != 0 {
		t.Fatalf("%d bookkeeping entries kept for a deleted guide", n)
	}
}
