package downloads

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/scanner"
)

const packEpisodesReleasedKey = "imported_pack_episodes_released"

// ReleaseEpisodesOfImportedPacks makes episodes wanted again that earlier versions left on 'grabbed'
// although the pack they were grabbed with was imported without them. It runs once per database and
// returns how many episodes it changed. An episode is changed only when it has no file, was marked
// while such a pack was on its way, and no other download of its show has yet to end.
func (s *Service) ReleaseEpisodesOfImportedPacks(ctx context.Context) (int64, error) {
	var released int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var done string
		err := tx.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", packEpisodesReleasedKey).Scan(&done)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		ids, err := episodesLeftByImportedPacks(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, id := range ids {
			// Without a record of a file the automatic search knows that the imported pack lacks the episode.
			if _, err := tx.ExecContext(ctx,
				"UPDATE episodes SET status = 'missing', measured_quality = '', file_size_bytes = 0, updated_at = ? WHERE id = ? AND status = 'grabbed' AND file_path = ''",
				now, id,
			); err != nil {
				return err
			}
		}
		released = int64(len(ids))
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO schema_meta (key, value) VALUES (?, '1')", packEpisodesReleasedKey)
		return err
	})
	if err != nil {
		return 0, err
	}
	return released, nil
}

func episodesLeftByImportedPacks(ctx context.Context, tx *sql.Tx) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.season_number, e.updated_at, d.release_title, COALESCE(d.episode_id, 0), d.created_at, d.updated_at
		FROM episodes e JOIN downloads d ON d.title_id = e.title_id AND d.state = 'imported' AND COALESCE(d.slot_id, 0) = 0
		WHERE e.status = 'grabbed' AND e.file_path = ''
		  AND NOT EXISTS (SELECT 1 FROM downloads o WHERE o.title_id = e.title_id AND o.state NOT IN ('imported', 'failed', 'blocked'))
		  AND NOT EXISTS (SELECT 1 FROM downloads o WHERE o.episode_id = e.id AND o.state NOT IN ('imported', 'failed', 'blocked'))
		ORDER BY e.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id, storedUnder int64
		var season int
		var markedAt, release, startedAt, importedAt string
		if err := rows.Scan(&id, &season, &markedAt, &release, &storedUnder, &startedAt, &importedAt); err != nil {
			return nil, err
		}
		if len(ids) > 0 && ids[len(ids)-1] == id {
			continue
		}
		if packHoldsSeason(release, storedUnder, season) && timeWithin(markedAt, startedAt, importedAt) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// packHoldsSeason reports whether a release is a pack that covers the season. A name that gives no
// season stands for the whole show only when the download was stored under the show itself.
func packHoldsSeason(release string, storedUnder int64, season int) bool {
	if !scanner.HoldsSeveralEpisodes(release) {
		return false
	}
	p := scanner.ParseRelease(release)
	if p.IsSeasonPack && p.Season > 0 {
		return season >= p.Season && season <= max(p.Season, p.SeasonEnd)
	}
	return storedUnder == 0
}

// timeWithin reports whether from <= at <= to. A time that cannot be read is never within.
func timeWithin(at, from, to string) bool {
	var ts [3]time.Time
	for i, raw := range []string{at, from, to} {
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
		if err != nil {
			return false
		}
		ts[i] = t
	}
	return !ts[0].Before(ts[1]) && !ts[0].After(ts[2])
}
