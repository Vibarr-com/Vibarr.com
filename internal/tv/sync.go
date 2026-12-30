package tv

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
)

var (
	ErrNoTMDBMatch  = errors.New("no confident TMDB match; supply tmdb_id")
	ErrTMDBConflict = errors.New("tmdb_id already belongs to another series")
	ErrSyncBusy     = errors.New("sync already running for this series")

	placeholderSxxExxRe = regexp.MustCompile(`^S\d{2,4}E\d{2,}$`)
)

// SyncSource is satisfied by *metadata.Client (and fakes in unit tests).
type SyncSource interface {
	TVDetails(ctx context.Context, tmdbID int64) (*metadata.TVDetails, error)
	TVSeason(ctx context.Context, tmdbID int64, season int) (*metadata.TVSeason, error)
	FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error)
	ResolveTVID(ctx context.Context, title string, year int) (int64, error)
}

type SyncOptions struct {
	TMDBID          int64 `json:"tmdb_id"`
	IncludeSpecials bool  `json:"include_specials"`
	MaxSeasons      int   `json:"max_seasons"`
	// Background marks a sync nobody asked for: it removes no episodes and does not make the series
	// count as recently changed.
	Background bool `json:"-"`
}

type SyncReport struct {
	SeriesID         int64  `json:"series_id"`
	TMDBID           int64  `json:"tmdb_id"`
	Matched          string `json:"matched"` // existing | tvdb | search | manual
	SeasonsFetched   int    `json:"seasons_fetched"`
	EpisodesAdded    int    `json:"episodes_added"`
	NamesUpdated     int    `json:"names_updated"`
	AirDatesUpdated  int    `json:"air_dates_updated"`
	Pruned           int    `json:"pruned"`
	SkippedLocked    int    `json:"skipped_locked"`
	SkippedProtected int    `json:"skipped_protected"`
	PosterUpdated    bool   `json:"poster_updated"`
	OverviewUpdated  bool   `json:"overview_updated"`
	YearUpdated      bool   `json:"year_updated"`
	Partial          bool   `json:"partial"`
	SyncedAt         string `json:"synced_at"`
}

func isPlaceholderEpisodeName(name string, epNum int) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return true
	}
	if placeholderSxxExxRe.MatchString(strings.ToUpper(s)) {
		return true
	}
	if strings.EqualFold(s, "Episode "+strconv.Itoa(epNum)) {
		return true
	}
	return false
}

