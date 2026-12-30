package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/ondemand"
)

// LookupMovieCollectionMeta satisfies movies.MovieCollectionMetaSource on metaMovieAdapter
// so movie metadata syncs populate collection_id, collection_name, and digital_release_date.
func (a *metaMovieAdapter) LookupMovieCollectionMeta(ctx context.Context, tmdbID int64) (*movies.CollectionMeta, error) {
	if a == nil || a.c == nil {
		return nil, metadata.ErrTMDBUnavailable
	}
	rm, err := a.c.LookupMovieReleaseMeta(ctx, tmdbID)
	if err != nil || rm == nil {
		return nil, err
	}
	return &movies.CollectionMeta{
		CollectionID:       rm.CollectionID,
		CollectionName:     rm.CollectionName,
		DigitalReleaseDate: rm.DigitalReleaseDate,
	}, nil
}

func (s *Server) registerCatalogDuplicatesRoutes() {
	for _, rt := range s.routes {
		if rt.Pattern == "GET /api/v1/collections" {
			return
		}
	}
	s.handleOwner("PATCH /api/v1/titles/{id}/monitor-mode", s.handlePatchTitleMonitorMode)
	s.handleAuth("GET /api/v1/collections", s.handleListCollections)
	s.handleAuth("GET /api/v1/collections/{collectionId}", s.handleGetCollection)
	s.handleOwner("GET /api/v1/cleanup/duplicates", s.handleGetCleanupDuplicates)
	s.handleOwner("POST /api/v1/cleanup/duplicates/trash", s.handleTrashCleanupDuplicate)
	s.handleOwner("POST /api/v1/cleanup/duplicates/ignore", s.handleAddCleanupDuplicateIgnore)
	s.handleOwner("DELETE /api/v1/cleanup/duplicates/ignore/{id}", s.handleDeleteCleanupDuplicateIgnore)
}

func (s *Server) handlePatchTitleMonitorMode(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid title id")
		return
	}
	var body struct {
		MonitorMode string `json:"monitor_mode"`
		Mode        string `json:"mode"`
	}
	if !decodeStrict(w, r, 4<<10, &body) {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.MonitorMode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(body.Mode))
	}
	if mode != "all" && mode != "pilot" {
		writeError(w, http.StatusBadRequest, "monitor_mode must be 'all' or 'pilot'")
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var mediaType string
	err = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(r.Context(),
			"SELECT media_type FROM titles WHERE id = ?",
			id,
		).Scan(&mediaType); err != nil {
			return err
		}
		if mediaType != "tv" {
			return errMonitorModeTVOnly
		}
		if _, err := tx.ExecContext(r.Context(),
			"UPDATE titles SET monitor_mode = ?, updated_at = ? WHERE id = ? AND media_type = 'tv'",
			mode, now, id,
		); err != nil {
			return err
		}
		if mode == "pilot" {
			if _, err := tx.ExecContext(r.Context(),
				`UPDATE episodes
				 SET monitored = 0, updated_at = ?
				 WHERE title_id = ? AND season_number > 1 AND status = 'missing'
				   AND season_number NOT IN (SELECT season_number FROM pilot_prefetch_state WHERE title_id = ?)`,
				now, id, id,
			); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(r.Context(),
				"UPDATE episodes SET monitored = 1, updated_at = ? WHERE title_id = ? AND season_number >= 1",
				now, id,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "title not found")
		case errors.Is(err, errMonitorModeTVOnly):
			writeError(w, http.StatusBadRequest, "monitor_mode applies to TV series only")
		default:
			writeError(w, http.StatusInternalServerError, "failed to update monitor mode")
		}
		return
	}

	_, _ = s.events.Publish(r.Context(), "title.monitor_mode", map[string]any{
		"title_id":     id,
		"media_type":   "tv",
		"monitor_mode": mode,
	}, "tv", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           id,
		"media_type":   "tv",
		"monitor_mode": mode,
	})
}

var errMonitorModeTVOnly = errors.New("monitor_mode applies to TV series only")

