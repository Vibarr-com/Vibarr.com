package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func (s *Server) registerAsyncWork() (context.Context, bool) {
	s.tvSyncMu.Lock()
	defer s.tvSyncMu.Unlock()
	if s.tvSyncDraining {
		return nil, false
	}
	if s.tvSyncCtx == nil || s.tvSyncCtx.Err() != nil {
		s.tvSyncCtx, s.tvSyncCancel = context.WithCancel(context.Background())
	}
	s.tvSyncWG.Add(1)
	return s.tvSyncCtx, true
}

// CloseAsyncWork stops admitting new asynchronous metadata sync or request-hunt goroutines
// and cancels any in-flight work without blocking.
func (s *Server) CloseAsyncWork() {
	s.tvSyncMu.Lock()
	s.tvSyncDraining = true
	cancel := s.tvSyncCancel
	s.tvSyncCancel = nil
	s.tvSyncCtx = nil
	s.tvSyncMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ResumeAsyncWork re-opens asynchronous metadata sync and request-hunt admission after maintenance.
func (s *Server) ResumeAsyncWork() {
	s.tvSyncMu.Lock()
	s.tvSyncDraining = false
	s.tvSyncMu.Unlock()
}

// DrainAsyncWork closes admission, cancels any in-flight asynchronous metadata sync or request-hunt
// goroutines, and waits for them to exit so they cannot write stale state across a live restore.
func (s *Server) DrainAsyncWork() {
	s.CloseAsyncWork()
	s.tvSyncWG.Wait()
}

// DrainAsyncWorkWithTimeout closes admission, cancels in-flight async work, and waits up to d.
func (s *Server) DrainAsyncWorkWithTimeout(d time.Duration) bool {
	s.CloseAsyncWork()
	done := make(chan struct{})
	go func() {
		s.tvSyncWG.Wait()
		close(done)
	}()
	if d <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func (s *Server) tvSyncSource() tv.SyncSource {
	s.tvSyncMu.RLock()
	src := s.tvSyncSrc
	s.tvSyncMu.RUnlock()
	return src
}

// tvSyncAsync schedules a best-effort non-blocking TMDB metadata sync for a newly added TV series.
// Drops silently if the bounded queue is full (owner can always trigger Sync manually).
func (s *Server) tvSyncAsync(seriesID int64) {
	if seriesID <= 0 {
		return
	}
	src := s.tvSyncSource()
	if src == nil {
		return
	}
	select {
	case s.tvSyncSem <- struct{}{}:
	default:
		return
	}
	baseCtx, ok := s.registerAsyncWork()
	if !ok {
		<-s.tvSyncSem
		return
	}
	go func() {
		defer s.tvSyncWG.Done()
		defer func() { <-s.tvSyncSem }()
		if baseCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
		defer cancel()
		rep, err := s.syncTV(ctx, src, seriesID, tv.SyncOptions{})
		if err != nil {
			slog.Warn("background tv metadata sync failed", "series_id", seriesID, "error", err)
			return
		}
		_, _ = s.events.Publish(ctx, "tv.synced", map[string]any{
			"title_id": rep.SeriesID,
			"tmdb_id":  rep.TMDBID,
			"added":    rep.EpisodesAdded,
			"updated":  rep.NamesUpdated + rep.AirDatesUpdated,
			"pruned":   rep.Pruned,
			"partial":  rep.Partial,
		}, "tv", strconv.FormatInt(rep.SeriesID, 10))
	}()
}

// approvedTVScope collects what the approved requests for a series ask for. whole is true when
// one of them asks for the whole series; found is false when there is no approved request.
func (s *Server) approvedTVScope(ctx context.Context, seriesID int64) (targets []requests.RequestTarget, whole, found bool) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT COALESCE(t.scope, ''), COALESCE(t.season_number, 0), COALESCE(t.episode_number, 0)
		   FROM titles ti
		   JOIN requests r ON r.media_type = 'tv' AND r.tmdb_id = ti.tmdb_id AND r.status = 'approved'
		   LEFT JOIN request_targets t ON t.request_id = r.id
		  WHERE ti.id = ? AND ti.media_type = 'tv' AND ti.tmdb_id > 0`, seriesID)
	if err != nil {
		return nil, false, false
	}
	defer rows.Close()
	for rows.Next() {
		var t requests.RequestTarget
		if err := rows.Scan(&t.Scope, &t.SeasonNumber, &t.EpisodeNumber); err != nil {
			return nil, false, false
		}
		found = true
		if t.Scope != "season" && t.Scope != "episode" {
			whole = true
			continue
		}
		targets = append(targets, t)
	}
	if rows.Err() != nil {
		return nil, false, false
	}
	return targets, whole, found
}

// tvMonitorsOnly reports whether a series has episodes and monitors none outside the targets.
func (s *Server) tvMonitorsOnly(ctx context.Context, seriesID int64, targets []requests.RequestTarget) bool {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND monitored = 1", seriesID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var season, episode int
		if err := rows.Scan(&season, &episode); err != nil {
			return false
		}
		inside := false
		for _, t := range targets {
			if t.SeasonNumber == season && (t.Scope == "season" || t.EpisodeNumber == episode) {
				inside = true
				break
			}
		}
		if !inside {
			return false
		}
	}
	if rows.Err() != nil {
		return false
	}
	var has int
	err = s.db.ReadMain().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM episodes WHERE title_id = ?)", seriesID).Scan(&has)
	return err == nil && has == 1
}

// syncTV fetches the episode list. When the series so far monitors only what approved season or
// episode requests asked for, a requested season or episode that shows up for the first time is
// monitored even in pilot mode. Episodes that were already listed keep whatever the owner set.
func (s *Server) syncTV(ctx context.Context, src tv.SyncSource, seriesID int64, opt tv.SyncOptions) (tv.SyncReport, error) {
	targets, whole, found := s.approvedTVScope(ctx, seriesID)
	keep := found && !whole && s.tvMonitorsOnly(ctx, seriesID, targets)
	var lastID int64
	if keep {
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM episodes WHERE title_id = ?", seriesID).Scan(&lastID); err != nil {
			keep = false
		}
	}
	rep, err := s.tv.Sync(ctx, src, seriesID, opt)
	if keep && rep.EpisodesAdded > 0 {
		if aerr := s.monitorNewlyListed(ctx, seriesID, lastID, targets); aerr != nil {
			slog.Warn("could not monitor the requested episodes after sync", "series_id", seriesID, "error", aerr)
		}
	}
	return rep, err
}

// monitorNewlyListed switches on episodes added after lastID that were requested by number, or that
// belong to a requested season with no earlier episodes.
func (s *Server) monitorNewlyListed(ctx context.Context, seriesID, lastID int64, targets []requests.RequestTarget) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, t := range targets {
			if _, err := tx.ExecContext(ctx,
				`UPDATE episodes SET monitored = 1
				  WHERE title_id = ? AND season_number = ? AND id > ? AND (? = 'season' OR episode_number = ?)
				    AND (? = 'episode' OR NOT EXISTS (SELECT 1 FROM episodes old WHERE old.title_id = episodes.title_id
				                     AND old.season_number = episodes.season_number AND old.id <= ?))`,
				seriesID, t.SeasonNumber, lastID, t.Scope, t.EpisodeNumber, t.Scope, lastID); err != nil {
				return err
			}
		}
		return nil
	})
}

// requestApprovedAsync syncs TMDB metadata for a newly added TV series and then triggers a
// targeted native release hunt so approved requests start downloading right away.
func (s *Server) requestApprovedAsync(mediaType string, titleID int64, newlyAdded bool) {
	s.requestApprovedWithScopeAsync(mediaType, titleID, newlyAdded, nil)
}

func (s *Server) requestApprovedWithScopeAsync(mediaType string, titleID int64, newlyAdded bool, targets []requests.RequestTarget) {
	if titleID <= 0 {
		return
	}
	baseCtx, ok := s.registerAsyncWork()
	if !ok {
		slog.Warn("approved request follow-up skipped: background work is stopped", "media_type", mediaType, "title_id", titleID)
		return
	}
	go func() {
		defer s.tvSyncWG.Done()
		// An approved request waits for a free slot: dropping it would leave the title without
		// its episode list, its requested scope and its search.
		select {
		case s.tvSyncSem <- struct{}{}:
		case <-baseCtx.Done():
			return
		}
		defer func() { <-s.tvSyncSem }()
		if baseCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(baseCtx, 90*time.Second)
		defer cancel()

		if mediaType == "tv" && (newlyAdded || s.requestedEpisodesUnlisted(ctx, titleID, targets)) {
			if src := s.tvSyncSource(); src != nil {
				rep, err := s.syncTV(ctx, src, titleID, tv.SyncOptions{Background: !newlyAdded})
				if err != nil {
					if strings.Contains(err.Error(), "database is closed") {
						return
					}
					slog.Warn("background tv metadata sync failed", "series_id", titleID, "error", err)
				} else {
					_, _ = s.events.Publish(ctx, "tv.synced", map[string]any{
						"title_id": rep.SeriesID,
						"tmdb_id":  rep.TMDBID,
						"added":    rep.EpisodesAdded,
						"updated":  rep.NamesUpdated + rep.AirDatesUpdated,
						"pruned":   rep.Pruned,
						"partial":  rep.Partial,
					}, "tv", strconv.FormatInt(rep.SeriesID, 10))
				}
			}
		} else if mediaType == "movie" && newlyAdded {
			if src := s.movieSyncSource(); src != nil {
				rep, err := s.movies.SyncMetadata(ctx, src, titleID, 0)
				if err != nil {
					if strings.Contains(err.Error(), "database is closed") {
						return
					}
					slog.Warn("background movie metadata sync failed", "movie_id", titleID, "error", err)
				} else {
					_, _ = s.events.Publish(ctx, "movie.synced", map[string]any{
						"title_id":         rep.MovieID,
						"tmdb_id":          rep.TMDBID,
						"poster_updated":   rep.PosterUpdated,
						"overview_updated": rep.OverviewUpdated,
					}, "movie", strconv.FormatInt(rep.MovieID, 10))
				}
			}
		}

		// Re-apply granular TV season/episode monitoring after TMDB metadata sync creates all episodes.
		if mediaType == "tv" && len(targets) > 0 {
			apply, wipe := targets, newlyAdded
			if wipe {
				// Other approved requests for the same new series keep their seasons too.
				if all, whole, found := s.approvedTVScope(ctx, titleID); found {
					wipe = !whole
					if wipe {
						apply = append(all, targets...)
					}
				}
			}
			if err := requests.ApplyTVTargetMonitoring(ctx, s.db, titleID, apply, wipe); err != nil {
				slog.Warn("could not apply the requested season/episode scope", "series_id", titleID, "error", err)
			}
		}

		if downloads.EffectiveStackMode(ctx, s.db) == downloads.StackModeAppsOnly {
			return
		}
		if s.ondemand != nil && s.ondemand.Config(ctx).DeliveryMode == ondemand.DeliveryModeOnDemand {
			return
		}
		rep, err := s.hunt.HuntTitle(ctx, mediaType, titleID, hunt.AutoHuntOptions{
			Source:          "request_hunt",
			MaxItems:        10,
			SearchDelay:     200 * time.Millisecond,
			SkipSeasonPacks: mediaType == "tv" && requests.IsEpisodeOnlyScope(targets),
		})
		if err != nil {
			if !errors.Is(err, hunt.ErrNoIndexers) && !strings.Contains(err.Error(), "database is closed") {
				slog.Warn("background request hunt failed", "media_type", mediaType, "title_id", titleID, "error", err)
			}
			return
		}
		if rep.Grabbed > 0 {
			slog.Info("background request hunt grabbed releases", "media_type", mediaType, "title_id", titleID, "grabbed", rep.Grabbed)
		}
	}()
}

// requestedEpisodesUnlisted reports whether a requested season or episode is not in the episode list
// yet, as when a season was announced after the series was added.
func (s *Server) requestedEpisodesUnlisted(ctx context.Context, seriesID int64, targets []requests.RequestTarget) bool {
	for _, t := range targets {
		if t.Scope != "season" && t.Scope != "episode" {
			continue
		}
		var listed bool
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM episodes WHERE title_id = ? AND season_number = ? AND (? = 'season' OR episode_number = ?))",
			seriesID, t.SeasonNumber, t.Scope, t.EpisodeNumber).Scan(&listed); err == nil && !listed {
			return true
		}
	}
	return false
}

const (
	tvRefreshBootDelay = 10 * time.Minute
	tvRefreshInterval  = time.Hour
	tvRefreshAge       = 24 * time.Hour
	tvRefreshRetry     = 3 * time.Hour
	tvRefreshPerPass   = 25
)

// RunPeriodicTVRefresh fetches the episode list of every watched series again once a day, so new
// seasons and changed air dates arrive.
func (s *Server) RunPeriodicTVRefresh(ctx context.Context) {
	notBefore := map[int64]time.Time{}
	timer := time.NewTimer(tvRefreshBootDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.refreshStaleSeries(ctx, notBefore, time.Now().UTC(), tvRefreshPerPass)
		timer.Reset(tvRefreshInterval)
	}
}

// refreshStaleSeries fetches the episode lists that are a day old, at most limit of them. A series
// that fails waits until the time kept in notBefore, so it cannot hold back the others.
func (s *Server) refreshStaleSeries(ctx context.Context, notBefore map[int64]time.Time, now time.Time, limit int) {
	src := s.tvSyncSource()
	if src == nil {
		return
	}
	ids, err := s.tv.ListStaleSeriesIDs(ctx, now.Add(-tvRefreshAge))
	if err != nil {
		slog.Warn("could not list the series to refresh", "error", err)
		return
	}
	for _, id := range ids {
		if limit <= 0 || ctx.Err() != nil {
			return
		}
		if now.Before(notBefore[id]) {
			continue
		}
		limit--
		syncCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		rep, err := s.syncTV(syncCtx, src, id, tv.SyncOptions{Background: true})
		cancel()
		if errors.Is(err, metadata.ErrTMDBUnavailable) || errors.Is(err, metadata.ErrTMDBAuth) || errors.Is(err, metadata.ErrTMDBRateLimited) {
			notBefore[id] = now.Add(tvRefreshRetry)
			return // the others would most likely fail too
		}
		if err != nil {
			notBefore[id] = now.Add(tvRefreshAge)
			slog.Warn("could not refresh the episode list of a series", "series_id", id, "error", err)
			continue
		}
		delete(notBefore, id)
		if rep.EpisodesAdded > 0 {
			slog.Info("new episodes listed", "series_id", id, "added", rep.EpisodesAdded)
		}
	}
}

func (s *Server) writeTVSyncError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "series not found")
	case errors.Is(err, tv.ErrNoTMDBMatch):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"code":   "no_match",
			"detail": "No confident TMDB match. Enter the TMDB ID.",
		})
	case errors.Is(err, tv.ErrTMDBConflict):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":   "tmdb_conflict",
			"detail": "That TMDB ID already belongs to another series in your library.",
		})
	case errors.Is(err, tv.ErrSyncBusy):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":   "sync_busy",
			"detail": "A metadata sync is already running for this series.",
		})
	case errors.Is(err, metadata.ErrTMDBUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"code":   "tmdb_unavailable",
			"detail": "TMDB is unreachable. Existing episodes were not changed.",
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
			"detail": "TMDB did not find a TV series with that ID.",
		})
	default:
		writeError(w, http.StatusInternalServerError, "failed to sync series metadata")
	}
}

func (s *Server) handleSyncTV(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}

	var body struct {
		TMDBID          int64 `json:"tmdb_id"`
		IncludeSpecials bool  `json:"include_specials"`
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

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	rep, err := s.syncTV(ctx, s.tvSyncSource(), id, tv.SyncOptions{
		TMDBID:          body.TMDBID,
		IncludeSpecials: body.IncludeSpecials,
	})
	if err != nil {
		s.writeTVSyncError(w, err)
		return
	}

	_, _ = s.events.Publish(r.Context(), "tv.synced", map[string]any{
		"title_id": rep.SeriesID,
		"tmdb_id":  rep.TMDBID,
		"added":    rep.EpisodesAdded,
		"updated":  rep.NamesUpdated + rep.AirDatesUpdated,
		"pruned":   rep.Pruned,
		"partial":  rep.Partial,
	}, "tv", strconv.FormatInt(rep.SeriesID, 10))
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSyncUnsyncedTV(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	ids, err := s.tv.ListUnsyncedSeriesIDs(ctx, 10)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query unsynced series")
		return
	}

	src := s.tvSyncSource()
	reports := make([]tv.SyncReport, 0, len(ids))
	failures := make([]map[string]any, 0)
	stoppedOffline := false

	for _, id := range ids {
		rep, serr := s.syncTV(ctx, src, id, tv.SyncOptions{})
		if serr != nil {
			failures = append(failures, map[string]any{"series_id": id, "error": serr.Error()})
			if errors.Is(serr, metadata.ErrTMDBUnavailable) || errors.Is(serr, metadata.ErrTMDBAuth) {
				stoppedOffline = true
				break
			}
			continue
		}
		reports = append(reports, rep)
		_, _ = s.events.Publish(r.Context(), "tv.synced", map[string]any{
			"title_id": rep.SeriesID,
			"tmdb_id":  rep.TMDBID,
			"added":    rep.EpisodesAdded,
			"updated":  rep.NamesUpdated + rep.AirDatesUpdated,
			"pruned":   rep.Pruned,
			"partial":  rep.Partial,
		}, "tv", strconv.FormatInt(rep.SeriesID, 10))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"synced":          len(reports),
		"failed":          len(failures),
		"stopped_offline": stoppedOffline,
		"reports":         reports,
		"failures":        failures,
	})
}