// Sync fetches real season & episode metadata from TMDB and merges it into SQLite without ever
// touching episode status, file_path, file_size_bytes, last_searched_at, absolute_number, or scene mappings,
// and without modifying manually edited (meta_locked=1) episodes.
func (s *Service) Sync(ctx context.Context, src SyncSource, seriesID int64, opt SyncOptions) (SyncReport, error) {
	if src == nil {
		return SyncReport{}, metadata.ErrTMDBUnavailable
	}
	if _, loaded := s.syncing.LoadOrStore(seriesID, struct{}{}); loaded {
		return SyncReport{}, ErrSyncBusy
	}
	defer s.syncing.Delete(seriesID)

	maxSeasons := opt.MaxSeasons
	if maxSeasons <= 0 {
		maxSeasons = 30
	}
	if maxSeasons > 100 {
		maxSeasons = 100
	}

	// 1. Load existing TV series (read-only before network I/O)
	var (
		title     string
		year      int
		curTMDB   int64
		curTVDB   int64
		curPoster string
		curOvervw string
	)
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT title, year, COALESCE(tmdb_id, 0), COALESCE(tvdb_id, 0), poster_url, overview FROM titles WHERE id = ? AND media_type = 'tv'",
		seriesID,
	).Scan(&title, &year, &curTMDB, &curTVDB, &curPoster, &curOvervw)
	if err != nil {
		return SyncReport{}, err
	}

	// 2. Resolve TMDB ID: manual > existing > TVDB /find > title+year search
	var tmdbID int64
	var matched string
	switch {
	case opt.TMDBID > 0:
		tmdbID = opt.TMDBID
		matched = "manual"
	case curTMDB > 0:
		tmdbID = curTMDB
		matched = "existing"
	default:
		if curTVDB > 0 {
			if id, ferr := src.FindTVByTVDB(ctx, curTVDB); ferr == nil && id > 0 {
				tmdbID = id
				matched = "tvdb"
			} else if ferr != nil && !errors.Is(ferr, metadata.ErrTMDBNotFound) {
				return SyncReport{}, ferr
			}
		}
		if tmdbID == 0 {
			id, rerr := src.ResolveTVID(ctx, title, year)
			if rerr != nil {
				if errors.Is(rerr, metadata.ErrTMDBNotFound) {
					return SyncReport{}, ErrNoTMDBMatch
				}
				return SyncReport{}, rerr
			}
			tmdbID = id
			matched = "search"
		}
	}

	// 3. Fetch TVDetails + seasons (ALL network I/O finishes before WriteMain!)
	details, err := src.TVDetails(ctx, tmdbID)
	if err != nil {
		return SyncReport{}, err
	}

	seasonNums := make([]int, 0, len(details.Seasons))
	for _, st := range details.Seasons {
		if st.SeasonNumber < 0 {
			continue
		}
		if st.SeasonNumber == 0 && !opt.IncludeSpecials {
			continue
		}
		seasonNums = append(seasonNums, st.SeasonNumber)
	}
	sort.Ints(seasonNums)
	regularSeasonsTruncated := false
	if len(seasonNums) > maxSeasons {
		regularSeasonsTruncated = true
		// Keep the newest seasons for long-running / year-numbered shows
		// so current air dates and auto-hunts are never dropped; preserve Season 0 if IncludeSpecials was requested.
		if seasonNums[0] == 0 && maxSeasons > 1 {
			tail := seasonNums[len(seasonNums)-(maxSeasons-1):]
			seasonNums = append([]int{0}, tail...)
		} else {
			seasonNums = seasonNums[len(seasonNums)-maxSeasons:]
		}
	}

	fetchedSeasons := make(map[int]bool, len(seasonNums))
	tmdbEps := make([]metadata.TVEpisode, 0, len(seasonNums)*10)
	partial := false
	for _, seNum := range seasonNums {
		se, serr := src.TVSeason(ctx, tmdbID, seNum)
		if serr != nil {
			partial = true
			continue
		}
		fetchedSeasons[seNum] = true
		tmdbEps = append(tmdbEps, se.Episodes...)
	}

	// Sort TMDB episodes by (season, episode) to compute stable ordinal absolute numbers for new rows.
	sort.Slice(tmdbEps, func(i, j int) bool {
		if tmdbEps[i].SeasonNumber != tmdbEps[j].SeasonNumber {
			return tmdbEps[i].SeasonNumber < tmdbEps[j].SeasonNumber
		}
		return tmdbEps[i].EpisodeNumber < tmdbEps[j].EpisodeNumber
	})

	type seKey struct{ se, ep int }
	tmdbSet := make(map[seKey]bool, len(tmdbEps))
	for _, e := range tmdbEps {
		tmdbSet[seKey{e.SeasonNumber, e.EpisodeNumber}] = true
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	report := SyncReport{
		SeriesID:       seriesID,
		TMDBID:         tmdbID,
		Matched:        matched,
		SeasonsFetched: len(fetchedSeasons),
		Partial:        partial,
		SyncedAt:       now,
	}

	// 4. Single short WriteMain transaction
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Re-verify series exists and check TMDB conflict if updating tmdb_id
		var curT int64
		var curY int
		var curP, curO, monitorMode string
		if err := tx.QueryRowContext(
			ctx,
			"SELECT COALESCE(tmdb_id, 0), year, poster_url, overview, COALESCE(monitor_mode, 'all') FROM titles WHERE id = ? AND media_type = 'tv'",
			seriesID,
		).Scan(&curT, &curY, &curP, &curO, &monitorMode); err != nil {
			return err
		}
		isPilot := strings.EqualFold(strings.TrimSpace(monitorMode), "pilot")
		var unlockedSeasons map[int]bool
		if isPilot {
			unlockedSeasons = make(map[int]bool)
			pRows, perr := tx.QueryContext(ctx, "SELECT season_number FROM pilot_prefetch_state WHERE title_id = ?", seriesID)
			if perr != nil {
				return perr
			}
			for pRows.Next() {
				var sn int
				if err := pRows.Scan(&sn); err != nil {
					_ = pRows.Close()
					return err
				}
				unlockedSeasons[sn] = true
			}
			if err := pRows.Err(); err != nil {
				_ = pRows.Close()
				return err
			}
			_ = pRows.Close()
		}

		if curT != tmdbID {
			var conflictID int64
			if err := tx.QueryRowContext(
				ctx,
				"SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = ? AND id <> ?",
				tmdbID, seriesID,
			).Scan(&conflictID); err == nil && conflictID > 0 {
				return ErrTMDBConflict
			}
		}

		// A changed TMDB id means existing poster, overview, and unlocked episode metadata belong to another show.
		rematch := curT > 0 && curT != tmdbID
		safePoster := db.SafePosterURL(details.PosterURL)
		cleanOvervw := db.SanitizeText(details.Overview, 2000)
		newPoster := curP
		if (newPoster == "" || rematch) && safePoster != "" {
			newPoster = safePoster
			report.PosterUpdated = true
		}
		newOvervw := curO
		if (newOvervw == "" || rematch) && cleanOvervw != "" {
			newOvervw = cleanOvervw
			report.OverviewUpdated = true
		}

		newYear := curY
		if newYear == 0 && details.Year > 0 {
			newYear = details.Year
			report.YearUpdated = true
		}

		if _, err := tx.ExecContext(
			ctx,
			"UPDATE titles SET tmdb_id = ?, year = ?, poster_url = ?, overview = ?, meta_synced_at = ?, updated_at = CASE WHEN ? THEN updated_at ELSE ? END WHERE id = ? AND media_type = 'tv'",
			tmdbID, newYear, newPoster, newOvervw, now, opt.Background, now, seriesID,
		); err != nil {
			return err
		}

		wanted, err := requestedScope(ctx, tx, seriesID)
		if err != nil {
			return err
		}

		// Load existing episodes & used absolute numbers
		type existingEp struct {
			id         int64
			se, ep     int
			name       string
			airDate    string
			overview   string
			status     string
			filePath   string
			metaLocked bool
		}
		existing := make(map[seKey]existingEp)
		usedAbs := make(map[int]bool)
		// Per season: true when at least one of its stored episodes is monitored.
		seasonMonitored := make(map[int]bool)

		rows, err := tx.QueryContext(
			ctx,
			"SELECT id, season_number, episode_number, absolute_number, name, air_date, overview, status, file_path, meta_locked, monitored FROM episodes WHERE title_id = ?",
			seriesID,
		)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ex existingEp
			var absNum, locked, monitored int
			if err := rows.Scan(&ex.id, &ex.se, &ex.ep, &absNum, &ex.name, &ex.airDate, &ex.overview, &ex.status, &ex.filePath, &locked, &monitored); err != nil {
				_ = rows.Close()
				return err
			}
			ex.metaLocked = locked != 0
			seasonMonitored[ex.se] = seasonMonitored[ex.se] || monitored != 0
			existing[seKey{ex.se, ex.ep}] = ex
			if absNum > 0 {
				usedAbs[absNum] = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		// Merge TMDB episodes. Only compute ordinal absolute numbers when every regular season was fetched.
		assignAbs := !partial && !regularSeasonsTruncated
		ordAbs := 0
		for _, te := range tmdbEps {
			if te.SeasonNumber >= 1 {
				ordAbs++
			}
			cleanName := db.SanitizeText(te.Name, 200)
			cleanAir := strings.TrimSpace(te.AirDate)
			if !db.ValidAirDate(cleanAir) {
				cleanAir = ""
			}
			cleanEpOv := db.SanitizeText(te.Overview, 2000)

			k := seKey{te.SeasonNumber, te.EpisodeNumber}
			if ex, ok := existing[k]; ok {
				if ex.metaLocked {
					report.SkippedLocked++
					continue
				}
				nextName := ex.name
				nameChanged := false
				if cleanName != "" && (isPlaceholderEpisodeName(ex.name, ex.ep) || rematch) && cleanName != ex.name {
					nextName = cleanName
					nameChanged = true
				}
				nextAir := ex.airDate
				airChanged := false
				if cleanAir != ex.airDate {
					nextAir = cleanAir
					airChanged = true
				}
				nextOv := ex.overview
				ovChanged := false
				if (ex.overview == "" || rematch) && cleanEpOv != "" && cleanEpOv != ex.overview {
					nextOv = cleanEpOv
					ovChanged = true
				}
				if nameChanged || airChanged || ovChanged {
					// INVARIANT: Never mention status, file_path, file_size_bytes, last_searched_at, absolute_number, or scene_*!
					if _, err := tx.ExecContext(
						ctx,
						"UPDATE episodes SET name = ?, air_date = ?, overview = ?, updated_at = ? WHERE id = ? AND title_id = ?",
						nextName, nextAir, nextOv, now, ex.id, seriesID,
					); err != nil {
						return err
					}
					if nameChanged {
						report.NamesUpdated++
					}
					if airChanged {
						report.AirDatesUpdated++
					}
				}
				continue
			}

			// Insert missing episode row
			absVal := 0
			if assignAbs && te.SeasonNumber >= 1 && !usedAbs[ordAbs] {
				absVal = ordAbs
				usedAbs[ordAbs] = true
			}
			// A new episode follows its season (unmonitored when the season already has episodes and
			// none is monitored, or in pilot mode for newly discovered seasons > 1 not yet unlocked)
			// and any approved season/episode request scope on the series.
			monitoredVal := 1
			if followed, known := seasonMonitored[te.SeasonNumber]; known && !followed {
				monitoredVal = 0
			} else if !known && isPilot && te.SeasonNumber > 1 && !unlockedSeasons[te.SeasonNumber] {
				monitoredVal = 0
			} else if !wanted(te.SeasonNumber, te.EpisodeNumber) {
				monitoredVal = 0
			}
			res, err := tx.ExecContext(
				ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, absolute_number, scene_season, scene_episode, name, air_date, overview, status, monitored, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'missing', ?, ?, ?) ON CONFLICT(title_id, season_number, episode_number) DO NOTHING",
				seriesID, te.SeasonNumber, te.EpisodeNumber, absVal, te.SeasonNumber, te.EpisodeNumber,
				cleanName, cleanAir, cleanEpOv, monitoredVal, now, now,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				report.EpisodesAdded++
			}
		}

		// Prune phantom synthetic rows safely (only when !partial and season was actually fetched)
		if !partial && !opt.Background && len(fetchedSeasons) > 0 {
			for k, ex := range existing {
				if tmdbSet[k] {
					continue
				}
				if ex.se < 1 || !fetchedSeasons[ex.se] {
					continue
				}
				if ex.status != "missing" || ex.filePath != "" || ex.metaLocked {
					report.SkippedProtected++
					continue
				}
				var activeDL int
				if err := tx.QueryRowContext(
					ctx,
					"SELECT COUNT(*) FROM downloads WHERE episode_id = ? AND state IN ('pending_dispatch','dispatch_unknown','queued','grabbed','downloading','completed','stable','unpacking','unpacked','importing')",
					ex.id,
				).Scan(&activeDL); err != nil {
					return err
				}
				if activeDL > 0 {
					report.SkippedProtected++
					continue
				}
				if _, err := tx.ExecContext(ctx, "DELETE FROM episodes WHERE id = ? AND title_id = ?", ex.id, seriesID); err != nil {
					return err
				}
				report.Pruned++
			}
		}
		return nil
	})
	if err != nil {
		return SyncReport{}, err
	}
	return report, nil
}

