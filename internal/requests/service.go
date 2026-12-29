package requests

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type MediaRequest struct {
	ID          int64           `json:"id"`
	RequestedBy string          `json:"requested_by"`
	MediaType   string          `json:"media_type"` // movie | tv
	TMDBID      int64           `json:"tmdb_id"`
	Title       string          `json:"title"`
	Year        int             `json:"year"`
	Status      string          `json:"status"` // pending | approved | denied | fulfilled
	Notes       string          `json:"notes"`
	Targets     []RequestTarget `json:"targets,omitempty"`
	CreatedAt   string          `json:"created_at"`
}

type CreateInput struct {
	MediaType   string          `json:"media_type"`
	TMDBID      int64           `json:"tmdb_id"`
	Title       string          `json:"title"`
	Year        int             `json:"year"`
	Notes       string          `json:"notes"`
	Targets     []RequestTarget `json:"targets,omitempty"`
	UserID      int64           `json:"-"` // stamped atomically inside Create transaction
	WeeklyQuota int             `json:"-"` // enforced atomically inside Create transaction when > 0
	QuotaPeriod string          `json:"-"` // "daily" (rolling 24h) or "weekly" (rolling 7d, default)
}

type Service struct {
	db                     *db.Manager
	movies                 *movies.Service
	tv                     *tv.Service
	OnTVAdded              func(seriesID int64)
	OnApprovedAdd          func(mediaType string, titleID int64, newlyAdded bool)
	OnApprovedAddWithScope func(mediaType string, titleID int64, newlyAdded bool, targets []RequestTarget)
	LookupTitle            func(ctx context.Context, mediaType string, tmdbID int64) (title string, year int, ok bool, err error)

	approving sync.Map // ids of requests whose title is being added right now
}

func NewService(dbm *db.Manager, movieSvc *movies.Service, tvSvc *tv.Service) *Service {
	return &Service{db: dbm, movies: movieSvc, tv: tvSvc}
}

// maxListedPending keeps one page of the owner's list to a sane size; answering requests brings up the rest.
const maxListedPending = 2000

