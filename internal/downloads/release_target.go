package downloads

import (
	"context"
	"database/sql"
	"strings"

	"github.com/vibarr/vibarr/internal/scanner"
)

// activeShowCoverageTx inspects other running downloads for titleID that bring more than one episode
// (a season pack may be stored under one of its episodes) and reports whether a complete-series
// download covers all seasons, or which specific seasons are covered by running season-pack downloads.
func activeShowCoverageTx(ctx context.Context, tx *sql.Tx, titleID, excludeDownloadID int64) (coverAll bool, coveredSeasons map[int]bool) {
	rows, err := tx.QueryContext(ctx,
		"SELECT release_title, COALESCE(episode_id, 0) FROM downloads WHERE title_id = ? AND COALESCE(slot_id, 0) = 0 AND id != ? AND state NOT IN ('imported', 'failed', 'blocked')",
		titleID, excludeDownloadID,
	)
	if err != nil {
		return false, nil
	}
	defer rows.Close()
	for rows.Next() {
		var relTitle string
		var episodeID int64
		if rows.Scan(&relTitle, &episodeID) != nil {
			continue
		}
		safeRel := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(relTitle)
		p := scanner.ParseFilename(safeRel+".mkv", 0)
		if !p.IsSeasonPack || p.Season <= 0 {
			if episodeID > 0 {
				continue // one episode, which the caller checks by its id
			}
			return true, nil
		}
		endSeason := p.SeasonEnd
		if endSeason < p.Season {
			endSeason = p.Season
		}
		if coveredSeasons == nil {
			coveredSeasons = map[int]bool{}
		}
		for s := p.Season; s <= endSeason; s++ {
			coveredSeasons[s] = true
		}
	}
	return false, coveredSeasons
}

// ReleaseGrabbedTargetsTx resets a movie slot, episode, or season pack's grabbed episodes back to 'missing'
// inside an existing write transaction when a download fails, is blocked, or is removed — provided no other
// active download still targets that slot/episode. Prevents targets from staying stuck in 'grabbed' forever.
func ReleaseGrabbedTargetsTx(ctx context.Context, tx *sql.Tx, downloadID int64, titleID *int64, slotID, episodeID int64, now string) {
	if tx == nil {
		return
	}
	if slotID > 0 {
		var other int
		_ = tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE slot_id = ? AND id != ? AND state NOT IN ('imported', 'failed', 'blocked')",
			slotID, downloadID,
		).Scan(&other)
		if other == 0 {
			_, _ = tx.ExecContext(ctx, "UPDATE slots SET status = 'missing', updated_at = ? WHERE id = ? AND status = 'grabbed'", now, slotID)
		}
		return
	}
	if episodeID > 0 {
		var other int
		_ = tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE episode_id = ? AND id != ? AND state NOT IN ('imported', 'failed', 'blocked')",
			episodeID, downloadID,
		).Scan(&other)
		if other == 0 {
			_, _ = tx.ExecContext(ctx, "UPDATE episodes SET status = 'missing', updated_at = ? WHERE id = ? AND status = 'grabbed'", now, episodeID)
		}
		// Season packs grabbed from episode search / AutoHunt store episode_id = ep1.ID while marking
		// the entire covered season range as 'grabbed'. Release those episodes too when the pack fails
		// so E02..E10 never stay stuck in 'grabbed' forever.
		if titleID != nil && *titleID > 0 && downloadID > 0 {
			var relTitle string
			if err := tx.QueryRowContext(ctx, "SELECT release_title FROM downloads WHERE id = ?", downloadID).Scan(&relTitle); err == nil && strings.TrimSpace(relTitle) != "" {
				safeRel := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(relTitle)
				if p := scanner.ParseFilename(safeRel+".mkv", 0); p.IsSeasonPack && p.Season > 0 {
					endSeason := p.SeasonEnd
					if endSeason < p.Season {
						endSeason = p.Season
					}
					coverAll, coveredSeasons := activeShowCoverageTx(ctx, tx, *titleID, downloadID)
					if !coverAll {
						for s := p.Season; s <= endSeason; s++ {
							if coveredSeasons[s] {
								continue
							}
							_, _ = tx.ExecContext(ctx,
								"UPDATE episodes SET status = 'missing', updated_at = ? WHERE title_id = ? AND season_number = ? AND status = 'grabbed' "+
									"AND NOT EXISTS (SELECT 1 FROM downloads d WHERE d.episode_id = episodes.id "+
									"AND d.id != ? AND d.state NOT IN ('imported', 'failed', 'blocked'))",
								now, *titleID, s, downloadID,
							)
						}
					}
				}
			}
		}
		return
	}
	if titleID != nil && *titleID > 0 {
		// Season-pack download failed/removed: reset grabbed episodes of this series that have no other active download.
		coverAll, coveredSeasons := activeShowCoverageTx(ctx, tx, *titleID, downloadID)
		if coverAll {
			return
		}
		if len(coveredSeasons) == 0 {
			_, _ = tx.ExecContext(ctx,
				"UPDATE episodes SET status = 'missing', updated_at = ? WHERE title_id = ? AND status = 'grabbed' "+
					"AND NOT EXISTS (SELECT 1 FROM downloads d WHERE d.episode_id = episodes.id "+
					"AND d.id != ? AND d.state NOT IN ('imported', 'failed', 'blocked'))",
				now, *titleID, downloadID,
			)
			return
		}
		placeholders := make([]string, 0, len(coveredSeasons))
		args := []any{now, *titleID}
		for s := range coveredSeasons {
			placeholders = append(placeholders, "?")
			args = append(args, s)
		}
		args = append(args, downloadID)
		_, _ = tx.ExecContext(ctx,
			"UPDATE episodes SET status = 'missing', updated_at = ? WHERE title_id = ? AND status = 'grabbed' "+
				"AND season_number NOT IN ("+strings.Join(placeholders, ",")+") "+
				"AND NOT EXISTS (SELECT 1 FROM downloads d WHERE d.episode_id = episodes.id "+
				"AND d.id != ? AND d.state NOT IN ('imported', 'failed', 'blocked'))",
			args...,
		)
	}
}

