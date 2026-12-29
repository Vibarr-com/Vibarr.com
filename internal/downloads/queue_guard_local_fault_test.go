package downloads

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestQueueGuardProtectsDiskFullAndPermissionErrorsFromStrikesAndBlocklist(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	// Enable live Queue Guard (DryRun=false, MaxStrikes=1, RemoveFailedImports=true, BlocklistOnRemove=true).
	_, err = svc.SaveSwaparrConfig(ctx, SwaparrConfig{
		Enabled:             true,
		DryRun:              false,
		MaxStrikes:          1,
		RemoveFromClient:    true,
		BlocklistOnRemove:   true,
		RemoveFailedImports: true,
		MalwareGuardEnabled: true,
		MinSpeedKBps:        50,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed tracked Vibarr download rows for both a disk-full failure and a real corrupt-archive failure.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO download_clients (id, name, kind, base_url, enabled, created_at, updated_at) VALUES (1, 'Torrent', 'vibarr_torrent', 'vibarr://torrent', 1, ?, ?), (2, 'Provider', 'vibarr_usenet', 'nntps://news.example.com:563', 1, ?, ?)",
			now, now, now, now,
		)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO downloads (client_id, release_title, protocol, external_id, state, created_at, updated_at) VALUES "+
				"(1, 'Good.Movie.2026.2160p.REMUX-GRP', 'torrent', 'diskfull0001', 'downloading', ?, ?), "+
				"(2, 'Perm.Movie.2026.1080p.WEB-DL-GRP', 'usenet', 'vibarr_nzb_permerr0002', 'downloading', ?, ?)",
			now, now, now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. EvaluateStalled MUST NOT strike or blocklist a "No space left on device" error.
	rep := svc.EvaluateStalled(ctx, []LiveQueueItem{
		{
			ClientID:    1,
			ClientName:  "Torrent",
			Kind:        ClientKindVibarrTorrent,
			Protocol:    "torrent",
			ExternalID:  "diskfull0001",
			Title:       "Good.Movie.2026.2160p.REMUX-GRP",
			Category:    "vibarr",
			State:       "error",
			Stalled:     true,
			StallReason: "No space left on device",
			ProgressPct: 65.0,
		},
	}, nil)
	if rep.Stalled != 0 || rep.Swapped != 0 {
		t.Fatalf("disk-full error must NEVER be struck or swapped, got %+v", rep)
	}

	// 2. EvaluateFailedImports MUST NOT remove or blocklist disk-full / permission-denied jobs.
	cleaned, errs := svc.EvaluateFailedImports(ctx, []CompletedDownload{
		{
			ClientID:   1,
			ClientName: "Torrent",
			Kind:       ClientKindVibarrTorrent,
			ExternalID: "diskfull0001",
			Name:       "Good.Movie.2026.2160p.REMUX-GRP",
			Failed:     true,
			FailReason: "No space left on device",
		},
		{
			ClientID:   2,
			ClientName: "Provider",
			Kind:       ClientKindVibarrUsenet,
			ExternalID: "vibarr_nzb_permerr0002",
			Name:       "Perm.Movie.2026.1080p.WEB-DL-GRP",
			Failed:     true,
			FailReason: "Permission denied writing to /downloads",
		},
	})
	if cleaned != 0 || len(errs) != 0 {
		t.Fatalf("local storage/permission failures must not be cleaned or errored, got cleaned=%d errs=%v", cleaned, errs)
	}
	var blCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist").Scan(&blCount)
	if blCount != 0 {
		t.Fatalf("expected 0 releases blocklisted for local disk-full/permission errors, got %d", blCount)
	}
}
