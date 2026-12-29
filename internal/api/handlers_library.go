package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/tv"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleDecisionProfiles(w http.ResponseWriter, r *http.Request) {
	list, err := s.profiles.ListAll(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load intent profiles")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDecisionEvaluate(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	var body struct {
		ProfileID  string                    `json:"profile_id"`
		Candidates []decision.CandidateInput `json:"candidates"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(body.Candidates) > decisionMaxCandidates {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("too many candidates (maximum %d)", decisionMaxCandidates))
		return
	}
	prof, ok := decision.Resolve(r.Context(), s.db, body.ProfileID)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown profile_id")
		return
	}
	ranked := decision.Rank(body.Candidates, prof)
	writeJSON(w, http.StatusOK, map[string]any{
		"profile":  prof,
		"verdicts": ranked,
	})
}

func (s *Server) handleListMovies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	opts := movies.ListOptions{Search: q.Get("q"), OmitOverview: queryFlag(q, "compact")}
	user, _ := auth.UserFromContext(ctx)
	serveTitleList(w, r, listChunkSize, s.visibleTitleIDs(ctx, user), listSource[movies.Movie]{
		fetch: func(beforeID int64, limit int) ([]movies.Movie, error) {
			o := opts
			o.BeforeID, o.Limit = beforeID, limit
			return s.movies.ListMoviesPage(ctx, o)
		},
		page: func(limit, offset int) ([]movies.Movie, error) {
			o := opts
			o.Limit, o.Offset = limit, offset
			return s.movies.ListMoviesPage(ctx, o)
		},
		count: func() (int, error) { return s.movies.CountMovies(ctx, opts) },
		id:    func(m movies.Movie) int64 { return m.ID },
	}, "failed to list movies")
}

func (s *Server) handleGetMovie(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[id] {
		writeError(w, http.StatusNotFound, "movie not found")
		return
	}
	m, err := s.movies.GetMovie(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "movie not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load movie")
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// searchableTitle returns the English title and year that release names use, or the given ones when
// they cannot be looked up.
func (s *Server) searchableTitle(ctx context.Context, mediaType string, tmdbID int64, title string, year int) (string, int) {
	if tmdbID <= 0 || s.requests == nil || s.requests.LookupTitle == nil {
		return title, year
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	name, released, ok, err := s.requests.LookupTitle(ctx, mediaType, tmdbID)
	if name = strings.TrimSpace(name); err != nil || !ok || name == "" {
		return title, year
	}
	if released > 0 {
		year = released
	}
	return name, year
}

func (s *Server) handleAddMovie(w http.ResponseWriter, r *http.Request) {
	var body struct {
		movies.AddMovieInput
		RootID string `json:"root_id"`
		Search bool   `json:"search"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in := body.AddMovieInput
	if len(in.Slots) > movies.MaxSlotsPerMovie {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("at most %d slots are allowed per movie", movies.MaxSlotsPerMovie))
		return
	}
	if !s.checkNewTitleRoot(w, r, body.RootID, "movie") {
		return
	}
	for _, sl := range in.Slots {
		if !s.profileKnown(r.Context(), sl.Profile) {
			writeError(w, http.StatusBadRequest, "unknown profile: "+strings.TrimSpace(sl.Profile))
			return
		}
	}
	in.Title, in.Year = s.searchableTitle(r.Context(), "movie", in.TMDBID, in.Title, in.Year)
	created, err := s.movies.AddMovie(r.Context(), in)
	if err != nil {
		var dup *movies.ErrDuplicateMovie
		if errors.As(err, &dup) {
			writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "code": "duplicate_movie", "existing_id": dup.ExistingID})
			return
		}
		if errors.Is(err, movies.ErrDuplicateSlotLabel) {
			writeJSON(w, http.StatusConflict, map[string]string{"detail": err.Error(), "code": "duplicate_slot_label"})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.assignCreatedTitle(r.Context(), created.ID, body.RootID)
	_, _ = s.events.Publish(r.Context(), "movie.added", map[string]any{"title": created.Title, "slots": len(created.Slots)}, "movie", strconv.FormatInt(created.ID, 10))
	if body.Search {
		s.requestApprovedAsync("movie", created.ID, true)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleAddMovieSlot(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	var in movies.SlotInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if !s.profileKnown(r.Context(), in.Profile) {
		writeError(w, http.StatusBadRequest, "unknown profile: "+strings.TrimSpace(in.Profile))
		return
	}
	slot, err := s.movies.AddSlot(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "movie not found")
			return
		}
		if errors.Is(err, movies.ErrDuplicateSlotLabel) {
			writeJSON(w, http.StatusConflict, map[string]string{"detail": err.Error(), "code": "duplicate_slot_label"})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "movie.slot_added", map[string]any{"movie_id": id, "label": slot.Label}, "movie", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusCreated, slot)
}

func (s *Server) handlePatchMovieSlot(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	slotID, err := strconv.ParseInt(r.PathValue("slotId"), 10, 64)
	if err != nil || slotID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid slot id")
		return
	}
	var patch movies.SlotPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if patch.Profile != nil && !s.profileKnown(r.Context(), *patch.Profile) {
		writeError(w, http.StatusBadRequest, "unknown profile: "+strings.TrimSpace(*patch.Profile))
		return
	}
	slot, err := s.movies.UpdateSlot(r.Context(), id, slotID, patch)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "slot not found")
			return
		}
		if errors.Is(err, movies.ErrDuplicateSlotLabel) {
			writeJSON(w, http.StatusConflict, map[string]string{"detail": err.Error(), "code": "duplicate_slot_label"})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "movie.slot_updated", map[string]any{"movie_id": id, "slot_id": slot.ID, "profile": slot.Profile, "edition": slot.Edition}, "movie", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, slot)
}

