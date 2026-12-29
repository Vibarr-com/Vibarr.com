package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
)

type metaMovieAdapter struct {
	c *metadata.Client
}

func (a *metaMovieAdapter) LookupMovie(ctx context.Context, tmdbID int64) (*movies.MetaHit, error) {
	h, err := a.c.LookupByID(ctx, "movie", tmdbID)
	if err != nil {
		return nil, err
	}
	if h == nil {
		return nil, movies.ErrNoTMDBMatch
	}
	return &movies.MetaHit{
		TMDBID:    h.TMDBID,
		Title:     h.Title,
		Year:      h.Year,
		Overview:  h.Overview,
		PosterURL: h.PosterURL,
	}, nil
}

func (a *metaMovieAdapter) ResolveMovie(ctx context.Context, title string, year int) (int64, error) {
	id, err := a.c.ResolveMovieID(ctx, title, year)
	if err != nil {
		if errors.Is(err, metadata.ErrTMDBNotFound) {
			return 0, movies.ErrNoTMDBMatch
		}
		return 0, err
	}
	return id, nil
}

func (s *Server) movieSyncSource() movies.MetaSource {
	s.movieSyncMu.RLock()
	src := s.movieSyncSrc
	s.movieSyncMu.RUnlock()
	return src
}

func (s *Server) writeMovieSyncError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "movie not found")
	case errors.Is(err, movies.ErrNoTMDBMatch):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"code":   "no_match",
			"detail": "No confident TMDB match. Enter the TMDB ID.",
		})
	case errors.Is(err, movies.ErrTMDBConflict):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":   "tmdb_conflict",
			"detail": "That TMDB ID already belongs to another movie in your library.",
		})
	case errors.Is(err, movies.ErrSyncBusy):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":   "sync_busy",
			"detail": "A metadata sync is already running for this movie.",
		})
	case errors.Is(err, metadata.ErrTMDBUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"code":   "tmdb_unavailable",
			"detail": "TMDB is unreachable. Movie slots were not changed.",
		})
	case errors.Is(err, metadata.ErrTMDBAuth):
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"code":   "tmdb_auth",
			"detail": "TMDB rejected the API key. Check Settings -> Metadata.",
		})
	case errors.Is(err, metadata.ErrTMDBRateLimited):
		w.Header().Set("Retry-After", "10")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"code":   "tmdb_rate_limited",
			"detail": "TMDB rate limit reached. Try again in a few seconds.",
		})
	case errors.Is(err, metadata.ErrTMDBNotFound):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"code":   "tmdb_not_found",
			"detail": "TMDB did not find a movie with that ID.",
		})
	default:
		writeError(w, http.StatusInternalServerError, "failed to sync movie metadata")
	}
}

func (s *Server) handleSyncMovie(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}

	var body struct {
		TMDBID int64 `json:"tmdb_id"`
	}
	if r.Body != nil {
		limited := io.LimitReader(r.Body, 4096)
		dec := json.NewDecoder(limited)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "unexpected trailing data in JSON payload")
			return
		}
	}
	if body.TMDBID < 0 || body.TMDBID > 1_000_000_000 {
		writeError(w, http.StatusBadRequest, "tmdb_id must be between 1 and 1000000000")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	rep, err := s.movies.SyncMetadata(ctx, s.movieSyncSource(), id, body.TMDBID)
	if err != nil {
		s.writeMovieSyncError(w, err)
		return
	}

	_, _ = s.events.Publish(r.Context(), "movie.synced", map[string]any{
		"title_id":         rep.MovieID,
		"tmdb_id":          rep.TMDBID,
		"poster_updated":   rep.PosterUpdated,
		"overview_updated": rep.OverviewUpdated,
	}, "movie", strconv.FormatInt(rep.MovieID, 10))
	writeJSON(w, http.StatusOK, rep)
}