// ReleaseGrabbedTargetsByExternalTx marks active downloads for (clientID, externalID) failed (if not already terminal)
// and releases their grabbed slots/episodes back to 'missing' so Auto-Hunt can grab a replacement.
func ReleaseGrabbedTargetsByExternalTx(ctx context.Context, tx *sql.Tx, clientID int64, externalID, reason, now string) {
	if tx == nil || clientID <= 0 || strings.TrimSpace(externalID) == "" {
		return
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id, title_id, COALESCE(slot_id, 0), COALESCE(episode_id, 0) FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?) AND state NOT IN ('imported', 'failed', 'blocked')",
		clientID, externalID,
	)
	if err != nil {
		return
	}
	type targetRow struct {
		id        int64
		titleID   *int64
		slotID    int64
		episodeID int64
	}
	var targets []targetRow
	for rows.Next() {
		var r targetRow
		var tid sql.NullInt64
		if rows.Scan(&r.id, &tid, &r.slotID, &r.episodeID) == nil {
			if tid.Valid {
				v := tid.Int64
				r.titleID = &v
			}
			targets = append(targets, r)
		}
	}
	_ = rows.Close()

	_, _ = tx.ExecContext(ctx,
		"UPDATE downloads SET state = 'failed', last_error = ?, updated_at = ? "+
			"WHERE client_id = ? AND lower(external_id) = lower(?) AND state NOT IN ('imported', 'failed', 'blocked')",
		reason, now, clientID, externalID,
	)
	for _, tr := range targets {
		ReleaseGrabbedTargetsTx(ctx, tx, tr.id, tr.titleID, tr.slotID, tr.episodeID, now)
	}
}

// failActiveDownloadsOfClientTx fails every download still queued or running on a client that is being
// deleted and hands its targets back, since nothing polls a download once its client is gone. Downloads
// the client already finished keep their state so their files can still be imported.
func failActiveDownloadsOfClientTx(ctx context.Context, tx *sql.Tx, clientID int64, reason, now string) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, title_id, COALESCE(slot_id, 0), COALESCE(episode_id, 0) FROM downloads WHERE client_id = ? AND state IN ('grabbed', 'downloading')",
		clientID,
	)
	if err != nil {
		return
	}
	type targetRow struct {
		id        int64
		titleID   *int64
		slotID    int64
		episodeID int64
	}
	var targets []targetRow
	for rows.Next() {
		var r targetRow
		var tid sql.NullInt64
		if rows.Scan(&r.id, &tid, &r.slotID, &r.episodeID) == nil {
			if tid.Valid {
				v := tid.Int64
				r.titleID = &v
			}
			targets = append(targets, r)
		}
	}
	_ = rows.Close()
	for _, tr := range targets {
		if _, err := tx.ExecContext(ctx,
			"UPDATE downloads SET state = 'failed', last_error = ?, updated_at = ? WHERE id = ? AND state IN ('grabbed', 'downloading')",
			reason, now, tr.id,
		); err != nil {
			continue
		}
		ReleaseGrabbedTargetsTx(ctx, tx, tr.id, tr.titleID, tr.slotID, tr.episodeID, now)
	}
}

// releaseClientlessGrabsTx ends downloads of protocol that were grabbed while no downloader was
// switched on. Nothing can send them later, so their targets go back to 'missing' and the next
// search sends a release to the downloader that is now on.
func releaseClientlessGrabsTx(ctx context.Context, tx *sql.Tx, protocol, now string) error {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, title_id, COALESCE(slot_id, 0), COALESCE(episode_id, 0) FROM downloads WHERE client_id IS NULL AND dispatched = 0 AND state = 'grabbed' AND protocol = ?",
		protocol,
	)
	if err != nil {
		return err
	}
	type target struct {
		id, slotID, episodeID int64
		titleID               *int64
	}
	var targets []target
	for rows.Next() {
		var tr target
		var tid sql.NullInt64
		if err := rows.Scan(&tr.id, &tid, &tr.slotID, &tr.episodeID); err != nil {
			_ = rows.Close()
			return err
		}
		if tid.Valid {
			v := tid.Int64
			tr.titleID = &v
		}
		targets = append(targets, tr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, tr := range targets {
		if _, err := tx.ExecContext(ctx,
			"UPDATE downloads SET state = 'failed', last_error = ?, updated_at = ? WHERE id = ? AND state = 'grabbed' AND client_id IS NULL",
			"Grabbed while no downloader was switched on, so it was never sent. Vibarr will search for it again.", now, tr.id,
		); err != nil {
			return err
		}
		ReleaseGrabbedTargetsTx(ctx, tx, tr.id, tr.titleID, tr.slotID, tr.episodeID, now)
	}
	return nil
}