// maybeTriggerPilotPrefetchForUserID resolves userID (preferring auth.UserFromContext) and invokes
// maybeTriggerPilotPrefetch when progress crosses the 25% threshold.
func (s *Server) maybeTriggerPilotPrefetchForUserID(ctx context.Context, userID, titleID, episodeID int64, posSec, durSec float64) {
	if s == nil || s.db == nil || userID <= 0 || titleID <= 0 || episodeID <= 0 {
		return
	}
	if !(durSec > 0) || !(posSec >= 0) || math.IsNaN(posSec) || math.IsNaN(durSec) || math.IsInf(posSec, 0) || math.IsInf(durSec, 0) || (posSec/durSec) < 0.25 {
		return
	}
	if u, ok := auth.UserFromContext(ctx); ok && u != nil && u.ID == userID {
		s.maybeTriggerPilotPrefetch(u, titleID, episodeID, posSec, durSec)
		return
	}
	var u auth.User
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id, username, role FROM users WHERE id = ? AND disabled_at IS NULL",
		userID,
	).Scan(&u.ID, &u.Username, &u.Role)
	if err != nil {
		return
	}
	s.maybeTriggerPilotPrefetch(&u, titleID, episodeID, posSec, durSec)
}

// maybeTriggerPilotPrefetch unlocks the next unmonitored TV season (or remaining episodes of Season 1
// when only the pilot episode was monitored) once an adult user reaches 25% playback progress on an
// episode of a series configured with monitor_mode='pilot'. Each (title_id, season_number) triggers at
// most once via pilot_prefetch_state so seeks and replays never re-trigger.
func (s *Server) maybeTriggerPilotPrefetch(user *auth.User, titleID, episodeID int64, posSec, durSec float64) {
	if s == nil || s.db == nil || titleID <= 0 || episodeID <= 0 {
		return
	}
	if !(durSec > 0) || !(posSec >= 0) || math.IsNaN(posSec) || math.IsNaN(durSec) || math.IsInf(posSec, 0) || math.IsInf(durSec, 0) || (posSec/durSec) < 0.25 {
		return
	}
	if user == nil || strings.EqualFold(strings.TrimSpace(user.Role), "kid") {
		return
	}

	qctx, qcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer qcancel()

	// Fast read-only check before acquiring WriteMain.
	var mediaType, monitorMode string
	if err := s.db.ReadMain().QueryRowContext(qctx,
		"SELECT media_type, COALESCE(monitor_mode, 'all') FROM titles WHERE id = ?",
		titleID,
	).Scan(&mediaType, &monitorMode); err != nil {
		return
	}
	if mediaType != "tv" || !strings.EqualFold(strings.TrimSpace(monitorMode), "pilot") {
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	unlockedSeason := 0
	triggered := false

	err := s.db.WriteMain(qctx, func(tx *sql.Tx) error {
		var mt, mm string
		if err := tx.QueryRowContext(qctx,
			"SELECT media_type, COALESCE(monitor_mode, 'all') FROM titles WHERE id = ?",
			titleID,
		).Scan(&mt, &mm); err != nil {
			return nil
		}
		if mt != "tv" || !strings.EqualFold(strings.TrimSpace(mm), "pilot") {
			return nil
		}

		var curSeason int
		if err := tx.QueryRowContext(qctx,
			"SELECT season_number FROM episodes WHERE id = ? AND title_id = ?",
			episodeID, titleID,
		).Scan(&curSeason); err != nil || curSeason < 1 {
			return nil
		}

		// If this exact episode already unlocked its own season (e.g. S01E01 unlocked the rest of
		// Season 1), further progress ticks or seeks on S01E01 must not immediately cascade to Season 2.
		var curTriggeredBy int64
		if err := tx.QueryRowContext(qctx,
			"SELECT triggered_by_ep_id FROM pilot_prefetch_state WHERE title_id = ? AND season_number = ?",
			titleID, curSeason,
		).Scan(&curTriggeredBy); err == nil && curTriggeredBy == episodeID {
			return nil
		}

		var unmonitoredInCur int
		if err := tx.QueryRowContext(qctx,
			"SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = ? AND monitored = 0",
			titleID, curSeason,
		).Scan(&unmonitoredInCur); err != nil {
			return err
		}

		targetSeason := 0
		if unmonitoredInCur > 0 {
			// Only a subset of curSeason (e.g. S01E01) was monitored; unlock the rest of curSeason first.
			targetSeason = curSeason
		} else {
			if err := tx.QueryRowContext(qctx,
				"SELECT COALESCE(MIN(season_number), 0) FROM episodes WHERE title_id = ? AND season_number > ?",
				titleID, curSeason,
			).Scan(&targetSeason); err != nil {
				return err
			}
		}
		if targetSeason <= 0 {
			return nil
		}

		res, err := tx.ExecContext(qctx,
			"INSERT OR IGNORE INTO pilot_prefetch_state (title_id, season_number, triggered_by_ep_id, triggered_at) VALUES (?, ?, ?, ?)",
			titleID, targetSeason, episodeID, now,
		)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return nil
		}

		if _, err := tx.ExecContext(qctx,
			"UPDATE episodes SET monitored = 1, updated_at = ? WHERE title_id = ? AND season_number = ? AND monitored = 0",
			now, titleID, targetSeason,
		); err != nil {
			return err
		}

		unlockedSeason = targetSeason
		triggered = true
		return nil
	})
	if err != nil || !triggered || unlockedSeason <= 0 {
		return
	}

	if s.events != nil {
		_, _ = s.events.Publish(qctx, "tv.pilot_prefetch", map[string]any{
			"title_id":      titleID,
			"episode_id":    episodeID,
			"season_number": unlockedSeason,
		}, "tv", strconv.FormatInt(titleID, 10))
	}

	if s.hunt == nil {
		return
	}
	baseCtx, ok := s.registerAsyncWork()
	if !ok {
		return
	}
	go func() {
		defer s.tvSyncWG.Done()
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

		if downloads.EffectiveStackMode(ctx, s.db) == downloads.StackModeAppsOnly {
			return
		}
		if s.ondemand != nil && s.ondemand.Config(ctx).DeliveryMode == ondemand.DeliveryModeOnDemand {
			return
		}
		rep, herr := s.hunt.HuntTitle(ctx, "tv", titleID, hunt.AutoHuntOptions{
			Source:      "pilot_prefetch",
			MaxItems:    10,
			SearchDelay: 200 * time.Millisecond,
		})
		if herr != nil {
			if !errors.Is(herr, hunt.ErrNoIndexers) && !strings.Contains(herr.Error(), "database is closed") {
				slog.Warn("pilot prefetch hunt failed", "title_id", titleID, "season", unlockedSeason, "error", herr)
			}
			return
		}
		if rep.Grabbed > 0 {
			slog.Info("pilot prefetch grabbed releases", "title_id", titleID, "season", unlockedSeason, "grabbed", rep.Grabbed)
		}
	}()
}

