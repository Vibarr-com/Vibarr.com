package tv

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

var (
	ErrInvalidAirDate = errors.New("air_date must be YYYY-MM-DD or empty")
	ErrInvalidName    = errors.New("episode name must be <= 200 characters with no control characters")
	ErrEmptyPatch     = errors.New("at least one field (name or air_date) must be provided")
	ErrTitleRequired  = errors.New("title is required")
)

type ErrDuplicateSeries struct {
	ExistingID int64
}

func (e *ErrDuplicateSeries) Error() string {
	return fmt.Sprintf("series already in library (id=%d)", e.ExistingID)
}

type EpisodePatch struct {
	Name    *string `json:"name"`
	AirDate *string `json:"air_date"`
}

// ValidAirDate reports whether s is empty (undated) or a strict valid YYYY-MM-DD calendar date.
func ValidAirDate(s string) bool {
	return db.ValidAirDate(s)
}

// IsUnaired reports whether an episode's air_date is strictly after todayUTC (YYYY-MM-DD).
func IsUnaired(airDate, todayUTC string) bool {
	return airDate != "" && ValidAirDate(airDate) && airDate > todayUTC
}

type Episode struct {
	ID             int64  `json:"id"`
	TitleID        int64  `json:"title_id"`
	SeasonNumber   int    `json:"season_number"`
	EpisodeNumber  int    `json:"episode_number"`
	AbsoluteNumber int    `json:"absolute_number"`
	AniDBEpisode   string `json:"anidb_episode"`
	SceneSeason    int    `json:"scene_season"`
	SceneEpisode   int    `json:"scene_episode"`
	Name           string `json:"name"`
	AirDate        string `json:"air_date"`
	Overview       string `json:"overview,omitempty"`
	MetaLocked     bool   `json:"meta_locked"`
	Status         string `json:"status"`
	FilePath       string `json:"file_path,omitempty"`
	RootID         string `json:"root_id,omitempty"`
	// Unmonitored is set when automatic search skips this episode.
	Unmonitored bool `json:"unmonitored,omitempty"`
}

type SeasonSummary struct {
	Season  int `json:"season"`
	Total   int `json:"total"`
	Have    int `json:"have"`
	Grabbed int `json:"grabbed"`
	// Skipped counts missing episodes that automatic search leaves alone.
	Skipped int `json:"skipped,omitempty"`
}

type Series struct {
	ID             int64           `json:"id"`
	TMDBID         int64           `json:"tmdb_id"`
	Title          string          `json:"title"`
	Year           int             `json:"year"`
	Overview       string          `json:"overview"`
	PosterURL      string          `json:"poster_url"`
	Monitored      bool            `json:"monitored"`
	Pinned         bool            `json:"pinned"`
	PinnedAt       string          `json:"pinned_at,omitempty"`
	MetaSyncedAt   string          `json:"meta_synced_at,omitempty"`
	Profile        string          `json:"profile"`
	TVDBID         int64           `json:"tvdb_id"`
	AniDBID        int64           `json:"anidb_id"`
	EpisodeCount   int             `json:"episode_count,omitempty"`
	AvailableCount int             `json:"available_count,omitempty"`
	GrabbedCount   int             `json:"grabbed_count,omitempty"`
	SkippedCount   int             `json:"skipped_count,omitempty"`
	Seasons        []SeasonSummary `json:"seasons,omitempty"`
	Episodes       []Episode       `json:"episodes"`
	CreatedAt      string          `json:"created_at"`
}

// SeasonSpec defines an exact season number and episode count (preserving year-based seasons like 2009..2026
// and avoiding phantom episodes during Sonarr migrations).
type SeasonSpec struct {
	SeasonNumber int `json:"season_number"`
	EpisodeCount int `json:"episode_count"`
}