// List returns the waiting requests and the newest 100 others, newest first.
func (s *Service) List(ctx context.Context) ([]MediaRequest, error) {
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at FROM requests "+
			"WHERE id IN (SELECT id FROM requests WHERE status = 'pending' ORDER BY id DESC LIMIT ?) "+
			"OR id IN (SELECT id FROM requests WHERE status != 'pending' ORDER BY id DESC LIMIT 100) ORDER BY id DESC",
		maxListedPending,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []MediaRequest{}
	ids := make([]int64, 0, 32)
	for rows.Next() {
		var r MediaRequest
		if err := rows.Scan(&r.ID, &r.RequestedBy, &r.MediaType, &r.TMDBID, &r.Title, &r.Year, &r.Status, &r.Notes, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
		ids = append(ids, r.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if byID, terr := loadTargetsForIDs(ctx, s.db.ReadMain(), ids); terr == nil {
		for i := range out {
			if tgts := byID[out[i].ID]; len(tgts) > 0 {
				out[i].Targets = tgts
			}
		}
	}
	return out, nil
}

func (s *Service) ListForUser(ctx context.Context, userID int64, username string) ([]MediaRequest, error) {
	if userID <= 0 {
		return []MediaRequest{}, nil
	}
	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at FROM requests WHERE user_id = ? OR (user_id = 0 AND requested_by = ?) ORDER BY id DESC LIMIT 100",
		userID, username,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []MediaRequest{}
	ids := make([]int64, 0, 32)
	for rows.Next() {
		var r MediaRequest
		if err := rows.Scan(&r.ID, &r.RequestedBy, &r.MediaType, &r.TMDBID, &r.Title, &r.Year, &r.Status, &r.Notes, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
		ids = append(ids, r.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if byID, terr := loadTargetsForIDs(ctx, s.db.ReadMain(), ids); terr == nil {
		for i := range out {
			if tgts := byID[out[i].ID]; len(tgts) > 0 {
				out[i].Targets = tgts
			}
		}
	}
	return out, nil
}

const (
	maxTitleRunes = 300
	maxNotesRunes = 2000
)

// reqTimeFormat uses fixed-width UTC nanoseconds so SQLite TEXT >= comparisons are exact.
const reqTimeFormat = "2006-01-02T15:04:05.000000000Z"

// MaxPendingPerAccount bounds the pending requests one account may hold when
// it has no weekly quota, so an unlimited account cannot grow the table forever.
const MaxPendingPerAccount = 200

func (s *Service) Create(ctx context.Context, username string, in CreateInput) (MediaRequest, error) {
	if in.TMDBID < 0 {
		return MediaRequest{}, errors.New("tmdb_id cannot be negative")
	}
	title := db.NormalizeTitle(in.Title)
	if title == "" {
		return MediaRequest{}, errors.New("title is required")
	}
	for _, r := range title {
		if r < 0x20 || r == 0x7f {
			return MediaRequest{}, errors.New("title must not contain control characters")
		}
	}
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return MediaRequest{}, ErrTitleTooLong
	}
	notes := strings.TrimSpace(in.Notes)
	for _, r := range notes {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f {
			return MediaRequest{}, errors.New("notes must not contain control characters")
		}
	}
	if utf8.RuneCountInString(notes) > maxNotesRunes {
		return MediaRequest{}, ErrNotesTooLong
	}
	mt := strings.ToLower(strings.TrimSpace(in.MediaType))
	if mt != "tv" {
		mt = "movie"
	}
	targets, terr := NormalizeTargets(mt, in.Targets)
	if terr != nil {
		return MediaRequest{}, terr
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(reqTimeFormat)
	opts, optsErr := s.Options(ctx)
	autoAdds := optsErr == nil && opts.AutoAddOnApprove

	var id int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// A TV request that names seasons or episodes may extend a series that is already there.
		if in.TMDBID > 0 && (mt != "tv" || len(targets) == 0) {
			var have int
			lerr := tx.QueryRowContext(ctx,
				"SELECT 1 FROM titles WHERE media_type = ? AND tmdb_id = ? LIMIT 1", mt, in.TMDBID,
			).Scan(&have)
			if lerr == nil {
				return ErrAlreadyInLibrary
			}
			if !errors.Is(lerr, sql.ErrNoRows) {
				return lerr
			}
		}
		if in.TMDBID <= 0 && (mt != "tv" || len(targets) == 0) {
			have, lerr := titleInLibrary(ctx, tx, mt, 0, title, in.Year)
			if lerr != nil {
				return lerr
			}
			if have {
				return ErrAlreadyInLibrary
			}
		}
		if in.TMDBID > 0 {
			rows, err := tx.QueryContext(
				ctx,
				"SELECT id, status FROM requests WHERE media_type = ? AND tmdb_id = ? AND status IN ('pending', 'approved')",
				mt, in.TMDBID,
			)
			if err != nil {
				return err
			}
			var openIDs, approvedIDs []int64
			for rows.Next() {
				var oid int64
				var st string
				if serr := rows.Scan(&oid, &st); serr != nil {
					_ = rows.Close()
					return serr
				}
				if st == "approved" {
					approvedIDs = append(approvedIDs, oid)
				} else {
					openIDs = append(openIDs, oid)
				}
			}
			rErr := rows.Err()
			_ = rows.Close()
			if rErr != nil {
				return rErr
			}
			if len(approvedIDs) > 0 {
				// When approving adds the title, an approved request without one was deleted from the library.
				blocks := !autoAdds
				for _, oid := range approvedIDs {
					blocks = blocks || s.isApproving(oid)
				}
				if !blocks {
					if blocks, err = titleInLibrary(ctx, tx, mt, in.TMDBID, title, in.Year); err != nil {
						return err
					}
				}
				if blocks {
					openIDs = append(openIDs, approvedIDs...)
				}
			}
			if len(openIDs) > 0 {
				if mt != "tv" || len(targets) == 0 {
					return ErrDuplicateRequest
				}
				existingTargets, lerr := loadTargetsForIDs(ctx, tx, openIDs)
				if lerr != nil {
					return lerr
				}
				for _, oid := range openIDs {
					if TargetsOverlap(existingTargets[oid], targets) {
						return ErrDuplicateRequest
					}
				}
			}
		} else {
			// Also block duplicate open manual/MCP requests when tmdb_id is omitted, using Unicode NFC folding.
			rows, err := tx.QueryContext(
				ctx,
				"SELECT title FROM requests WHERE media_type = ? AND tmdb_id = 0 AND year = ? AND status IN ('pending', 'approved')",
				mt, in.Year,
			)
			if err != nil {
				return err
			}
			dup := false
			for rows.Next() {
				var existing string
				if sErr := rows.Scan(&existing); sErr != nil {
					_ = rows.Close()
					return sErr
				}
				if strings.EqualFold(db.NormalizeTitle(existing), title) {
					dup = true
					break
				}
			}
			rErr := rows.Err()
			_ = rows.Close()
			if rErr != nil {
				return rErr
			}
			if dup {
				return ErrDuplicateRequest
			}
		}
		if in.WeeklyQuota > 0 {
			sinceTime := nowTime.AddDate(0, 0, -7)
			if strings.EqualFold(strings.TrimSpace(in.QuotaPeriod), "daily") {
				sinceTime = nowTime.Add(-24 * time.Hour)
			}
			since := sinceTime.Format(reqTimeFormat)
			var used int
			var qErr error
			if in.UserID > 0 {
				qErr = tx.QueryRowContext(
					ctx,
					"SELECT COUNT(*) FROM requests WHERE (user_id = ? OR (user_id = 0 AND requested_by = ?)) AND status != 'denied' AND created_at >= ?",
					in.UserID, username, since,
				).Scan(&used)
			} else {
				qErr = tx.QueryRowContext(
					ctx,
					"SELECT COUNT(*) FROM requests WHERE user_id = 0 AND requested_by = ? AND status != 'denied' AND created_at >= ?",
					username, since,
				).Scan(&used)
			}
			if qErr != nil {
				return qErr
			}
			if used >= in.WeeklyQuota {
				return ErrQuotaExceeded
			}
		} else {
			var pending int
			var pErr error
			if in.UserID > 0 {
				pErr = tx.QueryRowContext(
					ctx,
					"SELECT COUNT(*) FROM requests WHERE (user_id = ? OR (user_id = 0 AND requested_by = ?)) AND status = 'pending'",
					in.UserID, username,
				).Scan(&pending)
			} else {
				pErr = tx.QueryRowContext(
					ctx,
					"SELECT COUNT(*) FROM requests WHERE user_id = 0 AND requested_by = ? AND status = 'pending'",
					username,
				).Scan(&pending)
			}
			if pErr != nil {
				return pErr
			}
			if pending >= MaxPendingPerAccount {
				return ErrTooManyPending
			}
		}
		if err := tx.QueryRowContext(
			ctx,
			"INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?) RETURNING id",
			in.UserID, username, mt, in.TMDBID, title, in.Year, notes, now, now,
		).Scan(&id); err != nil {
			return err
		}
		for _, tgt := range targets {
			if _, err := tx.ExecContext(
				ctx,
				"INSERT OR IGNORE INTO request_targets (request_id, scope, season_number, episode_number) VALUES (?, ?, ?, ?)",
				id, tgt.Scope, tgt.SeasonNumber, tgt.EpisodeNumber,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return MediaRequest{}, err
	}
	return MediaRequest{
		ID:          id,
		RequestedBy: username,
		MediaType:   mt,
		TMDBID:      in.TMDBID,
		Title:       title,
		Year:        in.Year,
		Status:      "pending",
		Notes:       notes,
		Targets:     targets,
		CreatedAt:   now,
	}, nil
}

// Approve loads persisted household request options and approves a pending request.
func (s *Service) Approve(ctx context.Context, id int64) (MediaRequest, error) {
	opts, err := s.Options(ctx)
	if err != nil {
		return MediaRequest{}, err
	}
	return s.ApproveWith(ctx, id, opts)
}

func (s *Service) notPendingOrMissing(ctx context.Context, id int64) error {
	var st string
	err := s.db.ReadMain().QueryRowContext(ctx, "SELECT status FROM requests WHERE id = ?", id).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return ErrNotPending
}

func (s *Service) isApproving(id int64) bool {
	_, busy := s.approving.Load(id)
	return busy
}

// titleInLibrary reports whether the title a request asks for has a library entry.
func titleInLibrary(ctx context.Context, tx *sql.Tx, mediaType string, tmdbID int64, title string, year int) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM titles WHERE media_type = ? AND tmdb_id = ? AND tmdb_id > 0) "+
			"OR EXISTS (SELECT 1 FROM titles WHERE media_type = ? AND (? <= 0 OR COALESCE(tmdb_id, 0) = 0) AND lower(title) = lower(?) AND (year = ? OR (? = 0 AND ? <= 0)))",
		mediaType, tmdbID, mediaType, tmdbID, title, year, year, tmdbID,
	).Scan(&found)
	return found, err
}

func (s *Service) notifyApprovedAdd(mediaType string, titleID int64, newlyAdded bool, targets []RequestTarget) {
	if s.OnApprovedAddWithScope != nil {
		s.OnApprovedAddWithScope(mediaType, titleID, newlyAdded, targets)
	} else if s.OnApprovedAdd != nil {
		s.OnApprovedAdd(mediaType, titleID, newlyAdded)
	}
}

// wholeSeriesRequest reports whether a request asks for the whole series, not chosen seasons or episodes.
func wholeSeriesRequest(targets []RequestTarget) bool {
	for _, t := range targets {
		if t.Scope == "" || t.Scope == "title" {
			return true
		}
	}
	return len(targets) == 0
}

// monitorWholeSeries turns back on the episodes an earlier season or episode request left out.
func monitorWholeSeries(ctx context.Context, dbm *db.Manager, seriesID int64) error {
	return dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 1 WHERE title_id = ? AND monitored = 0", seriesID)
		return err
	})
}

// resumeSeries switches a switched-off series back on with every episode off, so that only what the
// approved request asks for is searched. A series that is on is left as it is.
func resumeSeries(ctx context.Context, dbm *db.Manager, seriesID int64) error {
	return dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE titles SET monitored = 1 WHERE id = ? AND media_type = 'tv' AND monitored = 0", seriesID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE title_id = ?", seriesID)
		return err
	})
}

