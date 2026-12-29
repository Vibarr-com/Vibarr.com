package api

import (
	"context"
	"database/sql"
	"time"
)

// syncKidTitlesFromPicks lets a child profile watch every library title that matches a movie or
// show picked for it on the Users page, including titles that reached the library after the pick.
func (s *Server) syncKidTitlesFromPicks(ctx context.Context, kidID int64) {
	type pick struct{ titleID, addedBy int64 }
	rows, err := s.db.Main.QueryContext(ctx, `
		SELECT DISTINCT t.id, ka.added_by FROM kids_allowlist ka
		INNER JOIN titles t ON t.tmdb_id = ka.tmdb_id AND t.media_type = ka.media_type
		WHERE ka.kid_user_id = ? AND ka.tmdb_id > 0
		  AND NOT EXISTS (SELECT 1 FROM kids_title_allowlist kt WHERE kt.kid_user_id = ka.kid_user_id AND kt.title_id = t.id)`, kidID)
	if err != nil {
		return
	}
	var missing []pick
	for rows.Next() {
		var p pick
		if rows.Scan(&p.titleID, &p.addedBy) == nil {
			missing = append(missing, p)
		}
	}
	_ = rows.Close()
	if len(missing) == 0 {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, p := range missing {
			res, err := tx.ExecContext(ctx,
				"INSERT OR IGNORE INTO kids_title_allowlist (kid_user_id, title_id, added_by, created_at) VALUES (?, ?, ?, ?)",
				kidID, p.titleID, p.addedBy, now)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				if err := syncWatchViewerForKidTitleTx(ctx, tx, kidID, p.titleID, true); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// dropKidTitlesForPickTx removes the watch access that came from one pick of a child profile inside an existing transaction.
func dropKidTitlesForPickTx(ctx context.Context, tx *sql.Tx, kidID int64, mediaType string, tmdbID int64) error {
	if tmdbID <= 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT kt.title_id FROM kids_title_allowlist kt
		INNER JOIN titles t ON t.id = kt.title_id
		WHERE kt.kid_user_id = ? AND t.media_type = ? AND t.tmdb_id = ?`, kidID, mediaType, tmdbID)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM kids_title_allowlist WHERE kid_user_id = ? AND title_id = ?", kidID, id); err != nil {
			return err
		}
		if err := syncWatchViewerForKidTitleTx(ctx, tx, kidID, id, false); err != nil {
			return err
		}
	}
	return nil
}
