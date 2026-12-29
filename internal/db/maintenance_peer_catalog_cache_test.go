package db

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// A cached catalog whose peer server is no longer connected is removed; a connected peer keeps its cache.
func TestMaintainRemovesCachedCatalogsOfRemovedPeers(t *testing.T) {
	m := openMaintenanceTestDB(t)
	if m.Cache == nil {
		t.Skip("no cache database")
	}
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)

	var peerID int64
	if err := m.Main.QueryRowContext(ctx,
		"INSERT INTO exchange_peers (peer_uuid, name, created_at, updated_at) VALUES ('uuid-1', 'Friend', ?, ?) RETURNING id",
		stamp, stamp).Scan(&peerID); err != nil {
		t.Fatal(err)
	}
	gonePeerID := peerID + 41
	if err := m.WriteCache(ctx, func(tx *sql.Tx) error {
		for _, id := range []int64{peerID, gonePeerID} {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO exchange_catalog_cache (peer_id, payload_json, item_count, fetched_at, expires_at) VALUES (?, '{}', 0, ?, ?)",
				id, stamp, stamp); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rep := m.Maintain(ctx, now)

	var left []int64
	rows, err := m.Cache.QueryContext(ctx, "SELECT peer_id FROM exchange_catalog_cache ORDER BY peer_id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	_ = rows.Close()
	if len(left) != 1 || left[0] != peerID || rep.OrphanPeerCatalogsPruned != 1 {
		t.Errorf("cached catalogs left for peers %v (pruned %d), want only peer %d", left, rep.OrphanPeerCatalogsPruned, peerID)
	}
}