type collectionOwnedMovie struct {
	TitleID   int64  `json:"title_id"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	PosterURL string `json:"poster_url,omitempty"`
	Playable  bool   `json:"playable"`
}

type collectionSummaryItem struct {
	CollectionID   int64                  `json:"collection_id"`
	CollectionName string                 `json:"collection_name"`
	OwnedCount     int                    `json:"owned_count"`
	PlayableCount  int                    `json:"playable_count"`
	PosterURL      string                 `json:"poster_url,omitempty"`
	Movies         []collectionOwnedMovie `json:"movies"`
}

func (s *Server) handleListCollections(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	allowed := s.visibleTitleIDs(r.Context(), user)
	if allowed != nil && len(allowed) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"collections": []collectionSummaryItem{}})
		return
	}

	rows, err := s.db.ReadMain().QueryContext(r.Context(),
		`SELECT t.id, COALESCE(t.tmdb_id, 0), t.title, t.year, t.poster_url, t.collection_id, t.collection_name,
		        EXISTS(SELECT 1 FROM slots sl WHERE sl.title_id = t.id AND sl.status = 'available') AS playable
		 FROM titles t
		 WHERE t.media_type = 'movie' AND t.collection_id > 0
		 ORDER BY t.year ASC, t.id ASC`,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list collections")
		return
	}
	defer rows.Close()

	byID := map[int64]*collectionSummaryItem{}
	var order []int64
	for rows.Next() {
		var (
			tid, tmdbID, colID int64
			yr, playableInt    int
			title, poster, col string
		)
		if err := rows.Scan(&tid, &tmdbID, &title, &yr, &poster, &colID, &col, &playableInt); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read collections")
			return
		}
		if allowed != nil && !allowed[tid] {
			continue
		}
		grp, exists := byID[colID]
		if !exists {
			name := strings.TrimSpace(col)
			if name == "" {
				name = fmt.Sprintf("Collection #%d", colID)
			}
			grp = &collectionSummaryItem{
				CollectionID:   colID,
				CollectionName: name,
				Movies:         []collectionOwnedMovie{},
			}
			byID[colID] = grp
			order = append(order, colID)
		} else if grp.CollectionName == fmt.Sprintf("Collection #%d", colID) && strings.TrimSpace(col) != "" {
			grp.CollectionName = strings.TrimSpace(col)
		}
		playable := playableInt != 0
		grp.OwnedCount++
		if playable {
			grp.PlayableCount++
		}
		if grp.PosterURL == "" && poster != "" {
			grp.PosterURL = poster
		}
		grp.Movies = append(grp.Movies, collectionOwnedMovie{
			TitleID:   tid,
			TMDBID:    tmdbID,
			Title:     title,
			Year:      yr,
			PosterURL: poster,
			Playable:  playable,
		})
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list collections")
		return
	}

	out := make([]collectionSummaryItem, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OwnedCount != out[j].OwnedCount {
			return out[i].OwnedCount > out[j].OwnedCount
		}
		return strings.ToLower(out[i].CollectionName) < strings.ToLower(out[j].CollectionName)
	})

	writeJSON(w, http.StatusOK, map[string]any{"collections": out})
}

func (s *Server) handleGetCollection(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	collectionID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("collectionId")), 10, 64)
	if err != nil || collectionID <= 0 || collectionID > 1_000_000_000 {
		writeError(w, http.StatusBadRequest, "invalid collection id")
		return
	}

	allowedTitles := s.visibleTitleIDs(r.Context(), user)
	var kidAllowedKeys map[string]bool
	if user.Role == "kid" {
		kidAllowedKeys = s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if len(allowedTitles) == 0 && len(kidAllowedKeys) == 0 {
			writeError(w, http.StatusNotFound, "collection not found")
			return
		}
	}

	// Load local library movies belonging to this collection or matching TMDB IDs.
	type localEntry struct {
		titleID   int64
		tmdbID    int64
		title     string
		year      int
		overview  string
		posterURL string
		colName   string
		playable  bool
	}
	localByTMDB := map[int64]localEntry{}
	var localColMovies []localEntry
	lRows, err := s.db.ReadMain().QueryContext(r.Context(),
		`SELECT t.id, COALESCE(t.tmdb_id, 0), t.title, t.year, t.overview, t.poster_url, t.collection_name,
		        EXISTS(SELECT 1 FROM slots sl WHERE sl.title_id = t.id AND sl.status = 'available')
		 FROM titles t
		 WHERE t.media_type = 'movie' AND (t.collection_id = ? OR t.tmdb_id > 0)`,
		collectionID,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load collection state")
		return
	}
	var localColName string
	for lRows.Next() {
		var le localEntry
		var colIDCheck int
		_ = colIDCheck
		var playableInt int
		if err := lRows.Scan(&le.titleID, &le.tmdbID, &le.title, &le.year, &le.overview, &le.posterURL, &le.colName, &playableInt); err != nil {
			_ = lRows.Close()
			writeError(w, http.StatusInternalServerError, "failed to scan collection state")
			return
		}
		le.playable = playableInt != 0
		if allowedTitles != nil && !allowedTitles[le.titleID] {
			continue
		}
		if le.tmdbID > 0 {
			localByTMDB[le.tmdbID] = le
		}
	}
	_ = lRows.Close()

	// Also fetch exact collection_id matches for offline fallback.
	cRows, err := s.db.ReadMain().QueryContext(r.Context(),
		`SELECT t.id, COALESCE(t.tmdb_id, 0), t.title, t.year, t.overview, t.poster_url, t.collection_name,
		        EXISTS(SELECT 1 FROM slots sl WHERE sl.title_id = t.id AND sl.status = 'available')
		 FROM titles t
		 WHERE t.media_type = 'movie' AND t.collection_id = ?
		 ORDER BY t.year ASC, t.id ASC`,
		collectionID,
	)
	if err == nil {
		for cRows.Next() {
			var le localEntry
			var playableInt int
			if cRows.Scan(&le.titleID, &le.tmdbID, &le.title, &le.year, &le.overview, &le.posterURL, &le.colName, &playableInt) == nil {
				if allowedTitles != nil && !allowedTitles[le.titleID] {
					continue
				}
				le.playable = playableInt != 0
				if localColName == "" && strings.TrimSpace(le.colName) != "" {
					localColName = strings.TrimSpace(le.colName)
				}
				localColMovies = append(localColMovies, le)
			}
		}
		_ = cRows.Close()
	}

	var details *metadata.CollectionDetails
	if s.meta != nil {
		langCtx := metadata.WithLanguage(r.Context(), r.URL.Query().Get("lang"))
		tctx, cancel := context.WithTimeout(langCtx, 8*time.Second)
		det, merr := s.meta.Collection(tctx, collectionID)
		cancel()
		if merr != nil {
			if errors.Is(merr, metadata.ErrTMDBNotFound) && len(localColMovies) == 0 {
				writeError(w, http.StatusNotFound, "collection not found")
				return
			}
		} else {
			details = det
		}
	}

	if details == nil {
		if len(localColMovies) == 0 {
			writeError(w, http.StatusBadGateway, "unable to load collection from TMDB")
			return
		}
		name := localColName
		if name == "" {
			name = fmt.Sprintf("Collection #%d", collectionID)
		}
		parts := make([]metadata.CollectionPart, 0, len(localColMovies))
		poster := ""
		for _, le := range localColMovies {
			if poster == "" && le.posterURL != "" {
				poster = le.posterURL
			}
			parts = append(parts, metadata.CollectionPart{
				TMDBID:    le.tmdbID,
				MediaType: "movie",
				Title:     le.title,
				Year:      le.year,
				Overview:  le.overview,
				PosterURL: le.posterURL,
			})
		}
		details = &metadata.CollectionDetails{
			ID:         collectionID,
			Name:       name,
			PosterURL:  poster,
			TotalParts: len(parts),
			Parts:      parts,
		}
	}

	// Load active pending/approved movie requests by TMDB ID for request_status badges.
	reqStatusByTMDB := map[int64]string{}
	rRows, rerr := s.db.ReadMain().QueryContext(r.Context(),
		"SELECT tmdb_id, status FROM requests WHERE media_type = 'movie' AND tmdb_id > 0 AND status IN ('pending', 'approved')",
	)
	if rerr == nil {
		for rRows.Next() {
			var tid int64
			var st string
			if rRows.Scan(&tid, &st) == nil {
				reqStatusByTMDB[tid] = st
			}
		}
		_ = rRows.Close()
	}

	var blacklisted map[string]bool
	if s.blacklist != nil {
		blacklisted = s.blacklist.HiddenKeys(r.Context(), user.Username)
	}

	enriched := make([]metadata.CollectionPart, 0, len(details.Parts))
	inLibraryCount := 0
	playableCount := 0
	for _, p := range details.Parts {
		if blacklisted != nil && p.TMDBID > 0 && blacklisted[fmt.Sprintf("movie:%d", p.TMDBID)] {
			continue
		}
		le, owned := localByTMDB[p.TMDBID]
		if user.Role == "kid" {
			key := fmt.Sprintf("movie:%d", p.TMDBID)
			if !(owned && allowedTitles[le.titleID]) && !kidAllowedKeys[key] {
				continue
			}
		}
		if owned {
			p.InLibrary = true
			p.TitleID = le.titleID
			p.Playable = le.playable
			p.RequestStatus = "in_library"
			inLibraryCount++
			if le.playable {
				playableCount++
			}
		} else if st, ok := reqStatusByTMDB[p.TMDBID]; ok {
			p.RequestStatus = st
		}
		enriched = append(enriched, p)
	}

	if user.Role == "kid" && len(enriched) == 0 {
		writeError(w, http.StatusNotFound, "collection not found")
		return
	}

	missingCount := len(enriched) - inLibraryCount
	if missingCount < 0 {
		missingCount = 0
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":               details.ID,
		"name":             details.Name,
		"overview":         details.Overview,
		"poster_url":       details.PosterURL,
		"backdrop_url":     details.BackdropURL,
		"total_parts":      len(enriched),
		"upstream_total":   details.TotalParts,
		"truncated":        details.Truncated,
		"in_library_count": inLibraryCount,
		"playable_count":   playableCount,
		"missing_count":    missingCount,
		"can_add":          hasOwnerPrivilege(user),
		"parts":            enriched,
	})
}

func (s *Server) handleGetCleanupDuplicates(w http.ResponseWriter, r *http.Request) {
	rep, err := s.cleanup.AuditDuplicates(r.Context())
	if err != nil {
		switch {
		case errors.Is(err, cleanup.ErrMediaDirUnset):
			writeError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, cleanup.ErrMediaDirUnmounted):
			writeError(w, http.StatusConflict, err.Error())
		default:
			slog.Warn("duplicate auditor scan failed", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to scan library for duplicates")
		}
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleTrashCleanupDuplicate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RootID          string `json:"root_id"`
		RelPath         string `json:"rel_path"`
		DetachRedundant bool   `json:"detach_redundant"`
	}
	if !decodeStrict(w, r, 8<<10, &body) {
		return
	}
	rel := strings.TrimSpace(body.RelPath)
	if rel == "" {
		writeError(w, http.StatusBadRequest, "rel_path is required")
		return
	}

	var (
		trashID int64
		err     error
	)
	if body.DetachRedundant {
		trashID, err = s.cleanup.TrashDuplicateFileWithOptions(r.Context(), cleanup.TrashDuplicateOptions{
			RootID:          body.RootID,
			RelPath:         rel,
			DetachRedundant: true,
		})
	} else {
		err = s.cleanup.TrashDuplicateFile(r.Context(), body.RootID, rel)
	}
	if err != nil {
		switch {
		case errors.Is(err, cleanup.ErrDuplicateFileNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, cleanup.ErrDuplicateStillReferenced),
			errors.Is(err, cleanup.ErrLastAvailableCopy),
			errors.Is(err, cleanup.ErrRecentImportGuard),
			errors.Is(err, cleanup.ErrAlreadyRunning),
			errors.Is(err, cleanup.ErrMediaDirUnmounted):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, cleanup.ErrMediaDirUnset):
			writeError(w, http.StatusUnprocessableEntity, err.Error())
		default:
			if strings.Contains(err.Error(), "unsafe path") || strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "unknown library folder") {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			slog.Warn("duplicate file trash failed", "root_id", body.RootID, "rel_path", rel, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to move duplicate file to recycle bin")
		}
		return
	}

	_, _ = s.events.Publish(r.Context(), "cleanup.duplicate_trashed", map[string]any{
		"root_id":  body.RootID,
		"rel_path": rel,
		"trash_id": trashID,
	}, "cleanup", rel)
	writeJSON(w, http.StatusOK, map[string]any{
		"trashed":  true,
		"trash_id": trashID,
		"root_id":  body.RootID,
		"rel_path": rel,
	})
}

func (s *Server) handleAddCleanupDuplicateIgnore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PairKey string `json:"pair_key"`
		Note    string `json:"note"`
	}
	if !decodeStrict(w, r, 4<<10, &body) {
		return
	}
	entry, err := s.cleanup.AddDuplicateIgnore(r.Context(), body.PairKey, body.Note)
	if err != nil {
		if errors.Is(err, cleanup.ErrInvalidIgnoreKey) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to save duplicate ignore rule")
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleDeleteCleanupDuplicateIgnore(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "invalid ignore id")
		return
	}
	if err := s.cleanup.RemoveDuplicateIgnore(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, cleanup.ErrInvalidIgnoreKey):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, cleanup.ErrIgnoreNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "failed to remove duplicate ignore rule")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