// EpisodeSpec is one known episode for a batch import (real numbering instead of placeholders).
type EpisodeSpec struct {
	Season   int    `json:"season"`
	Episode  int    `json:"episode"`
	Absolute int    `json:"absolute"`
	Name     string `json:"name"`
	AirDate  string `json:"air_date"`
}

type AddSeriesInput struct {
	TMDBID         int64        `json:"tmdb_id"`
	Title          string       `json:"title"`
	Year           int          `json:"year"`
	Overview       string       `json:"overview"`
	PosterURL      string       `json:"poster_url"`
	Monitored      *bool        `json:"monitored,omitempty"`
	Profile        string       `json:"profile,omitempty"`
	TVDBID         int64        `json:"tvdb_id"`
	AniDBID        int64        `json:"anidb_id"`
	InitialSeasons int          `json:"initial_seasons"`
	EpsPerSeason   int          `json:"eps_per_season"`
	Seasons        []SeasonSpec `json:"seasons,omitempty"`
	// Episodes, when set, replaces the Seasons/placeholder plan in ImportSeriesBatch.
	Episodes []EpisodeSpec `json:"episodes,omitempty"`
}

type Service struct {
	db      *db.Manager
	syncing sync.Map // seriesID -> struct{}
}

func NewService(dbm *db.Manager) *Service {
	return &Service{db: dbm}
}

// ListOptions narrows a series listing. The zero value lists every series, newest first, with all
// of its episodes.
type ListOptions struct {
	// BeforeID keeps only series with a smaller id; pass the last id of the previous page to continue
	// a newest-first walk without skipping or repeating rows when the library changes in between.
	BeforeID int64
	// Limit caps the number of series returned (0 = no cap); Offset skips that many first.
	Limit  int
	Offset int
	// Search keeps series whose title contains the text, ignoring case.
	Search string
	// Summary replaces each series' episode list with per-season counts aggregated in SQL.
	Summary bool
	// OmitOverview leaves the series synopsis out, for grids that never show it.
	OmitOverview bool
}

func (o ListOptions) where() (string, []any) {
	clause, args := "media_type = 'tv'", []any{}
	if o.BeforeID > 0 {
		clause += " AND id < ?"
		args = append(args, o.BeforeID)
	}
	if q := db.NormalizeTitle(o.Search); q != "" {
		pat := db.ContainsPattern(q)
		clause += " AND (title LIKE ? " + db.LikeEscape + " OR CAST(year AS TEXT) LIKE ? " + db.LikeEscape + ")"
		args = append(args, pat, pat)
	}
	return clause, args
}

// from names the index a title search scans, so the search never reads the title rows it rejects.
func (o ListOptions) from() string {
	if db.NormalizeTitle(o.Search) != "" {
		return "titles INDEXED BY idx_titles_media_id_title_year"
	}
	return "titles"
}

func (s *Service) ListSeries(ctx context.Context) ([]Series, error) {
	return s.ListSeriesPage(ctx, ListOptions{})
}

// ListSeriesSummary loads all TV series with SQL-aggregated per-season counts instead of
// materializing 100,000+ episode rows into RAM/JSON for large libraries (e.g. 2,000+ shows).
func (s *Service) ListSeriesSummary(ctx context.Context) ([]Series, error) {
	return s.ListSeriesPage(ctx, ListOptions{Summary: true})
}

// CountSeries returns how many series match opts, ignoring its paging fields.
func (s *Service) CountSeries(ctx context.Context, opts ListOptions) (int, error) {
	opts.BeforeID = 0
	where, args := opts.where()
	var n int
	err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+opts.from()+" WHERE "+where, args...).Scan(&n)
	return n, err
}