// ListUnsyncedSeriesIDs returns up to limit TV series IDs that have no tmdb_id or have never been synced.
func (s *Service) ListUnsyncedSeriesIDs(ctx context.Context, limit int) ([]int64, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id FROM titles WHERE media_type = 'tv' AND (tmdb_id IS NULL OR tmdb_id <= 0 OR meta_synced_at = '') ORDER BY id ASC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListStaleSeriesIDs returns the series whose episode list was last fetched before the given time and
// that are watched for new episodes, longest ago first.
func (s *Service) ListStaleSeriesIDs(ctx context.Context, before time.Time) ([]int64, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT id FROM titles
		  WHERE media_type = 'tv' AND monitored = 1 AND tmdb_id > 0 AND meta_synced_at <> '' AND meta_synced_at < ?
		    AND EXISTS (SELECT 1 FROM episodes WHERE title_id = titles.id AND monitored = 1)
		  ORDER BY meta_synced_at, id`, before.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FormatSyncSummary formats a compact notice string from a SyncReport.
func (r SyncReport) Summary() string {
	return fmt.Sprintf("Synced: +%d added, %d names, %d air dates, %d pruned", r.EpisodesAdded, r.NamesUpdated, r.AirDatesUpdated, r.Pruned)
}

// requestedScope reports which newly synced episodes start monitored when the series only exists
// for approved season/episode requests and has no monitored episodes outside that scope.
func requestedScope(ctx context.Context, tx *sql.Tx, seriesID int64) (func(season, episode int) bool, error) {
	everything := func(int, int) bool { return true }
	type key struct{ season, episode int }
	picked := map[key]bool{}
	rows, err := tx.QueryContext(ctx,
		"SELECT rt.season_number, CASE WHEN rt.scope = 'season' THEN 0 ELSE rt.episode_number END "+
			"FROM request_targets rt JOIN requests r ON r.id = rt.request_id JOIN titles t ON t.tmdb_id = r.tmdb_id AND t.media_type = 'tv' "+
			"WHERE t.id = ? AND r.media_type = 'tv' AND r.tmdb_id > 0 AND r.status IN ('approved', 'fulfilled') AND rt.scope IN ('season', 'episode')", seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.season, &k.episode); err != nil {
			return nil, err
		}
		picked[k] = true
	}
	if err := rows.Err(); err != nil || len(picked) == 0 {
		return everything, err
	}
	inScope := func(season, episode int) bool {
		return picked[key{season, 0}] || picked[key{season, episode}]
	}
	eps, err := tx.QueryContext(ctx, "SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND monitored = 1", seriesID)
	if err != nil {
		return nil, err
	}
	defer eps.Close()
	for eps.Next() {
		var season, episode int
		if err := eps.Scan(&season, &episode); err != nil {
			return nil, err
		}
		if !inScope(season, episode) {
			return everything, nil
		}
	}
	return inScope, eps.Err()
}