// titleDeleteContext keeps the title delete running when the caller goes away after its files
// were already moved to the recycle bin.
func titleDeleteContext(r *http.Request, files *cleanup.TitleFilesResult) context.Context {
	if filesMoved(files) > 0 {
		return context.WithoutCancel(r.Context())
	}
	return r.Context()
}

// writeTitleDeleteFailed answers a failed title delete and says so when files were already moved.
func writeTitleDeleteFailed(w http.ResponseWriter, files *cleanup.TitleFilesResult, detail string) {
	if filesMoved(files) == 0 {
		writeError(w, http.StatusInternalServerError, detail)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"error":  "title_delete_failed",
		"detail": "The title was kept, but its files were moved to the recycle bin. Delete it again to finish, or restore the files from the recycle bin.",
		"files":  files,
	})
}

func (s *Server) handleDeleteMovie(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid movie id")
		return
	}
	files, ok := s.trashTitleFilesIfAsked(w, r, id, "movie")
	if !ok {
		return
	}
	if err := s.movies.DeleteMovie(titleDeleteContext(r, files), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "movie not found")
			return
		}
		if filesMoved(files) > 0 && s.cleanup != nil {
			s.cleanup.KeepTrashedTitleFiles(r.Context(), id)
		}
		writeTitleDeleteFailed(w, files, "failed to delete movie")
		return
	}
	s.invalidateWatchIndex()
	_, _ = s.events.Publish(r.Context(), "movie.deleted", map[string]any{"movie_id": id, "files_moved": filesMoved(files)}, "movie", strconv.FormatInt(id, 10))
	writeDeleted(w, files)
}

func (s *Server) handleSearchMovies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	// Kid profiles are allowlist-first here as in Discover: nothing outside their list is looked up
	// or returned.
	user, _ := auth.UserFromContext(r.Context())
	kid := user != nil && user.Role == "kid"
	if kid && len(s.auth.AllowedKeysForKid(r.Context(), user.ID)) == 0 {
		writeJSON(w, http.StatusOK, []metadata.MovieSearchHit{})
		return
	}
	hits, err := s.meta.SearchMovies(r.Context(), q)
	if errors.Is(err, metadata.ErrSearchTooLong) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.Warn("movie search failed", "err", err)
		}
		writeError(w, http.StatusBadGateway, "metadata provider unavailable")
		return
	}
	if kid {
		hits = s.filterBlacklisted(r, hits)
	}
	writeJSON(w, http.StatusOK, hits)
}