// ListSeriesPage returns the series selected by opts, newest first. It runs two statements whatever
// the page size: one for the series and one for their episodes or season counts.
func (s *Service) ListSeriesPage(ctx context.Context, opts ListOptions) ([]Series, error) {
	overview := "overview"
	if opts.OmitOverview {
		overview = "''"
	}
	where, args := opts.where()
	query := "SELECT id, COALESCE(tmdb_id, 0), title, year, " + overview + ", poster_url, monitored, pinned, pinned_at, meta_synced_at, COALESCE(NULLIF(profile, ''), '1080p-direct'), COALESCE(tvdb_id, 0), COALESCE(anidb_id, 0), created_at " +
		"FROM " + opts.from() + " WHERE " + where + " ORDER BY id DESC"
	if opts.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, opts.Limit, max(opts.Offset, 0))
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}

	list := []Series{}
	idxByID := map[int64]int{}
	for rows.Next() {
		var sr Series
		var mon, pin int
		if err := rows.Scan(&sr.ID, &sr.TMDBID, &sr.Title, &sr.Year, &sr.Overview, &sr.PosterURL, &mon, &pin, &sr.PinnedAt, &sr.MetaSyncedAt, &sr.Profile, &sr.TVDBID, &sr.AniDBID, &sr.CreatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		sr.Monitored = mon != 0
		sr.Pinned = pin != 0
		if opts.Summary {
			sr.Seasons = []SeasonSummary{}
		}
		sr.Episodes = []Episode{}
		idxByID[sr.ID] = len(list)
		list = append(list, sr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(list) == 0 {
		return list, nil
	}

	// The page is newest first, so its ids span [last, first]; episodes of titles inside that span
	// that are not on the page are dropped by the idxByID lookup.
	minID, maxID := list[len(list)-1].ID, list[0].ID
	if opts.Summary {
		return list, s.fillSeasonSummaries(ctx, list, idxByID, minID, maxID)
	}

	epRows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT e.id, e.title_id, e.season_number, e.episode_number, e.absolute_number, e.anidb_episode, e.scene_season, e.scene_episode, e.name, e.air_date, e.overview, e.meta_locked, e.status, COALESCE(e.file_path, ''), "+
			"COALESCE(NULLIF(e.root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = e.title_id), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), ''), e.monitored = 0 "+
			"FROM episodes e WHERE e.title_id BETWEEN ? AND ? ORDER BY e.title_id, e.season_number, e.episode_number",
		minID, maxID,
	)
	if err != nil {
		return nil, err
	}
	defer epRows.Close()

	for epRows.Next() {
		var ep Episode
		var locked int
		if err := epRows.Scan(&ep.ID, &ep.TitleID, &ep.SeasonNumber, &ep.EpisodeNumber, &ep.AbsoluteNumber, &ep.AniDBEpisode, &ep.SceneSeason, &ep.SceneEpisode, &ep.Name, &ep.AirDate, &ep.Overview, &locked, &ep.Status, &ep.FilePath, &ep.RootID, &ep.Unmonitored); err != nil {
			return nil, err
		}
		ep.MetaLocked = locked != 0
		if idx, ok := idxByID[ep.TitleID]; ok {
			list[idx].Episodes = append(list[idx].Episodes, ep)
		}
	}
	return list, epRows.Err()
}

func (s *Service) fillSeasonSummaries(ctx context.Context, list []Series, idxByID map[int64]int, minID, maxID int64) error {
	sumRows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT e.title_id, e.season_number, COUNT(*), "+
			"SUM(CASE WHEN e.status = 'available' THEN 1 ELSE 0 END), "+
			"SUM(CASE WHEN e.status = 'grabbed' THEN 1 ELSE 0 END), "+
			"SUM(CASE WHEN e.status = 'missing' AND e.monitored = 0 THEN 1 ELSE 0 END) "+
			"FROM episodes e WHERE e.title_id BETWEEN ? AND ? "+
			"GROUP BY e.title_id, e.season_number "+
			"ORDER BY e.title_id, e.season_number",
		minID, maxID,
	)
	if err != nil {
		return err
	}
	defer sumRows.Close()

	for sumRows.Next() {
		var tid int64
		var ss SeasonSummary
		if err := sumRows.Scan(&tid, &ss.Season, &ss.Total, &ss.Have, &ss.Grabbed, &ss.Skipped); err != nil {
			return err
		}
		if idx, ok := idxByID[tid]; ok {
			list[idx].Seasons = append(list[idx].Seasons, ss)
			list[idx].EpisodeCount += ss.Total
			list[idx].AvailableCount += ss.Have
			list[idx].GrabbedCount += ss.Grabbed
			list[idx].SkippedCount += ss.Skipped
		}
	}
	return sumRows.Err()
}

