package movies

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

var (
	ErrNoTMDBMatch  = errors.New("no confident TMDB match; supply tmdb_id")
	ErrTMDBConflict = errors.New("tmdb_id already belongs to another movie")
	ErrSyncBusy     = errors.New("sync already running for this movie")
)

type MetaHit struct {
	TMDBID    int64
	Title     string
	Year      int
	Overview  string
	PosterURL string
}

// MetaSource decouples movies from internal/metadata (which already imports movies).
type MetaSource interface {
	LookupMovie(ctx context.Context, tmdbID int64) (*MetaHit, error)
	ResolveMovie(ctx context.Context, title string, year int) (int64, error)
}

// CollectionMeta holds optional franchise collection membership and home digital/physical release date metadata.
type CollectionMeta struct {
	CollectionID       int64
	CollectionName     string
	DigitalReleaseDate string
}

// MovieCollectionMetaSource is an optional extension implemented by metadata adapters that provide
// franchise collection membership and digital/physical release dates.
type MovieCollectionMetaSource interface {
	LookupMovieCollectionMeta(ctx context.Context, tmdbID int64) (*CollectionMeta, error)
}

type SyncReport struct {
	MovieID            int64  `json:"movie_id"`
	TMDBID             int64  `json:"tmdb_id"`
	Matched            string `json:"matched"` // manual | existing | search
	PosterUpdated      bool   `json:"poster_updated"`
	OverviewUpdated    bool   `json:"overview_updated"`
	YearUpdated        bool   `json:"year_updated"`
	CollectionID       int64  `json:"collection_id,omitempty"`
	CollectionName     string `json:"collection_name,omitempty"`
	DigitalReleaseDate string `json:"digital_release_date,omitempty"`
	SyncedAt           string `json:"synced_at"`
}

// SyncMetadata hydrates tmdb_id, blank poster_url (via SafePosterURL), and blank overview from TMDB.
// All network I/O completes before WriteMain; slots, files, monitored, and pinned are NEVER modified.
func (s *Service) SyncMetadata(ctx context.Context, src MetaSource, movieID, manualTMDB int64) (SyncReport, error) {
	if src == nil {
		return SyncReport{}, errors.New("metadata source unavailable")
	}
	if _, loaded := s.syncing.LoadOrStore(movieID, struct{}{}); loaded {
		return SyncReport{}, ErrSyncBusy
	}
	defer s.syncing.Delete(movieID)

	var (
		title   string
		year    int
		curTMDB int64
	)
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT title, year, COALESCE(tmdb_id, 0) FROM titles WHERE id = ? AND media_type = 'movie'",
		movieID,
	).Scan(&title, &year, &curTMDB)
	if err != nil {
		return SyncReport{}, err
	}

	var tmdbID int64
	var matched string
	switch {
	case manualTMDB > 0:
		tmdbID = manualTMDB
		matched = "manual"
	case curTMDB > 0:
		tmdbID = curTMDB
		matched = "existing"
	default:
		id, rerr := src.ResolveMovie(ctx, title, year)
		if rerr != nil {
			return SyncReport{}, rerr
		}
		if id <= 0 {
			return SyncReport{}, ErrNoTMDBMatch
		}
		tmdbID = id
		matched = "search"
	}

	hit, err := src.LookupMovie(ctx, tmdbID)
	if err != nil {
		return SyncReport{}, err
	}
	if hit == nil {
		return SyncReport{}, ErrNoTMDBMatch
	}
	if hit.TMDBID > 0 {
		tmdbID = hit.TMDBID
	}

	safePoster := db.SafePosterURL(hit.PosterURL)
	cleanOverview := db.SanitizeText(hit.Overview, 2000)

	var (
		hasColMeta bool
		colID      int64
		colName    string
		digDate    string
	)
	if colSrc, ok := src.(MovieCollectionMetaSource); ok {
		if cm, cerr := colSrc.LookupMovieCollectionMeta(ctx, tmdbID); cerr == nil && cm != nil {
			hasColMeta = true
			if cm.CollectionID > 0 {
				if cleanCol := db.SanitizeText(cm.CollectionName, 200); cleanCol != "" {
					colID = cm.CollectionID
					colName = cleanCol
				}
			}
			if d := strings.TrimSpace(cm.DigitalReleaseDate); db.ValidAirDate(d) {
				digDate = d
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)

	rep := SyncReport{
		MovieID:  movieID,
		TMDBID:   tmdbID,
		Matched:  matched,
		SyncedAt: now,
	}

	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curT, curColID int64
		var curY int
		var curP, curO, curColName, curDigDate string
		if err := tx.QueryRowContext(
			ctx,
			"SELECT COALESCE(tmdb_id, 0), year, poster_url, overview, COALESCE(collection_id, 0), COALESCE(collection_name, ''), COALESCE(digital_release_date, '') FROM titles WHERE id = ? AND media_type = 'movie'",
			movieID,
		).Scan(&curT, &curY, &curP, &curO, &curColID, &curColName, &curDigDate); err != nil {
			return err
		}

		if curT != tmdbID {
			var conflictID int64
			if err := tx.QueryRowContext(
				ctx,
				"SELECT id FROM titles WHERE media_type = 'movie' AND tmdb_id = ? AND id <> ?",
				tmdbID, movieID,
			).Scan(&conflictID); err == nil && conflictID > 0 {
				return ErrTMDBConflict
			}
		}

		newYear := curY
		if newYear == 0 && hit.Year > 0 {
			newYear = hit.Year
			rep.YearUpdated = true
		}
		// A changed TMDB id means the old poster and overview belong to another movie.
		rematch := curT > 0 && curT != tmdbID
		newPoster := curP
		if (newPoster == "" || rematch) && safePoster != "" {
			newPoster = safePoster
			rep.PosterUpdated = true
		}
		newOverview := curO
		if (newOverview == "" || rematch) && cleanOverview != "" {
			newOverview = cleanOverview
			rep.OverviewUpdated = true
		}

		newColID := curColID
		newColName := curColName
		newDigDate := curDigDate
		if hasColMeta {
			newColID = colID
			newColName = colName
			if digDate != "" || rematch {
				newDigDate = digDate
			}
		} else if rematch {
			newColID = 0
			newColName = ""
			newDigDate = ""
		}
		rep.CollectionID = newColID
		rep.CollectionName = newColName
		rep.DigitalReleaseDate = newDigDate

		// INVARIANT: Never touch slots, files, monitored, or pinned.
		if _, err := tx.ExecContext(
			ctx,
			"UPDATE titles SET tmdb_id = ?, year = ?, poster_url = ?, overview = ?, collection_id = ?, collection_name = ?, digital_release_date = ?, meta_synced_at = ?, updated_at = ? WHERE id = ? AND media_type = 'movie'",
			tmdbID, newYear, newPoster, newOverview, newColID, newColName, newDigDate, now, now, movieID,
		); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return ErrTMDBConflict
			}
			return err
		}
		return nil
	})
	if err != nil {
		return SyncReport{}, err
	}
	return rep, nil
}
