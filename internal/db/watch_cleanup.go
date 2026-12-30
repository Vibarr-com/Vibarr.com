package db

import (
	"context"
	"database/sql"
	"fmt"
)

// CleanupWatchViewerForDeletedTitleTx atomically removes persisted restricted-viewer catalog
// eligibility and updates watch_index_counts inside the caller's title-deletion transaction.
// This keeps watch_viewer_index and watch_index_counts consistent across cascading
// kids_title_allowlist deletions without introducing SQLite triggers.
func CleanupWatchViewerForDeletedTitleTx(ctx context.Context, tx *sql.Tx, titleID int64) error {
	if tx == nil || titleID <= 0 {
		return nil
	}
	var affectedKids []int64
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT user_id FROM watch_viewer_index
		WHERE opaque_id IN (SELECT opaque_id FROM watch_media_index WHERE catalog_title_id = ?)
		UNION
		SELECT DISTINCT kid_user_id FROM kids_title_allowlist WHERE title_id = ?`,
		titleID, titleID,
	)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uid int64
		if scanErr := rows.Scan(&uid); scanErr == nil && uid > 0 {
			affectedKids = append(affectedKids, uid)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM watch_viewer_index
		WHERE opaque_id IN (SELECT opaque_id FROM watch_media_index WHERE catalog_title_id = ?)`,
		titleID,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE watch_media_index SET catalog_title_id = 0 WHERE catalog_title_id = ?",
		titleID,
	); err != nil {
		return err
	}
	for _, uid := range affectedKids {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count)
			SELECT ?, COUNT(*) FROM watch_viewer_index WHERE user_id = ?`,
			fmt.Sprintf("user:%d", uid), uid,
		); err != nil {
			return err
		}
	}
	return nil
}