// GetSeries loads a single TV series with its full ordered episode list on demand.
func (s *Service) GetSeries(ctx context.Context, id int64) (Series, error) {
	var sr Series
	var mon, pin int
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT id, COALESCE(tmdb_id, 0), title, year, overview, poster_url, monitored, pinned, pinned_at, meta_synced_at, COALESCE(NULLIF(profile, ''), '1080p-direct'), COALESCE(tvdb_id, 0), COALESCE(anidb_id, 0), created_at FROM titles WHERE id = ? AND media_type = 'tv'",
		id,
	).Scan(&sr.ID, &sr.TMDBID, &sr.Title, &sr.Year, &sr.Overview, &sr.PosterURL, &mon, &pin, &sr.PinnedAt, &sr.MetaSyncedAt, &sr.Profile, &sr.TVDBID, &sr.AniDBID, &sr.CreatedAt)
	if err != nil {
		return Series{}, err
	}
	sr.Monitored = mon != 0
	sr.Pinned = pin != 0
	sr.Episodes = []Episode{}

	epRows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, title_id, season_number, episode_number, absolute_number, anidb_episode, scene_season, scene_episode, name, air_date, overview, meta_locked, status, COALESCE(file_path, ''), "+
			"COALESCE(NULLIF(root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = episodes.title_id), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), ''), monitored = 0 "+
			"FROM episodes WHERE title_id = ? ORDER BY season_number ASC, episode_number ASC",
		id,
	)
	if err != nil {
		return Series{}, err
	}
	defer epRows.Close()

	for epRows.Next() {
		var ep Episode
		var locked int
		if err := epRows.Scan(&ep.ID, &ep.TitleID, &ep.SeasonNumber, &ep.EpisodeNumber, &ep.AbsoluteNumber, &ep.AniDBEpisode, &ep.SceneSeason, &ep.SceneEpisode, &ep.Name, &ep.AirDate, &ep.Overview, &locked, &ep.Status, &ep.FilePath, &ep.RootID, &ep.Unmonitored); err != nil {
			return Series{}, err
		}
		ep.MetaLocked = locked != 0
		sr.Episodes = append(sr.Episodes, ep)
		sr.EpisodeCount++
		switch ep.Status {
		case "available":
			sr.AvailableCount++
		case "grabbed":
			sr.GrabbedCount++
		case "missing":
			if ep.Unmonitored {
				sr.SkippedCount++
			}
		}
	}
	return sr, epRows.Err()
}

// GetEpisode loads a single episode and its parent TV series title (verifying media_type = 'tv').
func (s *Service) GetEpisode(ctx context.Context, titleID, epID int64) (Episode, string, error) {
	var ep Episode
	var seriesTitle string
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT e.id, e.title_id, e.season_number, e.episode_number, e.absolute_number, e.anidb_episode, e.scene_season, e.scene_episode, e.name, e.air_date, e.status, t.title "+
			"FROM episodes e INNER JOIN titles t ON t.id = e.title_id "+
			"WHERE e.id = ? AND e.title_id = ? AND t.media_type = 'tv'",
		epID, titleID,
	).Scan(&ep.ID, &ep.TitleID, &ep.SeasonNumber, &ep.EpisodeNumber, &ep.AbsoluteNumber, &ep.AniDBEpisode, &ep.SceneSeason, &ep.SceneEpisode, &ep.Name, &ep.AirDate, &ep.Status, &seriesTitle)
	return ep, seriesTitle, err
}

