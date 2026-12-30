package downloads

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"
)

// reconcilePendingDispatchOnStart runs while the service is built, before anything is dispatched,
// so every intent still pending was left by an earlier run.
func (s *Service) reconcilePendingDispatchOnStart() {
	if s.db == nil || s.db.Main == nil {
		return
	}
	if _, err := s.ReconcilePendingDispatch(context.Background(), time.Now()); err != nil {
		slog.Warn("could not settle downloads interrupted while being sent to a client", "err", err)
	}
}

// ReconcilePendingDispatch settles dispatch intents last touched before cutoff. Such a row means the
// server stopped while a client was being handed the release, so nobody knows whether the client
// took it: the row moves to dispatch_unknown with a note to check the client, the same state a
// timed-out send gets, instead of staying in pending_dispatch forever.
func (s *Service) ReconcilePendingDispatch(ctx context.Context, cutoff time.Time) (int, error) {
	type stranded struct {
		id     int64
		client string
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, COALESCE(client_name, ''), updated_at FROM downloads WHERE state = 'pending_dispatch' ORDER BY id")
	if err != nil {
		return 0, err
	}
	var stale []stranded
	for rows.Next() {
		var st stranded
		var updated string
		if err := rows.Scan(&st.id, &st.client, &updated); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if ts, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(updated)); perr == nil && !ts.Before(cutoff) {
			continue
		}
		stale = append(stale, st)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(stale) == 0 {
		return 0, nil
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	settled := 0
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		settled = 0
		for _, st := range stale {
			client := st.client
			if client == "" {
				client = "the download client"
			}
			res, err := tx.ExecContext(ctx,
				"UPDATE downloads SET state = 'dispatch_unknown', dispatched = 0, last_error = ?, updated_at = ? WHERE id = ? AND state = 'pending_dispatch'",
				RedactString("Vibarr stopped while sending this release to "+client+"; check "+client+", it may already have it"), now, st.id,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				settled++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if settled > 0 {
		slog.Warn("downloads interrupted while being sent to a client need a check", "count", settled)
	}
	return settled, nil
}
