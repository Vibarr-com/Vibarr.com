package downloads

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// staleReconcileGrace prevents reconciling a download that was just grabbed and has not yet
// appeared in a client queue poll.
const staleReconcileGrace = 2 * time.Minute

// ReconcileStaleActiveDownloads heals active download rows whose job is no longer present in its
// enabled download client (neither queued nor completed) while the target episode or movie slot
// is already marked available with a file path on disk. It is a no-op if any client reported a
// live polling error so unreachable clients never cause false reconciliation.
func (s *Service) ReconcileStaleActiveDownloads(ctx context.Context, live LiveView) (int, error) {
	if len(live.Errors) > 0 {
		return 0, nil
	}
	clients, err := s.ListClients(ctx)
	if err != nil {
		return 0, err
	}
	enabled := make(map[int64]bool, len(clients))
	for _, c := range clients {
		if c.Enabled {
			enabled[c.ID] = true
		}
	}
	if len(enabled) == 0 {
		return 0, nil
	}

	present := make(map[string]struct{}, len(live.Items)+len(live.Completed))
	for _, it := range live.Items {
		if it.ClientID > 0 && strings.TrimSpace(it.ExternalID) != "" {
			present[fmt.Sprintf("%d:%s", it.ClientID, strings.ToLower(strings.TrimSpace(it.ExternalID)))] = struct{}{}
		}
	}
	for _, c := range live.Completed {
		if c.ClientID > 0 && strings.TrimSpace(c.ExternalID) != "" {
			present[fmt.Sprintf("%d:%s", c.ClientID, strings.ToLower(strings.TrimSpace(c.ExternalID)))] = struct{}{}
		}
	}

	active, err := s.ListActiveDownloads(ctx)
	if err != nil {
		return 0, err
	}
	if len(active) == 0 {
		return 0, nil
	}

	now := s.nowUTC()
	cutoff := now.Add(-staleReconcileGrace)
	nowStr := now.Format(time.RFC3339Nano)
	healed := 0

	for _, item := range active {
		if ctx.Err() != nil {
			break
		}
		if item.ClientID == nil || !enabled[*item.ClientID] {
			continue
		}
		ext := strings.ToLower(strings.TrimSpace(item.ExternalID))
		if ext == "" {
			continue
		}
		if _, ok := present[fmt.Sprintf("%d:%s", *item.ClientID, ext)]; ok {
			continue
		}
		updatedAt, perr := parseTimestampUTC(item.UpdatedAt)
		if perr != nil || !updatedAt.Before(cutoff) {
			continue
		}
		if item.EpisodeID <= 0 && item.SlotID <= 0 {
			continue
		}

		updated := false
		werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			var curState string
			if err := tx.QueryRowContext(ctx, "SELECT state FROM downloads WHERE id = ?", item.ID).Scan(&curState); err != nil {
				return err
			}
			switch curState {
			case "grabbed", "downloading", "completed", "stable", "unpacked":
			default:
				return nil
			}

			var targetStatus, targetPath, targetRootID string
			if item.EpisodeID > 0 {
				if err := tx.QueryRowContext(ctx,
					"SELECT status, COALESCE(file_path, ''), COALESCE(root_id, '') FROM episodes WHERE id = ?", item.EpisodeID,
				).Scan(&targetStatus, &targetPath, &targetRootID); err != nil {
					if err == sql.ErrNoRows {
						return nil
					}
					return err
				}
			} else if item.SlotID > 0 {
				if err := tx.QueryRowContext(ctx,
					"SELECT status, COALESCE(file_path, ''), COALESCE(root_id, '') FROM slots WHERE id = ?", item.SlotID,
				).Scan(&targetStatus, &targetPath, &targetRootID); err != nil {
					if err == sql.ErrNoRows {
						return nil
					}
					return err
				}
			}
			if targetStatus != "available" || strings.TrimSpace(targetPath) == "" {
				return nil
			}
			targetRootID = strings.TrimSpace(targetRootID)
			if targetRootID == "" && item.TitleID != nil && *item.TitleID > 0 {
				if err := tx.QueryRowContext(ctx,
					"SELECT COALESCE(root_id, '') FROM title_locations WHERE title_id = ?", *item.TitleID,
				).Scan(&targetRootID); err != nil && err != sql.ErrNoRows {
					return err
				}
				targetRootID = strings.TrimSpace(targetRootID)
			}
			if targetRootID == "" {
				if err := tx.QueryRowContext(ctx,
					"SELECT COALESCE(id, '') FROM library_roots WHERE is_main = 1 LIMIT 1",
				).Scan(&targetRootID); err != nil && err != sql.ErrNoRows {
					return err
				}
				targetRootID = strings.TrimSpace(targetRootID)
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE downloads SET state = 'imported', progress_pct = 100, final_path = ?, final_root_id = ?, final_root_source = 'reconcile', last_error = '', updated_at = ? WHERE id = ?",
				targetPath, targetRootID, nowStr, item.ID,
			); err != nil {
				return err
			}
			updated = true
			return nil
		})
		if werr != nil {
			return healed, werr
		}
		if updated {
			healed++
		}
	}
	return healed, nil
}

func parseTimestampUTC(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.UTC(), nil
	}
	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return ts.UTC(), nil
}

// SyncLiveProgress copies what the download clients report onto the active download rows: a
// grabbed download the client has started is recorded as "downloading", and progress_pct
// follows the client's figure. Only rows whose figures changed are written.
func (s *Service) SyncLiveProgress(ctx context.Context, active []DownloadItem, live LiveView) int {
	type key struct {
		client int64
		ext    string
	}
	byKey := make(map[key]LiveQueueItem, len(live.Items))
	for _, it := range live.Items {
		if it.ClientID > 0 && strings.TrimSpace(it.ExternalID) != "" {
			byKey[key{it.ClientID, strings.ToLower(strings.TrimSpace(it.ExternalID))}] = it
		}
	}
	type change struct {
		id       int64
		from, to string
		pct      float64
	}
	var changes []change
	for _, d := range active {
		if d.ClientID == nil || (d.State != "grabbed" && d.State != "downloading") {
			continue
		}
		it, ok := byKey[key{*d.ClientID, strings.ToLower(strings.TrimSpace(d.ExternalID))}]
		if !ok {
			continue
		}
		to := d.State
		if to == "grabbed" && (it.State != "queued" || it.ProgressPct > 0) {
			to = "downloading"
		}
		pct := min(max(it.ProgressPct, 0), 100)
		if to == d.State && math.Abs(pct-d.ProgressPct) < 1 {
			continue
		}
		changes = append(changes, change{d.ID, d.State, to, pct})
	}
	if len(changes) == 0 {
		return 0
	}
	now := s.nowUTC().Format(time.RFC3339Nano)
	n := 0
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, c := range changes {
			res, err := tx.ExecContext(ctx,
				"UPDATE downloads SET state = ?, progress_pct = ?, updated_at = ? WHERE id = ? AND state = ?",
				c.to, c.pct, now, c.id, c.from)
			if err != nil {
				return err
			}
			if k, _ := res.RowsAffected(); k > 0 {
				n++
			}
		}
		return nil
	})
	return n
}