func normalizeSeasonSpecs(in AddSeriesInput) []SeasonSpec {
	if len(in.Seasons) > 0 {
		out := make([]SeasonSpec, 0, min(len(in.Seasons), 100))
		seen := map[int]bool{}
		for _, sn := range in.Seasons {
			if sn.SeasonNumber <= 0 || seen[sn.SeasonNumber] {
				continue
			}
			seen[sn.SeasonNumber] = true
			cnt := sn.EpisodeCount
			if cnt < 0 {
				cnt = 0
			}
			if cnt > 500 {
				cnt = 500
			}
			out = append(out, SeasonSpec{SeasonNumber: sn.SeasonNumber, EpisodeCount: cnt})
			if len(out) >= 100 {
				break
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	seasons := in.InitialSeasons
	if seasons <= 0 {
		seasons = 1
	}
	epsPer := in.EpsPerSeason
	if epsPer <= 0 {
		epsPer = 6
	}
	if seasons > 20 {
		seasons = 20
	}
	if epsPer > 50 {
		epsPer = 50
	}
	out := make([]SeasonSpec, seasons)
	for i := 0; i < seasons; i++ {
		out[i] = SeasonSpec{SeasonNumber: i + 1, EpisodeCount: epsPer}
	}
	return out
}

// AddSeries creates a TV series with canonical episodes mapped across TVDB SxxExx + Absolute + Scene numbering.
func (s *Service) AddSeries(ctx context.Context, in AddSeriesInput) (Series, error) {
	title := db.NormalizeTitle(in.Title)
	if title == "" {
		return Series{}, ErrTitleRequired
	}
	specs := normalizeSeasonSpecs(in)
	safePoster := db.SafePosterURL(in.PosterURL)
	cleanOverview := db.SanitizeText(in.Overview, 2000)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var created Series
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if in.TMDBID > 0 {
			var existingID int64
			if err := tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = ?", in.TMDBID).Scan(&existingID); err == nil && existingID > 0 {
				return &ErrDuplicateSeries{ExistingID: existingID}
			}
		}
		if in.TVDBID > 0 {
			var existingID int64
			if err := tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tvdb_id = ?", in.TVDBID).Scan(&existingID); err == nil && existingID > 0 {
				return &ErrDuplicateSeries{ExistingID: existingID}
			}
		}
		// Without a TMDB/TVDB id on either side, fall back to Unicode case-insensitive title + year so retried adds
		// (AI tools, double clicks) never create a second copy of the same show.
		if dupID, err := findSameTitleYear(ctx, tx, "tv", title, in.Year, in.TMDBID); err != nil {
			return err
		} else if dupID > 0 {
			return &ErrDuplicateSeries{ExistingID: dupID}
		}

		monitored := true
		if in.Monitored != nil {
			monitored = *in.Monitored
		}
		monInt := 0
		if monitored {
			monInt = 1
		}
		profile := strings.TrimSpace(in.Profile)
		if profile == "" {
			profile = "1080p-direct"
		}
		var id int64
		if err := tx.QueryRowContext(
			ctx,
			"INSERT INTO titles (media_type, tmdb_id, tvdb_id, anidb_id, title, year, overview, poster_url, monitored, profile, created_at, updated_at) "+
				"VALUES ('tv', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			nullInt(in.TMDBID), nullInt(in.TVDBID), nullInt(in.AniDBID), title, in.Year, cleanOverview, safePoster, monInt, profile, now, now,
		).Scan(&id); err != nil {
			return err
		}

		created = Series{
			ID:        id,
			TMDBID:    in.TMDBID,
			Title:     title,
			Year:      in.Year,
			Overview:  cleanOverview,
			PosterURL: safePoster,
			Monitored: monitored,
			Profile:   profile,
			TVDBID:    in.TVDBID,
			AniDBID:   in.AniDBID,
			Episodes:  []Episode{},
			CreatedAt: now,
		}

		absNum := 0
		for _, spec := range specs {
			for ep := 1; ep <= spec.EpisodeCount; ep++ {
				absNum++
				var epID int64
				if err := tx.QueryRowContext(
					ctx,
					"INSERT INTO episodes (title_id, season_number, episode_number, absolute_number, scene_season, scene_episode, status, created_at, updated_at) "+
						"VALUES (?, ?, ?, ?, ?, ?, 'missing', ?, ?) RETURNING id",
					id, spec.SeasonNumber, ep, absNum, spec.SeasonNumber, ep, now, now,
				).Scan(&epID); err != nil {
					return err
				}
				created.Episodes = append(created.Episodes, Episode{
					ID:             epID,
					TitleID:        id,
					SeasonNumber:   spec.SeasonNumber,
					EpisodeNumber:  ep,
					AbsoluteNumber: absNum,
					SceneSeason:    spec.SeasonNumber,
					SceneEpisode:   ep,
					Status:         "missing",
				})
			}
		}
		return nil
	})
	return created, err
}

