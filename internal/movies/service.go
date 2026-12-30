package movies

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

type Slot struct {
	ID              int64  `json:"id"`
	TitleID         int64  `json:"title_id"`
	Label           string `json:"label"`
	Profile         string `json:"profile"`
	Edition         string `json:"edition"`
	Status          string `json:"status"`
	FilePath        string `json:"file_path"`
	RootID          string `json:"root_id,omitempty"`
	FileSizeBytes   int64  `json:"file_size_bytes"`
	MeasuredQuality string `json:"measured_quality"`
}

// MaxSlotsPerMovie caps the number of version slots allowed on a single movie.
const MaxSlotsPerMovie = 20

var (
	ErrLastSlot           = errors.New("cannot delete the last slot of a movie; delete the movie instead")
	ErrDuplicateSlotLabel = errors.New("slot label already exists for this movie")
	ErrSlotBusy           = errors.New("cannot delete slot while a download is in progress")
)

// ErrDuplicateMovie is returned by AddMovie when the movie is already in the library, either by TMDB ID
// or (when either side has no TMDB ID) by case-insensitive title + year. Retried adds (AI tools, double
// clicks, request approvals for owned titles) therefore never create a second copy.
type ErrDuplicateMovie struct {
	ExistingID int64
}

func (e *ErrDuplicateMovie) Error() string {
	return fmt.Sprintf("movie already in library (id=%d)", e.ExistingID)
}

