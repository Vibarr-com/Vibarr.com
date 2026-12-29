package downloads_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

const guardNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="guard.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">guard@example.invalid</segment></segments></file></nzb>`

// queueGuardService returns a service with both built-in downloaders. The Usenet engine is held,
// so its jobs stay queued without contacting the provider.
func queueGuardService(t *testing.T) (*downloads.Service, *sql.DB, int64, downloads.ClientConfig) {
	t.Helper()
	svc, dbm, _, provider := builtInPair(t)
	ctx := context.Background()
	if _, err := svc.ControlBulk(ctx, provider.ID, "pause_all"); err != nil {
		t.Fatal(err)
	}
	var torrentID int64
	clients, err := svc.ListClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if c.Kind == downloads.ClientKindVibarrTorrent {
			torrentID = c.ID
		}
	}
	if torrentID == 0 {
		t.Fatal("built-in torrent client missing")
	}
	return svc, dbm.Main, torrentID, provider
}

func grabHeldUsenet(t *testing.T, svc *downloads.Service, title string) string {
	t.Helper()
	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, guardNZB)
	}))
	defer idx.Close()
	_, disp, err := svc.Grab(context.Background(), downloads.GrabInput{ReleaseTitle: title, Link: idx.URL + "/get", Protocol: "usenet"})
	if err != nil || disp.ExternalID == "" {
		t.Fatalf("usenet grab %s: %+v err %v", title, disp, err)
	}
	return disp.ExternalID
}

func blocklistCount(t *testing.T, db *sql.DB, title string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM release_blocklist WHERE release_title = ?", title).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestQueueGuardStrikesRemovesAndBlocklistsOnce(t *testing.T) {
	svc, db, torrentID, _ := queueGuardService(t)
	ctx := context.Background()

	saved, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, MaxStrikes: 2, MaxDownloadMin: 60, MinSpeedKBps: 100, IgnoreAboveGB: 25,
		IgnoreUsenetQueued: true, BlocklistOnRemove: true, RemoveFromClient: true, DeleteFilesOnRemove: true,
		MalwareGuardEnabled: true, ExtraBlockedExts: []string{"zipx", ".scr"}, ProtectCategories: []string{"private"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.ExtraBlockedExts) != 2 || saved.ExtraBlockedExts[1] != ".zipx" {
		t.Fatalf("expected normalized extra_blocked_exts, got %+v", saved.ExtraBlockedExts)
	}
	for name, want := range map[string]bool{"Movie.2026.exe": true, "Archive.zipx": true, "Movie.2026.2160p.mkv": false} {
		if blocked, _ := svc.IsBlockedByMalwareGuard(ctx, name); blocked != want {
			t.Fatalf("IsBlockedByMalwareGuard(%q) = %v, want %v", name, blocked, want)
		}
	}
	if exts := downloads.BuiltinBlockedExtensions(); len(exts) < 5 || !strings.HasPrefix(exts[0], ".") {
		t.Fatalf("unexpected builtin blocked extensions: %+v", exts)
	}

	hash := strings.Repeat("ab", 20)
	if _, _, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Slow.Crawler.2026.1080p", Link: "magnet:?xt=urn:btih:" + hash, Protocol: "torrent"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })
	slow := []downloads.LiveQueueItem{{ClientID: torrentID, ClientName: "Torrent", Kind: downloads.ClientKindVibarrTorrent, ExternalID: hash, Title: "Slow.Crawler.2026.1080p", Category: "vibarr", ProgressPct: 12, SizeMB: 1800, SpeedKBps: 20}}
	if r1 := svc.EvaluateStalled(ctx, slow, nil); r1.Stalled != 1 || r1.Swapped != 0 {
		t.Fatalf("sweep 1 expected 1 stalled, 0 swapped, got %+v", r1)
	}
	if rRapid := svc.EvaluateStalled(ctx, slow, nil); rRapid.Swapped != 0 {
		t.Fatalf("a repeat sweep inside the strike gap must not swap early: %+v", rRapid)
	}
	now = now.Add(31 * time.Minute)
	if r2 := svc.EvaluateStalled(ctx, slow, nil); r2.Swapped != 1 || r2.RemovedClient != 1 {
		t.Fatalf("sweep 2 expected 1 swapped and removed, got %+v", r2)
	}
	items, _ := svc.PollLiveQueues(ctx)
	if _, ok := findQueueItem(items, hash); ok {
		t.Fatal("the swapped torrent is still in the built-in engine")
	}
	_ = svc.EvaluateStalled(ctx, slow, nil)
	if n := blocklistCount(t, db, "Slow.Crawler.2026.1080p"); n != 1 {
		t.Fatalf("expected exactly 1 blocklist entry, got %d", n)
	}
}

func TestQueueGuardMalwareShieldAndZeroSpeedFloor(t *testing.T) {
	svc, _, torrentID, _ := queueGuardService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, MaxStrikes: 3, MaxDownloadMin: 90, MinSpeedKBps: 100, IgnoreAboveGB: 25,
		IgnoreUsenetQueued: true, BlocklistOnRemove: true, RemoveFromClient: true, DeleteFilesOnRemove: true,
		MalwareGuardEnabled: true, ExtraBlockedExts: []string{".iso"},
	}); err != nil {
		t.Fatal(err)
	}
	item := func(hashByte, title, state string, sizeMB, speed float64, added time.Time) downloads.LiveQueueItem {
		return downloads.LiveQueueItem{
			ClientID: torrentID, ClientName: "Torrent", Kind: downloads.ClientKindVibarrTorrent, ExternalID: strings.Repeat(hashByte, 40),
			Title: title, Category: "vibarr", State: state, ProgressPct: 10, SizeMB: sizeMB, RemainingMB: sizeMB * 9 / 10, SpeedKBps: speed, AddedAt: added.Unix(),
		}
	}
	rep := svc.EvaluateStalled(ctx, []downloads.LiveQueueItem{
		item("1", "Dune.Part.Two.2024.2160p.mkv.ps1", "downloading", 30*1024, 5000, now),
		item("2", "Fake.Codec.Installer.iso", "queued", 200, 0, now),
		item("3", "Dune.Part.Two.2024.2160p.WEB-DL.mkv", "downloading", 30*1024, 5000, now),
	}, nil)
	if rep.Swapped != 2 || rep.RemovedClient != 2 {
		t.Fatalf("expected 2 immediate Malware Shield swaps, got %+v", rep)
	}
	rep2 := svc.EvaluateStalled(ctx, []downloads.LiveQueueItem{
		item("4", "ZeroSpeed.Old.2026", "downloading", 2000, 0, now.Add(-10*time.Minute)),
		item("5", "ZeroSpeed.Fresh.2026", "downloading", 2000, 0, now.Add(-time.Minute)),
	}, nil)
	if rep2.Stalled != 1 {
		t.Fatalf("expected only the old 0 KB/s download stalled, got %+v", rep2)
	}
}

func TestQueueGuardRetriesAFailedRemoveAndPrunesOldStrikes(t *testing.T) {
	svc, db, torrentID, _ := queueGuardService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, MaxStrikes: 1, MaxDownloadMin: 30, BlocklistOnRemove: true, RemoveFromClient: true, DeleteFilesOnRemove: true,
	}); err != nil {
		t.Fatal(err)
	}
	stalled := []downloads.LiveQueueItem{{ClientID: torrentID, ClientName: "Torrent", Kind: downloads.ClientKindVibarrTorrent, ExternalID: strings.Repeat("9", 40), Title: "Retry.Stall.2026", Category: "vibarr", ProgressPct: 5, SizeMB: 1000, Stalled: true, StallReason: "stalled"}}

	off, on := false, true
	if _, err := svc.PatchClient(ctx, torrentID, downloads.PatchClientInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	rep1 := svc.EvaluateStalled(ctx, stalled, nil)
	if rep1.RemovedClient != 0 || len(rep1.Errors) == 0 || len(rep1.Strikes) != 1 || rep1.Strikes[0].Status != "remove_failed" {
		t.Fatalf("expected remove_failed while the downloader is off, got %+v", rep1)
	}
	if _, err := svc.PatchClient(ctx, torrentID, downloads.PatchClientInput{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	rep2 := svc.EvaluateStalled(ctx, stalled, nil)
	if rep2.RemovedClient != 1 || len(rep2.Strikes) != 1 || rep2.Strikes[0].Status != "swapped" {
		t.Fatalf("expected the retry to remove and mark swapped, got %+v", rep2)
	}
	if n := blocklistCount(t, db, "Retry.Stall.2026"); n != 1 {
		t.Fatalf("expected exactly 1 blocklist row after the retry, got %d", n)
	}

	oldTS := now.Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := db.Exec("INSERT INTO swaparr_strikes (client_id, external_id, release_title, strikes, last_reason, status, updated_at) VALUES (?, 'old_zombie', 'Old.Zombie', 3, 'remove failed', 'remove_failed', ?)", torrentID, oldTS); err != nil {
		t.Fatal(err)
	}
	now = now.Add(8 * 24 * time.Hour)
	if rep3 := svc.EvaluateStalled(ctx, nil, nil); len(rep3.Strikes) != 0 {
		t.Fatalf("expected old strikes pruned, got %+v", rep3.Strikes)
	}
}

func TestQueueGuardOwnershipDryRunTransitionAndFailedImportSweep(t *testing.T) {
	svc, db, _, provider := queueGuardService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })

	// Downloads Vibarr did not start, in another category or none, are never struck or removed.
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, MaxStrikes: 1, MaxDownloadMin: 30, BlocklistOnRemove: true, RemoveFromClient: true, DeleteFilesOnRemove: true, RemoveFailedImports: true,
	}); err != nil {
		t.Fatal(err)
	}
	other := []downloads.LiveQueueItem{
		{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: "vibarr_nzb_other1", Title: "OtherApp.Show.S01E01", Category: "sonarr", ProgressPct: 50, SizeMB: 1000, Stalled: true, StallReason: "stalled"},
		{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: "vibarr_nzb_manual1", Title: "Manual.Download", ProgressPct: 50, SizeMB: 1000, Stalled: true, StallReason: "stalled"},
	}
	if rep := svc.EvaluateStalled(ctx, other, nil); rep.Checked != 0 || rep.Stalled != 0 || rep.Swapped != 0 {
		t.Fatalf("Queue Guard must never touch downloads it does not own: %+v", rep)
	}

	// A dry-run hit becomes one fresh strike when dry run is switched off, not an instant removal.
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, DryRun: true, MaxStrikes: 2, MaxDownloadMin: 60, BlocklistOnRemove: true, RemoveFromClient: true,
	}); err != nil {
		t.Fatal(err)
	}
	vibID := grabHeldUsenet(t, svc, "Vibarr.Movie.2026")
	vib := []downloads.LiveQueueItem{{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: vibID, Title: "Vibarr.Movie.2026", Category: "movies", ProgressPct: 20, SizeMB: 1000, Stalled: true, StallReason: "stalled"}}
	_ = svc.EvaluateStalled(ctx, vib, nil)
	now = now.Add(35 * time.Minute)
	if rDry := svc.EvaluateStalled(ctx, vib, nil); len(rDry.Strikes) != 1 || rDry.Strikes[0].Status != "dry_run_hit" {
		t.Fatalf("expected dry_run_hit, got %+v", rDry.Strikes)
	}
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled: true, MaxStrikes: 2, MaxDownloadMin: 60, BlocklistOnRemove: true, RemoveFromClient: true, RemoveFailedImports: true, ProtectCategories: []string{"private"},
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(35 * time.Minute)
	rLive := svc.EvaluateStalled(ctx, vib, nil)
	if rLive.Swapped != 0 || len(rLive.Strikes) != 1 || rLive.Strikes[0].Status != "watching" || rLive.Strikes[0].Strikes != 1 {
		t.Fatalf("dry run to live must reset to 1 fresh strike, got %+v", rLive)
	}

	// Failed imports: a tracked failure is removed and blocklisted once; untracked or protected ones stay.
	badID := grabHeldUsenet(t, svc, "Corrupt.Release.2026.2160p")
	privID := grabHeldUsenet(t, svc, "Private.Failed")
	fc, ferrs := svc.EvaluateFailedImports(ctx, []downloads.CompletedDownload{
		{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: badID, Name: "Corrupt.Release.2026.2160p", Failed: true, FailReason: "Unpacking failed, CRC error"},
		{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: "vibarr_nzb_untracked", Name: "Other.App.Failed", Failed: true, FailReason: "PAR2 repair failed"},
		{ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: privID, Name: "Private.Failed", Category: "private", Failed: true, FailReason: "PAR2 failed"},
	})
	if len(ferrs) != 0 || fc != 1 {
		t.Fatalf("expected 1 tracked failed import cleaned, got fc=%d errs=%v", fc, ferrs)
	}
	if n := blocklistCount(t, db, "Corrupt.Release.2026.2160p"); n != 1 {
		t.Fatalf("expected the corrupt release blocklisted once, got %d", n)
	}
	items, _ := svc.PollLiveQueues(ctx)
	ids := map[string]bool{}
	for _, it := range items {
		ids[it.ExternalID] = true
	}
	if ids[badID] || !ids[privID] || !ids[vibID] {
		t.Fatalf("after the failed-import sweep the queue holds %v; want only the failed tracked job gone", ids)
	}
}

func TestQueueGuardCapturesSwappedTargetsAndInvokesBoundedReplacementCallback(t *testing.T) {
	svc, db, _, provider := queueGuardService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return now })

	if def := svc.GetSwaparrConfig(ctx); !def.AutoSearchReplacement {
		t.Fatalf("expected AutoSearchReplacement default true, got %+v", def)
	}

	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled:               true,
		DryRun:                false,
		MaxStrikes:            1,
		MaxDownloadMin:        30,
		BlocklistOnRemove:     true,
		RemoveFromClient:      true,
		DeleteFilesOnRemove:   true,
		AutoSearchReplacement: true,
	}); err != nil {
		t.Fatal(err)
	}

	var callbackCalls int
	var callbackTargets []downloads.SwappedTarget
	svc.SetOnSwappedTargets(func(_ context.Context, targets []downloads.SwappedTarget) {
		callbackCalls++
		callbackTargets = append([]downloads.SwappedTarget(nil), targets...)
	})
	t.Cleanup(func() { svc.SetOnSwappedTargets(nil) })

	if !svc.HasOnSwappedTargets() {
		t.Fatal("expected HasOnSwappedTargets() == true after SetOnSwappedTargets")
	}

	ts := now.Format(time.RFC3339Nano)
	var live []downloads.LiveQueueItem
	var slotIDs []int64

	// Create 6 distinct stalled movie grabs so SwappedTargets records all 6 while the callback is capped at 5.
	for i := 1; i <= 6; i++ {
		rel := "Stalled.Movie.2026.Part" + string(rune('0'+i))
		extID := grabHeldUsenet(t, svc, rel)

		var titleID, slotID int64
		if err := db.QueryRow(
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', ?, ?, 2026, ?, ?) RETURNING id",
			1000+i, "Movie Target "+string(rune('0'+i)), ts, ts,
		).Scan(&titleID); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(
			"INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'Primary', 'grabbed', ?, ?) RETURNING id",
			titleID, ts, ts,
		).Scan(&slotID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(
			"UPDATE downloads SET title_id = ?, slot_id = ? WHERE client_id = ? AND external_id = ?",
			titleID, slotID, provider.ID, extID,
		); err != nil {
			t.Fatal(err)
		}
		slotIDs = append(slotIDs, slotID)
		live = append(live, downloads.LiveQueueItem{
			ClientID:    provider.ID,
			ClientName:  "Provider",
			Kind:        downloads.ClientKindVibarrUsenet,
			ExternalID:  extID,
			Title:       rel,
			Category:    "vibarr",
			ProgressPct: 15,
			SizeMB:      1500,
			Stalled:     true,
			StallReason: "stalled at 0 B/s",
		})
	}

	rep := svc.EvaluateStalled(ctx, live, nil)
	if rep.Swapped != 6 {
		t.Fatalf("expected 6 swapped downloads, got %+v", rep)
	}
	if len(rep.SwappedTargets) != 6 {
		t.Fatalf("expected 6 deduplicated SwappedTargets in report, got %+v", rep.SwappedTargets)
	}
	if callbackCalls != 1 {
		t.Fatalf("expected replacement callback invoked once, got %d", callbackCalls)
	}
	if len(callbackTargets) != downloads.MaxSwappedReplacementSearches {
		t.Fatalf("expected callback targets bounded to %d, got %d (%+v)", downloads.MaxSwappedReplacementSearches, len(callbackTargets), callbackTargets)
	}
	for _, sid := range slotIDs {
		var status string
		if err := db.QueryRow("SELECT status FROM slots WHERE id = ?", sid).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "missing" {
			t.Fatalf("expected swapped slot %d reset to missing, got %q", sid, status)
		}
	}

	// Disabling AutoSearchReplacement suppresses the callback while still capturing SwappedTargets.
	if _, err := svc.SaveSwaparrConfig(ctx, downloads.SwaparrConfig{
		Enabled:               true,
		DryRun:                false,
		MaxStrikes:            1,
		MaxDownloadMin:        30,
		BlocklistOnRemove:     true,
		RemoveFromClient:      true,
		AutoSearchReplacement: false,
	}); err != nil {
		t.Fatal(err)
	}
	ext7 := grabHeldUsenet(t, svc, "Stalled.TV.S01E01.2026")
	var tvID, epID int64
	if err := db.QueryRow(
		"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 9001, 'Stalled Show', 2026, ?, ?) RETURNING id",
		ts, ts,
	).Scan(&tvID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(
		"INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, 1, 'Pilot', 'grabbed', ?, ?) RETURNING id",
		tvID, ts, ts,
	).Scan(&epID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE downloads SET title_id = ?, episode_id = ? WHERE client_id = ? AND external_id = ?", tvID, epID, provider.ID, ext7); err != nil {
		t.Fatal(err)
	}
	rep2 := svc.EvaluateStalled(ctx, []downloads.LiveQueueItem{{
		ClientID: provider.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet,
		ExternalID: ext7, Title: "Stalled.TV.S01E01.2026", Category: "vibarr",
		ProgressPct: 10, SizeMB: 900, Stalled: true, StallReason: "stalled",
	}}, nil)
	if len(rep2.SwappedTargets) != 1 || rep2.SwappedTargets[0].TitleID != tvID || rep2.SwappedTargets[0].EpisodeID != epID || rep2.SwappedTargets[0].MediaType != "tv" {
		t.Fatalf("expected TV SwappedTarget captured, got %+v", rep2.SwappedTargets)
	}
	if callbackCalls != 1 {
		t.Fatalf("expected callback NOT invoked when AutoSearchReplacement=false, calls=%d", callbackCalls)
	}
}