// ImportSeriesBatch imports a slice of TV series in chunked SQLite transactions using prepared statements,
// avoiding thousands of per-series commits and per-episode RETURNING scans during large Sonarr migrations.
func (s *Service) ImportSeriesBatch(ctx context.Context, items []AddSeriesInput) (imported, skipped int, skipReasons []string, err error) {
	ids, skipped, skipReasons, err := s.ImportSeriesBatchIDs(ctx, items)
	return len(ids), skipped, skipReasons, err
}

// maxBatchEpisodes caps the known episodes stored per series in one batch import.
const maxBatchEpisodes = 5000

// ImportSeriesBatchIDs is ImportSeriesBatch that also returns the ids of the series it added.
func (s *Service) ImportSeriesBatchIDs(ctx context.Context, items []AddSeriesInput) (added []int64, skipped int, skipReasons []string, err error) {
	if len(items) == 0 {
		return nil, 0, nil, nil
	}
	const chunkSize = 100
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for start := 0; start < len(items); start += chunkSize {
		end := min(start+chunkSize, len(items))
		chunk := items[start:end]
		var chunkAdded []int64
		chunkSkipped := 0
		var chunkReasons []string
		txErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			epStmt, serr := tx.PrepareContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, absolute_number, scene_season, scene_episode, status, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, 'missing', ?, ?)")
			if serr != nil {
				return serr
			}
			defer epStmt.Close()
			knownStmt, serr := tx.PrepareContext(ctx,
				"INSERT OR IGNORE INTO episodes (title_id, season_number, episode_number, absolute_number, scene_season, scene_episode, name, air_date, status, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'missing', ?, ?)")
			if serr != nil {
				return serr
			}
			defer knownStmt.Close()

			for _, in := range chunk {
				title := db.NormalizeTitle(in.Title)
				if title == "" {
					chunkSkipped++
					if len(skipReasons)+len(chunkReasons) < 8 {
						chunkReasons = append(chunkReasons, "(untitled): title is required")
					}
					continue
				}
				var existingID int64
				if in.TMDBID > 0 {
					_ = tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = ?", in.TMDBID).Scan(&existingID)
				}
				if existingID == 0 && in.TVDBID > 0 {
					_ = tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tvdb_id = ?", in.TVDBID).Scan(&existingID)
				}
				if existingID == 0 {
					dupID, derr := findSameTitleYear(ctx, tx, "tv", title, in.Year, in.TMDBID)
					if derr != nil {
						return derr
					}
					existingID = dupID
				}
				if existingID > 0 {
					chunkSkipped++
					if len(skipReasons)+len(chunkReasons) < 8 {
						chunkReasons = append(chunkReasons, fmt.Sprintf("%s: series already in library (id=%d)", title, existingID))
					}
					continue
				}

				monInt := 1
				if in.Monitored != nil && !*in.Monitored {
					monInt = 0
				}
				safePoster := db.SafePosterURL(in.PosterURL)
				cleanOverview := db.SanitizeText(in.Overview, 2000)
				profile := strings.TrimSpace(in.Profile)
				if profile == "" {
					profile = "any"
				}

				var id int64
				if ierr := tx.QueryRowContext(
					ctx,
					"INSERT INTO titles (media_type, tmdb_id, tvdb_id, anidb_id, title, year, overview, poster_url, monitored, profile, created_at, updated_at) "+
						"VALUES ('tv', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
					nullInt(in.TMDBID), nullInt(in.TVDBID), nullInt(in.AniDBID), title, in.Year, cleanOverview, safePoster, monInt, profile, now, now,
				).Scan(&id); ierr != nil {
					chunkSkipped++
					if len(skipReasons)+len(chunkReasons) < 8 {
						chunkReasons = append(chunkReasons, fmt.Sprintf("%s: %v", title, ierr))
					}
					continue
				}

				if len(in.Episodes) > 0 {
					for i, e := range in.Episodes {
						if i >= maxBatchEpisodes {
							break
						}
						if e.Season < 0 || e.Episode <= 0 {
							continue
						}
						air := strings.TrimSpace(e.AirDate)
						if !ValidAirDate(air) {
							air = ""
						}
						if _, eerr := knownStmt.ExecContext(ctx, id, e.Season, e.Episode, max(e.Absolute, 0), e.Season, e.Episode,
							db.SanitizeText(e.Name, 200), air, now, now); eerr != nil {
							return eerr
						}
					}
					chunkAdded = append(chunkAdded, id)
					continue
				}
				specs := normalizeSeasonSpecs(in)
				absNum := 0
				for _, spec := range specs {
					for ep := 1; ep <= spec.EpisodeCount; ep++ {
						absNum++
						if _, eerr := epStmt.ExecContext(ctx, id, spec.SeasonNumber, ep, absNum, spec.SeasonNumber, ep, now, now); eerr != nil {
							return eerr
						}
					}
				}
				chunkAdded = append(chunkAdded, id)
			}
			return nil
		})
		if txErr != nil {
			return added, skipped, skipReasons, txErr
		}
		added = append(added, chunkAdded...)
		skipped += chunkSkipped
		skipReasons = append(skipReasons, chunkReasons...)
	}
	return added, skipped, skipReasons, nil
}

