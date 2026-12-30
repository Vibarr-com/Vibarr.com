package downloads

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestDeleteSwaparrStrikeAlsoRemovesQueueGuardBlocklistEntry(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm)
	ts := "2026-01-01T00:00:00Z"
	var strikeID, manualStrikeID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO swaparr_strikes (client_id, external_id, release_title, strikes, last_reason, status, updated_at) VALUES (1, 'ext-1', 'Stalled.Film.2025.1080p-GRP', 3, 'stalled', 'swapped', ?) RETURNING id`,
			ts,
		).Scan(&strikeID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES ('Stalled.Film.2025.1080p-GRP', 'SAB', 'movie', 'Queue Guard: stalled', ?)`,
			ts,
		); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO swaparr_strikes (client_id, external_id, release_title, strikes, last_reason, status, updated_at) VALUES (1, 'ext-2', 'Manual.Block.2025.1080p-GRP', 1, 'stalled', 'watching', ?) RETURNING id`,
			ts,
		).Scan(&manualStrikeID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES ('Manual.Block.2025.1080p-GRP', 'NZBgeek', 'movie', 'Manually blocked by owner', ?)`,
			ts,
		)
		return err
	}); err != nil {
		t.Fatalf("seed strikes: %v", err)
	}

	if err := svc.DeleteSwaparrStrike(ctx, strikeID); err != nil {
		t.Fatalf("DeleteSwaparrStrike: %v", err)
	}
	blocked, err := svc.IsReleaseBlocklisted(ctx, "Stalled.Film.2025.1080p-GRP")
	if err != nil {
		t.Fatal(err)
	}
	if blocked {
		t.Fatalf("clearing a Queue Guard strike must also remove its Queue Guard blocklist row")
	}

	// Clearing a strike must NOT remove a manually added blocklist entry.
	if err := svc.DeleteSwaparrStrike(ctx, manualStrikeID); err != nil {
		t.Fatalf("DeleteSwaparrStrike manual: %v", err)
	}
	stillBlocked, err := svc.IsReleaseBlocklisted(ctx, "Manual.Block.2025.1080p-GRP")
	if err != nil {
		t.Fatal(err)
	}
	if !stillBlocked {
		t.Fatalf("clearing a strike must not remove non-Queue-Guard manual blocklist entries")
	}
}
