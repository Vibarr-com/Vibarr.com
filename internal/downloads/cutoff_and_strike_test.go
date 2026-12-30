package downloads_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestCutoffProtocolsRemovesBuiltInEngineJobs(t *testing.T) {
	svc, dbm := workspaceService(t)
	ctx := context.Background()

	before, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("PollLiveQueues before cutoff: %v", errs)
	}
	usenetBefore := 0
	for _, it := range before {
		if it.Protocol == "usenet" {
			usenetBefore++
		}
	}
	if usenetBefore == 0 {
		t.Fatalf("expected at least 1 built-in usenet job before cutoff, got %+v", before)
	}

	res, err := svc.CutoffProtocols(ctx, []string{"usenet"})
	if err != nil {
		t.Fatalf("CutoffProtocols: %v", err)
	}
	if len(res.ClientErrors) != 0 {
		t.Fatalf("unexpected client errors: %v", res.ClientErrors)
	}
	if res.StoppedDownloads == 0 {
		t.Fatalf("expected StoppedDownloads > 0, got %+v", res)
	}

	// Re-enable the built-in usenet client to inspect its engine queue directly:
	// the stopped job must have been removed, not left paused in the engine.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE download_clients SET enabled = 1 WHERE lower(kind) = ?", downloads.ClientKindVibarrUsenet); err != nil {
		t.Fatalf("re-enable usenet client: %v", err)
	}
	after, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("PollLiveQueues after cutoff: %v", errs)
	}
	for _, it := range after {
		if it.Protocol == "usenet" {
			t.Fatalf("stopped built-in usenet job lingered in engine queue after cutoff: %+v", it)
		}
	}

	// CutoffProtocols must not report a false ClientError when a stopped download's external_id
	// is already absent from the built-in engine queue/history.
	var usenetClientID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM download_clients WHERE lower(kind) = ? LIMIT 1", downloads.ClientKindVibarrUsenet).Scan(&usenetClientID); err != nil {
		t.Fatalf("lookup usenet client id: %v", err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO downloads (client_id, external_id, release_title, protocol, state, created_at, updated_at) "+
			"VALUES (?, 'already-pruned-id', 'Ghost.Nzb.2026', 'usenet', 'downloading', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')",
		usenetClientID,
	); err != nil {
		t.Fatalf("seed stale usenet download: %v", err)
	}
	res2, err := svc.CutoffProtocols(ctx, []string{"usenet"})
	if err != nil {
		t.Fatalf("second CutoffProtocols: %v", err)
	}
	if len(res2.ClientErrors) != 0 {
		t.Fatalf("expected 0 ClientErrors for already-gone engine job, got %v", res2.ClientErrors)
	}
}

func TestDeleteSwaparrStrikeClearsBlocklistWhenClientTitleDiffers(t *testing.T) {
	svc, sqlDB, _, provider := queueGuardService(t)
	ctx := context.Background()

	extID := grabHeldUsenet(t, svc, "Client.Renamed.Job")
	canonicalTitle := "Canonical.Release.Title.2026.1080p.WEB-DL-GRP"
	if _, err := sqlDB.ExecContext(ctx,
		"UPDATE downloads SET release_title = ? WHERE client_id = ? AND lower(external_id) = lower(?)",
		canonicalTitle, provider.ID, extID,
	); err != nil {
		t.Fatalf("update downloads.release_title: %v", err)
	}

	cfg := svc.GetSwaparrConfig(ctx)
	cfg.Enabled = true
	cfg.DryRun = false
	cfg.MaxStrikes = 1
	cfg.MinSpeedKBps = 100
	cfg.IgnoreUsenetQueued = false
	cfg.RemoveFromClient = false
	cfg.BlocklistOnRemove = true
	if _, err := svc.SaveSwaparrConfig(ctx, cfg); err != nil {
		t.Fatalf("SaveSwaparrConfig: %v", err)
	}

	// Feed a stalled live item whose client title differs from downloads.release_title.
	stalledItem := downloads.LiveQueueItem{
		ClientID:    provider.ID,
		ClientName:  provider.Name,
		Kind:        downloads.ClientKindVibarrUsenet,
		Protocol:    "usenet",
		ExternalID:  extID,
		Title:       "Client.Renamed.Job",
		Category:    "vibarr",
		State:       "stalled",
		ProgressPct: 10,
		SizeMB:      1800,
		SpeedKBps:   10,
	}
	rep := svc.EvaluateStalled(ctx, []downloads.LiveQueueItem{stalledItem}, nil)
	if rep.Swapped != 1 {
		t.Fatalf("expected 1 swapped item, got %+v", rep)
	}
	if got := blocklistCount(t, sqlDB, canonicalTitle); got != 1 {
		t.Fatalf("expected canonical title %q in release_blocklist, got count=%d", canonicalTitle, got)
	}

	strikes, err := svc.ListSwaparrStrikes(ctx)
	if err != nil || len(strikes) != 1 {
		t.Fatalf("ListSwaparrStrikes: len=%d err=%v", len(strikes), err)
	}
	if err := svc.DeleteSwaparrStrike(ctx, strikes[0].ID); err != nil {
		t.Fatalf("DeleteSwaparrStrike: %v", err)
	}
	if got := blocklistCount(t, sqlDB, canonicalTitle); got != 0 {
		t.Fatalf("expected DeleteSwaparrStrike to clear blocklist entry %q, still have count=%d", canonicalTitle, got)
	}
}