// libraryYear returns the year of the library entry with this title, or 0 when there is none.
func (s *Service) libraryYear(ctx context.Context, mediaType, title string) (int, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT title, year FROM titles WHERE media_type = ? ORDER BY id", mediaType)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	want := db.NormalizeTitle(title)
	for rows.Next() {
		var have string
		var year int
		if err := rows.Scan(&have, &year); err != nil {
			return 0, err
		}
		if strings.EqualFold(db.NormalizeTitle(have), want) {
			return year, nil
		}
	}
	return 0, rows.Err()
}

func (s *Service) autoAdd(ctx context.Context, r MediaRequest, opts Options) error {
	if r.TMDBID <= 0 && r.Year <= 0 {
		// The library compares title and year, so without the year it would add a second copy.
		year, err := s.libraryYear(ctx, r.MediaType, r.Title)
		if err != nil {
			return err
		}
		r.Year = year
	}
	if r.MediaType == "tv" {
		tvProfile := ""
		if strings.TrimSpace(opts.OverrideProfile) != "" {
			prof, perr := decision.ResolveOrStrict(ctx, s.db, opts.OverrideProfile, "1080p-direct")
			if perr != nil {
				return perr
			}
			tvProfile = prof.ID
		}
		createdTV, addErr := s.tv.AddSeries(ctx, tv.AddSeriesInput{
			TMDBID:         r.TMDBID,
			Title:          r.Title,
			Year:           r.Year,
			Profile:        tvProfile,
			InitialSeasons: 1,
			EpsPerSeason:   10,
		})
		if addErr != nil {
			var dup *tv.ErrDuplicateSeries
			if errors.As(addErr, &dup) {
				if dup.ExistingID > 0 {
					merr := resumeSeries(ctx, s.db, dup.ExistingID)
					if merr == nil {
						if wholeSeriesRequest(r.Targets) {
							merr = monitorWholeSeries(ctx, s.db, dup.ExistingID)
						} else {
							merr = ApplyTVTargetMonitoring(ctx, s.db, dup.ExistingID, r.Targets, false)
						}
					}
					if merr != nil {
						slog.Warn("apply tv target monitoring failed", "title_id", dup.ExistingID, "err", merr)
					}
					s.notifyApprovedAdd("tv", dup.ExistingID, false, r.Targets)
				}
				return nil // already in the library: approving it is a no-op, not a failure
			}
			return addErr
		}
		if merr := ApplyTVTargetMonitoring(ctx, s.db, createdTV.ID, r.Targets, true); merr != nil {
			slog.Warn("apply tv target monitoring failed", "title_id", createdTV.ID, "err", merr)
		}
		if s.OnApprovedAddWithScope != nil || s.OnApprovedAdd != nil {
			s.notifyApprovedAdd("tv", createdTV.ID, true, r.Targets)
		} else if s.OnTVAdded != nil {
			s.OnTVAdded(createdTV.ID)
		}
		return nil
	}
	profID := opts.DefaultMovieProfile
	prof, perr := decision.ResolveOrStrict(ctx, s.db, profID, decision.DefaultProfileID)
	if perr != nil {
		return perr
	}
	profID = prof.ID
	label := prof.Name
	if label == "" {
		label = profID
	}
	slots := []movies.SlotInput{{Label: label, Profile: profID, Edition: "Standard"}}
	if opts.Add4KSlotOnApprove && profID != "2160p-dv-remux" {
		slots = append(slots, movies.SlotInput{Label: "4K DV Remux", Profile: "2160p-dv-remux", Edition: "Standard"})
	}
	createdMovie, addErr := s.movies.AddMovie(ctx, movies.AddMovieInput{
		TMDBID: r.TMDBID,
		Title:  r.Title,
		Year:   r.Year,
		Slots:  slots,
	})
	var dup *movies.ErrDuplicateMovie
	if errors.As(addErr, &dup) {
		if dup.ExistingID > 0 {
			s.notifyApprovedAdd("movie", dup.ExistingID, false, r.Targets)
		}
		return nil // already in the library: approving it is a no-op, not a failure
	}
	if addErr != nil {
		return addErr
	}
	s.notifyApprovedAdd("movie", createdMovie.ID, true, r.Targets)
	return nil
}

