package downloads

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"
)

// settleUnsupportedClientsOnStart switches off saved clients of a kind Vibarr no longer talks to
// and ends their unfinished downloads, so their titles are searched again instead of staying
// "grabbed" with nothing watching them.
func (s *Service) settleUnsupportedClientsOnStart() {
	if s.db == nil || s.db.Main == nil {
		return
	}
	if n, err := s.settleUnsupportedClients(context.Background()); err != nil {
		slog.Warn("could not settle downloads of unsupported download clients", "err", err)
	} else if n > 0 {
		slog.Warn("ended downloads that were handed to a download client Vibarr no longer supports", "count", n)
	}
}

// releaseClientlessGrabsOnStart ends grabs that were kept as notes while no downloader was on,
// for every protocol that has a downloader switched on now.
func (s *Service) releaseClientlessGrabsOnStart() {
	if s.db == nil || s.db.Main == nil {
		return
	}
	ctx := context.Background()
	clients, err := s.listCreds(ctx)
	if err != nil {
		return
	}
	on := map[string]bool{}
	for _, c := range clients {
		if c.Enabled {
			on[ProtocolForKind(c.Kind)] = true
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for proto := range on {
		if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			return releaseClientlessGrabsTx(ctx, tx, proto, now)
		}); err != nil {
			slog.Warn("could not release downloads grabbed while no downloader was on", "protocol", proto, "err", err)
		}
	}
}

func (s *Service) settleUnsupportedClients(ctx context.Context) (int, error) {
	type legacyClient struct {
		id   int64
		name string
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, name FROM download_clients WHERE NOT ("+supportedKindsSQL+") AND (enabled != 0 OR id IN (SELECT client_id FROM downloads WHERE client_id IS NOT NULL AND state IN ("+ActiveDownloadStatesSQL+")))")
	if err != nil {
		return 0, err
	}
	var legacy []legacyClient
	for rows.Next() {
		var c legacyClient
		if err := rows.Scan(&c.id, &c.name); err != nil {
			_ = rows.Close()
			return 0, err
		}
		legacy = append(legacy, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(legacy) == 0 {
		return 0, nil
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	settled := 0
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		settled = 0
		for _, c := range legacy {
			name := strings.TrimSpace(c.name)
			if name == "" {
				name = "the external download client"
			}
			reason := RedactString("Vibarr no longer sends downloads to " + name + " and stopped tracking this one. " +
				"If it finished there, bring the file in with Manual Import; otherwise Vibarr will search for it again.")
			if _, err := tx.ExecContext(ctx, "UPDATE download_clients SET enabled = 0, updated_at = ? WHERE id = ?", now, c.id); err != nil {
				return err
			}
			dl, err := tx.QueryContext(ctx,
				"SELECT id, title_id, COALESCE(slot_id, 0), COALESCE(episode_id, 0) FROM downloads WHERE client_id = ? AND state IN ("+ActiveDownloadStatesSQL+")", c.id)
			if err != nil {
				return err
			}
			type target struct {
				id, slotID, episodeID int64
				titleID               *int64
			}
			var targets []target
			for dl.Next() {
				var tr target
				var tid sql.NullInt64
				if err := dl.Scan(&tr.id, &tid, &tr.slotID, &tr.episodeID); err != nil {
					_ = dl.Close()
					return err
				}
				if tid.Valid {
					v := tid.Int64
					tr.titleID = &v
				}
				targets = append(targets, tr)
			}
			_ = dl.Close()
			for _, tr := range targets {
				res, err := tx.ExecContext(ctx,
					"UPDATE downloads SET state = 'failed', last_error = ?, updated_at = ? WHERE id = ? AND state IN ("+ActiveDownloadStatesSQL+")",
					reason, now, tr.id)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					settled++
					ReleaseGrabbedTargetsTx(ctx, tx, tr.id, tr.titleID, tr.slotID, tr.episodeID, now)
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return settled, nil
}