type Movie struct {
	ID        int64  `json:"id"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	Overview  string `json:"overview"`
	PosterURL string `json:"poster_url"`
	Monitored bool   `json:"monitored"`
	Pinned    bool   `json:"pinned"`
	PinnedAt  string `json:"pinned_at,omitempty"`
	Slots     []Slot `json:"slots"`
	CreatedAt string `json:"created_at"`
}

type SlotInput struct {
	Label   string `json:"label"`
	Profile string `json:"profile"`
	Edition string `json:"edition"`
}

type SlotPatch struct {
	Label   *string `json:"label"`
	Profile *string `json:"profile"`
	Edition *string `json:"edition"`
}

type AddMovieInput struct {
	TMDBID    int64       `json:"tmdb_id"`
	Title     string      `json:"title"`
	Year      int         `json:"year"`
	Overview  string      `json:"overview"`
	PosterURL string      `json:"poster_url"`
	Monitored *bool       `json:"monitored,omitempty"`
	Slots     []SlotInput `json:"slots"`
}

type NetworkLedgerEntry struct {
	Host            string `json:"host"`
	Purpose         string `json:"purpose"`
	RequestCount    int64  `json:"request_count"`
	LastContactedAt string `json:"last_contacted_at"`
}

type Service struct {
	db      *db.Manager
	syncing sync.Map // movieID -> struct{}
}

func NewService(dbm *db.Manager) *Service {
	return &Service{db: dbm}
}

// ListOptions narrows a movie listing. The zero value lists every movie, newest first.
type ListOptions struct {
	// BeforeID keeps only movies with a smaller id; pass the last id of the previous page to continue
	// a newest-first walk without skipping or repeating rows when the library changes in between.
	BeforeID int64
	// Limit caps the number of movies returned (0 = no cap); Offset skips that many first.
	Limit  int
	Offset int
	// Search keeps movies whose title contains the text, ignoring case.
	Search string
	// OmitOverview leaves the synopsis out, for grids that never show it.
	OmitOverview bool
}

func (o ListOptions) where() (string, []any) {
	clause, args := "media_type = 'movie'", []any{}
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

func (s *Service) ListMovies(ctx context.Context) ([]Movie, error) {
	return s.ListMoviesPage(ctx, ListOptions{})
}

// CountMovies returns how many movies match opts, ignoring its paging fields.
func (s *Service) CountMovies(ctx context.Context, opts ListOptions) (int, error) {
	opts.BeforeID = 0
	where, args := opts.where()
	var n int
	err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+opts.from()+" WHERE "+where, args...).Scan(&n)
	return n, err
}

// sparsePageMaxIDs is the largest page whose slots are looked up by a list of title ids.
const sparsePageMaxIDs = 500

// ListMoviesPage returns the movies selected by opts, newest first, each with its slots. It runs two
// statements whatever the page size.
func (s *Service) ListMoviesPage(ctx context.Context, opts ListOptions) ([]Movie, error) {
	overview := "overview"
	if opts.OmitOverview {
		overview = "''"
	}
	where, args := opts.where()
	query := "SELECT id, COALESCE(tmdb_id, 0), title, year, " + overview + ", poster_url, monitored, pinned, pinned_at, created_at " +
		"FROM " + opts.from() + " WHERE " + where + " ORDER BY id DESC"
	if opts.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, opts.Limit, max(opts.Offset, 0))
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}

	list := []Movie{}
	idxByID := map[int64]int{}
	for rows.Next() {
		var m Movie
		var mon, pin int
		if err := rows.Scan(&m.ID, &m.TMDBID, &m.Title, &m.Year, &m.Overview, &m.PosterURL, &mon, &pin, &m.PinnedAt, &m.CreatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		m.Monitored = mon != 0
		m.Pinned = pin != 0
		m.Slots = []Slot{}
		idxByID[m.ID] = len(list)
		list = append(list, m)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(list) == 0 {
		return list, nil
	}

	// The page is newest first, so its ids span [last, first]; slots of other titles inside that span
	// (TV titles, filtered-out movies) are dropped by the idxByID lookup. A search can match a few
	// titles spread over the whole library, so a sparse page asks for its own ids instead.
	slotFilter, slotArgs := "s.title_id BETWEEN ? AND ?", []any{list[len(list)-1].ID, list[0].ID}
	if span := list[0].ID - list[len(list)-1].ID + 1; len(list) <= sparsePageMaxIDs && span > int64(4*len(list)) {
		slotFilter = "s.title_id IN (?" + strings.Repeat(",?", len(list)-1) + ")"
		slotArgs = make([]any, len(list))
		for i := range list {
			slotArgs[i] = list[i].ID
		}
	}
	sRows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT s.id, s.title_id, s.label, s.profile, s.edition, s.status, s.file_path, "+
			"COALESCE(NULLIF(s.root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = s.title_id), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), ''), "+
			"s.file_size_bytes, s.measured_quality "+
			"FROM slots s INNER JOIN titles t ON t.id = s.title_id "+
			"WHERE t.media_type = 'movie' AND "+slotFilter+" ORDER BY s.id ASC",
		slotArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer sRows.Close()

	for sRows.Next() {
		var sl Slot
		if err := sRows.Scan(&sl.ID, &sl.TitleID, &sl.Label, &sl.Profile, &sl.Edition, &sl.Status, &sl.FilePath, &sl.RootID, &sl.FileSizeBytes, &sl.MeasuredQuality); err != nil {
			return nil, err
		}
		if idx, ok := idxByID[sl.TitleID]; ok {
			list[idx].Slots = append(list[idx].Slots, sl)
		}
	}
	return list, sRows.Err()
}

func (s *Service) GetMovie(ctx context.Context, id int64) (Movie, error) {
	var m Movie
	var mon, pin int
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT id, COALESCE(tmdb_id, 0), title, year, overview, poster_url, monitored, pinned, pinned_at, created_at "+
			"FROM titles WHERE id = ? AND media_type = 'movie'",
		id,
	).Scan(&m.ID, &m.TMDBID, &m.Title, &m.Year, &m.Overview, &m.PosterURL, &mon, &pin, &m.PinnedAt, &m.CreatedAt)
	if err != nil {
		return Movie{}, err
	}
	m.Monitored = mon != 0
	m.Pinned = pin != 0
	m.Slots = []Slot{}

	sRows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, title_id, label, profile, edition, status, file_path, "+
			"COALESCE(NULLIF(root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = slots.title_id), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), ''), "+
			"file_size_bytes, measured_quality "+
			"FROM slots WHERE title_id = ? ORDER BY id ASC",
		id,
	)
	if err != nil {
		return Movie{}, err
	}
	defer sRows.Close()
	for sRows.Next() {
		var sl Slot
		if err := sRows.Scan(&sl.ID, &sl.TitleID, &sl.Label, &sl.Profile, &sl.Edition, &sl.Status, &sl.FilePath, &sl.RootID, &sl.FileSizeBytes, &sl.MeasuredQuality); err != nil {
			return Movie{}, err
		}
		m.Slots = append(m.Slots, sl)
	}
	return m, sRows.Err()
}

func (s *Service) AddMovie(ctx context.Context, in AddMovieInput) (Movie, error) {
	title := db.NormalizeTitle(in.Title)
	if title == "" {
		return Movie{}, errors.New("title is required")
	}
	slots := in.Slots
	if len(slots) == 0 {
		slots = []SlotInput{{Label: "Best Available", Profile: "any", Edition: "Standard"}}
	}
	if len(slots) > MaxSlotsPerMovie {
		return Movie{}, fmt.Errorf("at most %d slots are allowed per movie", MaxSlotsPerMovie)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	safePoster := db.SafePosterURL(in.PosterURL)
	cleanOverview := db.SanitizeText(in.Overview, 2000)

	var created Movie
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Duplicate guard runs inside the serialized write transaction so concurrent adds cannot race past it.
		var existingID int64
		if in.TMDBID > 0 {
			if err := tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'movie' AND tmdb_id = ?", in.TMDBID).Scan(&existingID); err == nil && existingID > 0 {
				return &ErrDuplicateMovie{ExistingID: existingID}
			}
		}
		if dupID, err := findSameTitleYear(ctx, tx, "movie", title, in.Year, in.TMDBID); err != nil {
			return err
		} else if dupID > 0 {
			return &ErrDuplicateMovie{ExistingID: dupID}
		}

		var tmdbVal any
		if in.TMDBID > 0 {
			tmdbVal = in.TMDBID
		}
		monitored := true
		if in.Monitored != nil {
			monitored = *in.Monitored
		}
		monInt := 0
		if monitored {
			monInt = 1
		}
		var id int64
		if err := tx.QueryRowContext(
			ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, monitored, created_at, updated_at) "+
				"VALUES ('movie', ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			tmdbVal, title, in.Year, cleanOverview, safePoster, monInt, now, now,
		).Scan(&id); err != nil {
			return err
		}

		created = Movie{
			ID:        id,
			TMDBID:    in.TMDBID,
			Title:     title,
			Year:      in.Year,
			Overview:  cleanOverview,
			PosterURL: safePoster,
			Monitored: monitored,
			Slots:     []Slot{},
			CreatedAt: now,
		}

		for _, sl := range slots {
			label := db.SanitizeText(sl.Label, 120)
			if label == "" {
				label = "Default"
			}
			profile := db.SanitizeText(sl.Profile, 80)
			if profile == "" {
				profile = "any"
			}
			edition := db.SanitizeText(sl.Edition, 80)
			if edition == "" {
				edition = "Standard"
			}
			var slotID int64
			if err := tx.QueryRowContext(
				ctx,
				"INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, 'missing', ?, ?) RETURNING id",
				id, label, profile, edition, now, now,
			).Scan(&slotID); err != nil {
				if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
					return ErrDuplicateSlotLabel
				}
				return err
			}
			created.Slots = append(created.Slots, Slot{
				ID:      slotID,
				TitleID: id,
				Label:   label,
				Profile: profile,
				Edition: edition,
				Status:  "missing",
			})
		}
		return nil
	})
	return created, err
}

// ImportMoviesBatch imports a slice of movies in chunked SQLite transactions using prepared statements,
// avoiding thousands of per-movie commits during large Radarr migrations (e.g. 6,000+ movies).
func (s *Service) ImportMoviesBatch(ctx context.Context, items []AddMovieInput) (imported, skipped int, skipReasons []string, err error) {
	ids, skipped, skipReasons, err := s.ImportMoviesBatchIDs(ctx, items)
	return len(ids), skipped, skipReasons, err
}

// ImportMoviesBatchIDs is ImportMoviesBatch that also returns the ids of the titles it added.
func (s *Service) ImportMoviesBatchIDs(ctx context.Context, items []AddMovieInput) (added []int64, skipped int, skipReasons []string, err error) {
	if len(items) == 0 {
		return nil, 0, nil, nil
	}
	const chunkSize = 200
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for start := 0; start < len(items); start += chunkSize {
		end := min(start+chunkSize, len(items))
		chunk := items[start:end]
		var chunkAdded []int64
		chunkSkipped := 0
		var chunkReasons []string
		txErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			slotStmt, serr := tx.PrepareContext(ctx,
				"INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (?, ?, ?, ?, 'missing', ?, ?)")
			if serr != nil {
				return serr
			}
			defer slotStmt.Close()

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
					_ = tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'movie' AND tmdb_id = ?", in.TMDBID).Scan(&existingID)
				}
				if existingID == 0 {
					dupID, derr := findSameTitleYear(ctx, tx, "movie", title, in.Year, in.TMDBID)
					if derr != nil {
						return derr
					}
					existingID = dupID
				}
				if existingID > 0 {
					chunkSkipped++
					if len(skipReasons)+len(chunkReasons) < 8 {
						chunkReasons = append(chunkReasons, fmt.Sprintf("%s: movie already in library (id=%d)", title, existingID))
					}
					continue
				}

				var tmdbVal any
				if in.TMDBID > 0 {
					tmdbVal = in.TMDBID
				}
				monInt := 1
				if in.Monitored != nil && !*in.Monitored {
					monInt = 0
				}
				safePoster := db.SafePosterURL(in.PosterURL)
				cleanOverview := db.SanitizeText(in.Overview, 2000)

				var id int64
				if ierr := tx.QueryRowContext(
					ctx,
					"INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, monitored, created_at, updated_at) "+
						"VALUES ('movie', ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
					tmdbVal, title, in.Year, cleanOverview, safePoster, monInt, now, now,
				).Scan(&id); ierr != nil {
					chunkSkipped++
					if len(skipReasons)+len(chunkReasons) < 8 {
						chunkReasons = append(chunkReasons, fmt.Sprintf("%s: %v", title, ierr))
					}
					continue
				}

				slots := in.Slots
				if len(slots) == 0 {
					slots = []SlotInput{{Label: "Best Available", Profile: "any", Edition: "Standard"}}
				}
				for _, sl := range slots {
					label := db.SanitizeText(sl.Label, 120)
					if label == "" {
						label = "Default"
					}
					profile := db.SanitizeText(sl.Profile, 80)
					if profile == "" {
						profile = "any"
					}
					edition := db.SanitizeText(sl.Edition, 80)
					if edition == "" {
						edition = "Standard"
					}
					if _, eerr := slotStmt.ExecContext(ctx, id, label, profile, edition, now, now); eerr != nil {
						return eerr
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

func (s *Service) AddSlot(ctx context.Context, titleID int64, in SlotInput) (Slot, error) {
	label := db.SanitizeText(in.Label, 120)
	if label == "" {
		return Slot{}, errors.New("slot label is required")
	}
	profile := db.SanitizeText(in.Profile, 80)
	if profile == "" {
		profile = "any"
	}
	edition := db.SanitizeText(in.Edition, 80)
	if edition == "" {
		edition = "Standard"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var out Slot
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE id = ? AND media_type = 'movie'", titleID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return sql.ErrNoRows
		}
		var slotCount int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE title_id = ?", titleID).Scan(&slotCount); err != nil {
			return err
		}
		if slotCount >= MaxSlotsPerMovie {
			return fmt.Errorf("at most %d slots are allowed per movie", MaxSlotsPerMovie)
		}
		var id int64
		if err := tx.QueryRowContext(
			ctx,
			"INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, 'missing', ?, ?) RETURNING id",
			titleID, label, profile, edition, now, now,
		).Scan(&id); err != nil {
			if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
				return ErrDuplicateSlotLabel
			}
			return err
		}
		out = Slot{
			ID:      id,
			TitleID: titleID,
			Label:   label,
			Profile: profile,
			Edition: edition,
			Status:  "missing",
		}
		return nil
	})
	return out, err
}

// UpdateSlot updates mutable metadata (label, profile, edition) on an existing movie slot
// without disturbing its file path, size, measured quality, or availability status.
func (s *Service) UpdateSlot(ctx context.Context, movieID, slotID int64, patch SlotPatch) (Slot, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var out Slot
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(
			ctx,
			"SELECT s.id, s.title_id, s.label, s.profile, s.edition, s.status, s.file_path, "+
				"COALESCE(NULLIF(s.root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = s.title_id), (SELECT lr.id FROM library_roots lr WHERE lr.is_main = 1 LIMIT 1), ''), "+
				"s.file_size_bytes, s.measured_quality "+
				"FROM slots s INNER JOIN titles t ON t.id = s.title_id "+
				"WHERE s.id = ? AND s.title_id = ? AND t.media_type = 'movie'",
			slotID, movieID,
		).Scan(&out.ID, &out.TitleID, &out.Label, &out.Profile, &out.Edition, &out.Status, &out.FilePath, &out.RootID, &out.FileSizeBytes, &out.MeasuredQuality); err != nil {
			return err
		}
		if patch.Label != nil {
			lbl := db.SanitizeText(*patch.Label, 120)
			if lbl == "" {
				return errors.New("slot label is required")
			}
			out.Label = lbl
		}
		if patch.Profile != nil {
			prof := db.SanitizeText(*patch.Profile, 80)
			if prof == "" {
				return errors.New("slot profile is required")
			}
			out.Profile = prof
		}
		if patch.Edition != nil {
			ed := db.SanitizeText(*patch.Edition, 80)
			if ed == "" {
				ed = "Standard"
			}
			out.Edition = ed
		}
		if _, err := tx.ExecContext(
			ctx,
			"UPDATE slots SET label = ?, profile = ?, edition = ?, updated_at = ? WHERE id = ? AND title_id = ?",
			out.Label, out.Profile, out.Edition, now, slotID, movieID,
		); err != nil {
			if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
				return ErrDuplicateSlotLabel
			}
			return err
		}
		return nil
	})
	return out, err
}

// DeleteSlot deletes a movie slot while guaranteeing at least one slot remains. It never unlinks files on disk.
func (s *Service) DeleteSlot(ctx context.Context, movieID, slotID int64) (string, error) {
	var fileKept string
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM slots s INNER JOIN titles t ON t.id = s.title_id WHERE s.title_id = ? AND t.media_type = 'movie'",
			movieID,
		).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		var fp string
		if err := tx.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE id = ? AND title_id = ?", slotID, movieID).Scan(&fp); err != nil {
			return err
		}
		if count <= 1 {
			return ErrLastSlot
		}
		var activeDL int
		if err := tx.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM downloads WHERE slot_id = ? AND state IN ('pending_dispatch','dispatch_unknown','queued','grabbed','downloading','completed','stable','unpacking','unpacked','importing')",
			slotID,
		).Scan(&activeDL); err != nil {
			return err
		}
		if activeDL > 0 {
			return ErrSlotBusy
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE id = ? AND title_id = ?", slotID, movieID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		fileKept = fp
		return nil
	})
	return fileKept, err
}

// SetMonitored toggles the monitored flag on a movie or TV series title, returning its media_type.
func (s *Service) SetMonitored(ctx context.Context, titleID int64, monitored bool) (string, error) {
	val := 0
	if monitored {
		val = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var mediaType string
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT media_type FROM titles WHERE id = ? AND media_type IN ('movie','tv')", titleID).Scan(&mediaType); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE titles SET monitored = ?, updated_at = ? WHERE id = ?", val, now, titleID)
		return err
	})
	return mediaType, err
}

func (s *Service) DeleteMovie(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := db.CleanupWatchViewerForDeletedTitleTx(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM titles WHERE id = ? AND media_type = 'movie'", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) RecordOutboundHost(ctx context.Context, host, purpose string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			"INSERT INTO network_ledger (host, purpose, request_count, last_contacted_at) VALUES (?, ?, 1, ?) "+
				"ON CONFLICT(host) DO UPDATE SET request_count = request_count + 1, last_contacted_at = excluded.last_contacted_at",
			host, purpose, now,
		)
		return err
	})
}

func (s *Service) ListNetworkLedger(ctx context.Context) ([]NetworkLedgerEntry, error) {
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT host, purpose, request_count, last_contacted_at FROM network_ledger ORDER BY last_contacted_at DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []NetworkLedgerEntry{}
	for rows.Next() {
		var e NetworkLedgerEntry
		if err := rows.Scan(&e.Host, &e.Purpose, &e.RequestCount, &e.LastContactedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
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