// ApproveWith atomically claims a pending request first, then performs optional library auto-add.
// Returns ErrNotPending if already processed or ErrNotFound if no such request exists.
func (s *Service) ApproveWith(ctx context.Context, id int64, opts Options) (MediaRequest, error) {
	if _, busy := s.approving.LoadOrStore(id, struct{}{}); busy {
		return MediaRequest{}, ErrNotPending
	}
	defer s.approving.Delete(id)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var r MediaRequest
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			"UPDATE requests SET status = 'approved', updated_at = ? WHERE id = ? AND status = 'pending' "+
				"RETURNING id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at",
			now, id,
		).Scan(&r.ID, &r.RequestedBy, &r.MediaType, &r.TMDBID, &r.Title, &r.Year, &r.Status, &r.Notes, &r.CreatedAt)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return MediaRequest{}, s.notPendingOrMissing(ctx, id)
	}
	if err != nil {
		return MediaRequest{}, err
	}
	byID, terr := loadTargetsForIDs(ctx, s.db.ReadMain(), []int64{r.ID})
	if terr == nil && len(byID[r.ID]) > 0 {
		r.Targets = byID[r.ID]
	}

	// Without its targets a TV request would go out as the whole show, so it goes back to pending.
	targetsUnknown := terr != nil && r.MediaType == "tv"
	if opts.AutoAddOnApprove || targetsUnknown {
		var addErr error
		if targetsUnknown {
			addErr = fmt.Errorf("could not load requested seasons/episodes: %w", terr)
		} else {
			addErr = s.autoAdd(ctx, r, opts)
		}
		if addErr != nil {
			slog.Warn("approved request auto-add failed; reverting to pending", "media_type", r.MediaType, "title", r.Title, "error", addErr)
			failLine := "[auto-add failed] " + addErr.Error()
			if !strings.Contains(r.Notes, failLine) {
				r.Notes = strings.TrimSpace(r.Notes + "\n" + failLine)
			}
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			rerr := s.db.WriteMain(rctx, func(tx *sql.Tx) error {
				_, e := tx.ExecContext(rctx,
					"UPDATE requests SET status = 'pending', notes = ?, updated_at = ? WHERE id = ? AND status = 'approved'",
					r.Notes, time.Now().UTC().Format(time.RFC3339Nano), id,
				)
				return e
			})
			rcancel()
			if rerr != nil {
				slog.Warn("failed to revert request to pending after auto-add error", "request_id", id, "error", rerr)
				return r, fmt.Errorf("auto-add failed (%w) and reverting request failed: %v", addErr, rerr)
			}
			r.Status = "pending"
			return r, fmt.Errorf("auto-add failed: %w", addErr)
		}
	}
	return r, nil
}

// Deny refuses a pending request, or closes an approved one whose title is not in the library.
func (s *Service) Deny(ctx context.Context, id int64) (MediaRequest, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var r MediaRequest
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(
			ctx,
			"SELECT id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at FROM requests WHERE id = ?", id,
		).Scan(&r.ID, &r.RequestedBy, &r.MediaType, &r.TMDBID, &r.Title, &r.Year, &r.Status, &r.Notes, &r.CreatedAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		switch r.Status {
		case "pending":
		case "approved":
			if s.isApproving(id) {
				return ErrNotPending
			}
			have, err := titleInLibrary(ctx, tx, r.MediaType, r.TMDBID, r.Title, r.Year)
			if err != nil {
				return err
			}
			if have {
				return ErrNotPending
			}
		default:
			return ErrNotPending
		}
		r.Status = "denied"
		_, err := tx.ExecContext(ctx, "UPDATE requests SET status = 'denied', updated_at = ? WHERE id = ?", now, id)
		return err
	})
	if err != nil {
		return MediaRequest{}, err
	}
	return r, nil
}