func (s *Server) handleListTV(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	opts := tv.ListOptions{Search: q.Get("q"), Summary: queryFlag(q, "summary"), OmitOverview: queryFlag(q, "compact")}
	chunk := tvFullListChunk
	if opts.Summary {
		chunk = listChunkSize
	}
	user, _ := auth.UserFromContext(ctx)
	serveTitleList(w, r, chunk, s.visibleTitleIDs(ctx, user), listSource[tv.Series]{
		fetch: func(beforeID int64, limit int) ([]tv.Series, error) {
			o := opts
			o.BeforeID, o.Limit = beforeID, limit
			return s.tv.ListSeriesPage(ctx, o)
		},
		page: func(limit, offset int) ([]tv.Series, error) {
			o := opts
			o.Limit, o.Offset = limit, offset
			return s.tv.ListSeriesPage(ctx, o)
		},
		count: func() (int, error) { return s.tv.CountSeries(ctx, opts) },
		id:    func(sr tv.Series) int64 { return sr.ID },
	}, "failed to list tv series")
}

func (s *Server) handleGetTV(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[id] {
		writeError(w, http.StatusNotFound, "series not found")
		return
	}
	sr, err := s.tv.GetSeries(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "series not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load series")
		return
	}
	writeJSON(w, http.StatusOK, sr)
}

func (s *Server) handleAddTV(w http.ResponseWriter, r *http.Request) {
	var body struct {
		tv.AddSeriesInput
		RootID string `json:"root_id"`
		Search bool   `json:"search"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	in := body.AddSeriesInput
	if !s.checkNewTitleRoot(w, r, body.RootID, "tv") {
		return
	}
	if strings.TrimSpace(in.Profile) != "" && !s.profileKnown(r.Context(), in.Profile) {
		writeError(w, http.StatusBadRequest, "unknown profile: "+strings.TrimSpace(in.Profile))
		return
	}
	in.Title, in.Year = s.searchableTitle(r.Context(), "tv", in.TMDBID, in.Title, in.Year)
	created, err := s.tv.AddSeries(r.Context(), in)
	if err != nil {
		var dup *tv.ErrDuplicateSeries
		if errors.As(err, &dup) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"code":        "duplicate_series",
				"detail":      "series already in library",
				"existing_id": dup.ExistingID,
			})
			return
		}
		if errors.Is(err, tv.ErrTitleRequired) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "invalid series")
		return
	}
	s.assignCreatedTitle(r.Context(), created.ID, body.RootID)
	_, _ = s.events.Publish(r.Context(), "tv.added", map[string]any{"title": created.Title, "episodes": len(created.Episodes)}, "tv", strconv.FormatInt(created.ID, 10))
	if body.Search {
		s.requestApprovedAsync("tv", created.ID, created.TMDBID > 0)
	} else if created.TMDBID > 0 {
		s.tvSyncAsync(created.ID)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handlePatchTVProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series id")
		return
	}
	var body struct {
		Profile string `json:"profile"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	prof := strings.TrimSpace(body.Profile)
	if prof == "" || !s.profileKnown(r.Context(), prof) {
		writeError(w, http.StatusBadRequest, "unknown profile: "+prof)
		return
	}
	updated, err := s.tv.UpdateProfile(r.Context(), id, prof)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "series not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "tv.profile_updated", map[string]any{"series_id": id, "profile": updated.Profile}, "tv", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteTV(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid tv id")
		return
	}
	files, ok := s.trashTitleFilesIfAsked(w, r, id, "tv")
	if !ok {
		return
	}
	if err := s.tv.DeleteSeries(titleDeleteContext(r, files), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "series not found")
			return
		}
		if filesMoved(files) > 0 && s.cleanup != nil {
			s.cleanup.KeepTrashedTitleFiles(r.Context(), id)
		}
		writeTitleDeleteFailed(w, files, "failed to delete series")
		return
	}
	s.invalidateWatchIndex()
	writeDeleted(w, files)
}

