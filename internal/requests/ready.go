package requests

import (
	"context"
	"database/sql"
	"time"
)

// ReadyNotice tells a requester that a title they asked for can now be watched.
type ReadyNotice struct {
	RequestID int64  `json:"request_id"`
	MediaType string `json:"media_type"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	ReadyAt   string `json:"ready_at"`
}

const maxReadyNotices = 20

// ReadyNotices lists the caller's own completed requests whose notice was not dismissed yet.
func (s *Service) ReadyNotices(ctx context.Context, userID int64, username string) ([]ReadyNotice, error) {
	out := []ReadyNotice{}
	if userID <= 0 {
		return out, nil
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT r.id, r.media_type, r.tmdb_id, r.title, r.year, r.updated_at FROM requests r "+
			"WHERE (r.user_id = ? OR (r.user_id = 0 AND r.requested_by = ?)) AND r.status = 'fulfilled' "+
			"AND NOT EXISTS (SELECT 1 FROM request_ready_seen s WHERE s.request_id = r.id) "+
			"ORDER BY r.updated_at DESC, r.id DESC LIMIT ?",
		userID, username, maxReadyNotices,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n ReadyNotice
		if err := rows.Scan(&n.RequestID, &n.MediaType, &n.TMDBID, &n.Title, &n.Year, &n.ReadyAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// DismissReadyNotice hides one notice for good. It returns ErrNotFound unless the request is the
// caller's own and complete, so one account can neither probe nor dismiss another's notices.
func (s *Service) DismissReadyNotice(ctx context.Context, userID int64, username string, requestID int64) error {
	if userID <= 0 || requestID <= 0 {
		return ErrNotFound
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO request_ready_seen (request_id, seen_at) "+
				"SELECT id, ? FROM requests WHERE id = ? AND status = 'fulfilled' AND (user_id = ? OR (user_id = 0 AND requested_by = ?))",
			now, requestID, userID, username,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		var seen int
		err = tx.QueryRowContext(ctx,
			"SELECT 1 FROM request_ready_seen s JOIN requests r ON r.id = s.request_id "+
				"WHERE r.id = ? AND (r.user_id = ? OR (r.user_id = 0 AND r.requested_by = ?))",
			requestID, userID, username,
		).Scan(&seen)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	})
}