// ResolveEpisode maps either standard SxxExx OR anime absolute numbering to the same canonical episode ID.
func (s *Service) ResolveEpisode(ctx context.Context, titleID int64, season, episode, absolute int) (Episode, error) {
	var ep Episode
	var err error
	if absolute > 0 {
		err = s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT id, title_id, season_number, episode_number, absolute_number, anidb_episode, scene_season, scene_episode, name, air_date, status "+
				"FROM episodes WHERE title_id = ? AND absolute_number = ?",
			titleID, absolute,
		).Scan(&ep.ID, &ep.TitleID, &ep.SeasonNumber, &ep.EpisodeNumber, &ep.AbsoluteNumber, &ep.AniDBEpisode, &ep.SceneSeason, &ep.SceneEpisode, &ep.Name, &ep.AirDate, &ep.Status)
		if err == nil {
			return ep, nil
		}
	}
	err = s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT id, title_id, season_number, episode_number, absolute_number, anidb_episode, scene_season, scene_episode, name, air_date, status "+
			"FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season = ? AND scene_episode = ?))",
		titleID, season, episode, season, episode,
	).Scan(&ep.ID, &ep.TitleID, &ep.SeasonNumber, &ep.EpisodeNumber, &ep.AbsoluteNumber, &ep.AniDBEpisode, &ep.SceneSeason, &ep.SceneEpisode, &ep.Name, &ep.AirDate, &ep.Status)
	return ep, err
}