func (s *Server) handleImportApp(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	at, baseURL, apiKey, err := s.apps.GetWithKey(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "app instance not found")
		return
	}
	rep, err := s.bridge.Migrate(r.Context(), bridge.MigrateInput{App: at, BaseURL: baseURL, APIKey: apiKey})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "bridge.imported", map[string]any{"app": at, "imported": rep.Imported}, "bridge", at)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleScannerScan(w http.ResponseWriter, r *http.Request) {
	if !s.scanMu.TryLock() {
		writeError(w, http.StatusConflict, "a media scan is already running")
		return
	}
	defer s.scanMu.Unlock()

	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var body struct {
		SubPath         string `json:"sub_path"`
		IncludeCreators bool   `json:"include_creators"`
		MaxDepth        int    `json:"max_depth"`
		MaxFiles        int    `json:"max_files"`
		Offline         bool   `json:"offline"`
		RootID          string `json:"root_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	root, target, ok := s.scanTarget(w, r, body.RootID)
	if !ok {
		return
	}
	cands, stats, err := scanner.Walk(r.Context(), root, scanner.WalkOptions{
		SubPath:         body.SubPath,
		IncludeCreators: body.IncludeCreators,
		MaxDepth:        body.MaxDepth,
		MaxFiles:        body.MaxFiles,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	existing := scanner.QueryExistingPathsIn(r.Context(), s.db, target)
	for i := range cands {
		if existing[scanner.PathKey(cands[i].RelPath)] {
			cands[i].AlreadyImported = true
			stats.AlreadyImported++
		}
	}

	var matcher scanner.Matcher = scanner.TMDBMatcher{Client: s.meta}
	tmdbStatus := scanner.MatchCandidates(r.Context(), cands, matcher, body.Offline)

	writeJSON(w, http.StatusOK, map[string]any{
		"media_dir":   root,
		"root_id":     target.ID,
		"tmdb_status": tmdbStatus,
		"stats":       stats,
		"items":       cands,
	})
}

func (s *Server) handleScannerImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2*1024*1024)
	var body struct {
		Items  []scanner.ImportItem `json:"items"`
		RootID string               `json:"root_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(body.Items) > 1000 {
		writeError(w, http.StatusRequestEntityTooLarge, "maximum 1000 items per import request")
		return
	}
	root, target, ok := s.scanTarget(w, r, body.RootID)
	if !ok {
		return
	}
	res, err := scanner.ImportInto(r.Context(), s.db, s.meta, root, target, body.Items)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if res.Imported > 0 || res.Updated > 0 {
		s.invalidateWatchIndex()
		_, _ = s.events.Publish(r.Context(), "media.imported", map[string]any{
			"imported": res.Imported,
			"updated":  res.Updated,
			"skipped":  len(res.Skipped),
		}, "scanner", "import")
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListCleanupRules(w http.ResponseWriter, r *http.Request) {
	list, err := s.cleanup.ListRules(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateCleanupRule(w http.ResponseWriter, r *http.Request) {
	var in cleanup.CreateRuleInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// New rules via API always start in dry-run safety mode (owner can switch via PATCH + confirm_live)
	dry := true
	in.DryRun = &dry
	created, err := s.cleanup.CreateRule(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateCleanupRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	var in cleanup.UpdateRuleInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	updated, err := s.cleanup.UpdateRule(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "rule not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteCleanupRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	if err := s.cleanup.DeleteRule(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "rule not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handlePreviewCleanupRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	run, items, err := s.cleanup.Preview(r.Context(), id, "manual", user.ID)
	if err != nil {
		if errors.Is(err, cleanup.ErrAlreadyRunning) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "rule not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "items": items})
}

func (s *Server) handleApplyCleanupRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	var body struct {
		PreviewRunID int64  `json:"preview_run_id"`
		Confirm      string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Confirm != "DELETE" {
		writeError(w, http.StatusBadRequest, "confirm must equal \"DELETE\"")
		return
	}
	if body.PreviewRunID <= 0 {
		writeError(w, http.StatusBadRequest, "preview_run_id is required")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	run, err := s.cleanup.Apply(r.Context(), id, body.PreviewRunID, "manual", user.ID)
	if err != nil {
		switch {
		case errors.Is(err, cleanup.ErrDryRun), errors.Is(err, cleanup.ErrAlreadyRunning):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "rule not found")
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	_, _ = s.events.Publish(r.Context(), "cleanup.applied", map[string]any{
		"rule_id":         id,
		"deleted":         run.Deleted,
		"bytes_reclaimed": run.BytesReclaimed,
	}, "cleanup", strconv.FormatInt(run.ID, 10))
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleListCleanupRuns(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 100 {
		limit = l
	}
	runs, err := s.cleanup.ListRuns(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) handleListCleanupRunItems(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid run id")
		return
	}
	items, err := s.cleanup.ListRunItems(r.Context(), id, r.URL.Query().Get("action"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleSetTitlePinned(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid title id")
		return
	}
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	pinnedAt, err := s.cleanup.SetPinnedAt(r.Context(), id, body.Pinned, user.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "title not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "title.pinned", map[string]any{
		"title_id":  id,
		"pinned":    body.Pinned,
		"pinned_at": pinnedAt,
	}, "title", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "pinned": body.Pinned, "pinned_at": pinnedAt})
}