// UpdateProfile updates the quality profile assigned to a TV series.
func (s *Service) UpdateProfile(ctx context.Context, id int64, profile string) (Series, error) {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return Series{}, errors.New("profile is required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			"UPDATE titles SET profile = ?, updated_at = ? WHERE id = ? AND media_type = 'tv'",
			profile, now, id,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		return Series{}, err
	}
	return s.GetSeries(ctx, id)
}

func (s *Service) DeleteSeries(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := db.CleanupWatchViewerForDeletedTitleTx(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM titles WHERE id = ? AND media_type = 'tv'", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// UpdateEpisode edits an episode's display name and/or air_date, verifying titleID is a TV series.
func (s *Service) UpdateEpisode(ctx context.Context, titleID, epID int64, p EpisodePatch) (Episode, error) {
	if p.Name == nil && p.AirDate == nil {
		return Episode{}, ErrEmptyPatch
	}
	var cleanName string
	if p.Name != nil {
		cleanName = strings.TrimSpace(*p.Name)
		if len(cleanName) > 200 {
			return Episode{}, ErrInvalidName
		}
		for _, r := range cleanName {
			if r < 0x20 || r == 0x7f {
				return Episode{}, ErrInvalidName
			}
		}
	}
	var cleanAir string
	if p.AirDate != nil {
		cleanAir = strings.TrimSpace(*p.AirDate)
		if !ValidAirDate(cleanAir) {
			return Episode{}, ErrInvalidAirDate
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var updated Episode
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var cur Episode
		err := tx.QueryRowContext(
			ctx,
			"SELECT e.id, e.title_id, e.season_number, e.episode_number, e.absolute_number, e.anidb_episode, e.scene_season, e.scene_episode, e.name, e.air_date, e.status "+
				"FROM episodes e INNER JOIN titles t ON t.id = e.title_id "+
				"WHERE e.id = ? AND e.title_id = ? AND t.media_type = 'tv'",
			epID, titleID,
		).Scan(&cur.ID, &cur.TitleID, &cur.SeasonNumber, &cur.EpisodeNumber, &cur.AbsoluteNumber, &cur.AniDBEpisode, &cur.SceneSeason, &cur.SceneEpisode, &cur.Name, &cur.AirDate, &cur.Status)
		if err != nil {
			return err
		}
		if p.Name != nil {
			cur.Name = cleanName
		}
		if p.AirDate != nil {
			cur.AirDate = cleanAir
		}
		if _, err := tx.ExecContext(
			ctx,
			"UPDATE episodes SET name = ?, air_date = ?, meta_locked = 1, updated_at = ? WHERE id = ? AND title_id = ?",
			cur.Name, cur.AirDate, now, epID, titleID,
		); err != nil {
			return err
		}
		cur.MetaLocked = true
		updated = cur
		return nil
	})
	return updated, err
}

func nullInt(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}

// findSameTitleYear returns the id of an existing title of the given media type whose name matches
// title case-insensitively (full Unicode folding via strings.EqualFold, since SQLite's NOCASE/LOWER
// only fold ASCII) and whose year matches. Rows that carry a TMDB id are only considered when the
// incoming add has no TMDB id of its own.
func findSameTitleYear(ctx context.Context, tx *sql.Tx, mediaType, title string, year int, tmdbID int64) (int64, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, title FROM titles WHERE media_type = ? AND year = ? "+
			"AND (? = 0 OR tmdb_id IS NULL OR tmdb_id = 0) ORDER BY id",
		mediaType, year, tmdbID,
	)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	normTitle := db.NormalizeTitle(title)
	for rows.Next() {
		var id int64
		var existing string
		if err := rows.Scan(&id, &existing); err != nil {
			return 0, err
		}
		if strings.EqualFold(db.NormalizeTitle(existing), normTitle) {
			return id, nil
		}
	}
	return 0, rows.Err()
}
