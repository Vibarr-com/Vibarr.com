package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/indexers"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	list, err := s.jobs.List(r.Context(), 50)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list jobs")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleEnqueueJob(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind           string         `json:"kind"`
		Payload        map[string]any `json:"payload"`
		Priority       int            `json:"priority"`
		IdempotencyKey string         `json:"idempotency_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Kind == "" {
		writeError(w, http.StatusBadRequest, "kind is required")
		return
	}
	if !allowedManualJobKinds[body.Kind] {
		writeError(w, http.StatusForbidden, "job kind is not allowed via manual jobs endpoint")
		return
	}
	job, err := s.jobs.Enqueue(r.Context(), body.Kind, body.Payload, body.Priority, body.IdempotencyKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to enqueue job")
		return
	}
	_, _ = s.events.Publish(r.Context(), "job.queued", map[string]any{"job_id": job.ID, "kind": job.Kind}, "job", strconv.FormatInt(job.ID, 10))
	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) handleIndexerPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, indexers.BuiltinPresets())
}

func (s *Server) handleTestIndexerFeed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Protocol string `json:"protocol"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := s.indexers.TestFeed(r.Context(), body.Protocol, body.BaseURL, body.APIKey)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListIndexers(w http.ResponseWriter, r *http.Request) {
	list, err := s.indexers.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list indexers")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleAddIndexer(w http.ResponseWriter, r *http.Request) {
	var in indexers.AddIndexerInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	created, err := s.indexers.Add(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "indexer.added", map[string]any{"name": created.Name, "protocol": created.Protocol}, "indexer", strconv.FormatInt(created.ID, 10))
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleTestIndexer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid indexer id")
		return
	}
	ix, err := s.indexers.Test(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "indexer not found")
		return
	}
	writeJSON(w, http.StatusOK, ix)
}

func (s *Server) handleDeleteIndexer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid indexer id")
		return
	}
	if err := s.indexers.Delete(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "indexer not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleSearchIndexers(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string `json:"query"`
		ProfileID string `json:"profile_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	results, verdicts, err := s.indexers.SearchAll(r.Context(), body.Query, body.ProfileID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Scrub embedded indexer apikey/passkey query parameters from returned search links so
	// write-only indexer credentials never leak back over HTTP API responses.
	safeResults := make([]indexers.SearchResult, len(results))
	for i, res := range results {
		res.Link = downloads.RedactString(res.Link)
		safeResults[i] = res
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results":  safeResults,
		"verdicts": verdicts,
	})
}

func (s *Server) handleListDownloadClients(w http.ResponseWriter, r *http.Request) {
	list, err := s.downloads.ListClients(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list download clients")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleListDownloadClientCategories(w http.ResponseWriter, r *http.Request) {
	cats := s.downloads.ListClientCategories(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"categories": cats})
}

func (s *Server) handleAddDownloadClient(w http.ResponseWriter, r *http.Request) {
	var in downloads.AddClientInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	created, err := s.downloads.AddClient(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "download_client.added", map[string]any{"name": created.Name, "kind": created.Kind}, "download_client", strconv.FormatInt(created.ID, 10))
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleTestDownloadClientDraft(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in downloads.AddClientInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := s.downloads.TestClientDraft(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePatchDownloadClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid client id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in downloads.PatchClientInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	updated, err := s.downloads.PatchClient(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "download client not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "download_client.updated", map[string]any{"id": updated.ID, "name": updated.Name, "kind": updated.Kind}, "download_client", strconv.FormatInt(updated.ID, 10))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteDownloadClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid client id")
		return
	}
	if err := s.downloads.DeleteClient(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "download client not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleListDownloads(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	q := r.URL.Query()
	filter := downloads.ListFilter{Search: q.Get("q")}
	for _, st := range strings.Split(q.Get("state"), ",") {
		if st = strings.TrimSpace(st); st != "" {
			filter.States = append(filter.States, st)
		}
	}
	page, paged, ok := parsePageRequest(q)
	if !ok {
		writeError(w, http.StatusBadRequest, "limit must be a positive number and offset must not be negative")
		return
	}
	if !paged && filter.Search == "" && len(filter.States) == 0 {
		// The original contract: the newest 50 as a bare array.
		list, err := s.downloads.ListDownloads(r.Context(), 50)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list downloads")
			return
		}
		writeJSON(w, http.StatusOK, downloadsForViewer(r, list))
		return
	}
	if !paged {
		page.Limit = defaultPageSize
	}
	list, err := s.downloads.ListDownloadsPage(r.Context(), filter, page.Limit, page.Offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list downloads")
		return
	}
	total, err := s.downloads.CountDownloads(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list downloads")
		return
	}
	writePagedList(w, downloadsForViewer(r, list), total, page)
}

func (s *Server) handleCreateDownload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReleaseTitle string `json:"release_title"`
		Protocol     string `json:"protocol"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	item, err := s.downloads.CreateDownload(downloads.WithGrabSource(r.Context(), "api"), body.ReleaseTitle, body.Protocol)
	if err != nil {
		if writeTorrentKillSwitchError(w, err) {
			return
		}
		if errors.Is(err, downloads.ErrReleaseBlocklisted) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": err.Error(), "code": "blocklisted"})
			return
		}
		if errors.Is(err, downloads.ErrDuplicateDownload) {
			var de *downloads.DuplicateError
			existingID := int64(0)
			if errors.As(err, &de) {
				existingID = de.ExistingID
			}
			writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "code": "duplicate_download", "existing_id": existingID})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "download."+item.State, map[string]any{"id": item.ID, "release": item.ReleaseTitle}, "download", strconv.FormatInt(item.ID, 10))
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleTransitionDownload(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid download id")
		return
	}
	var body struct {
		NextState string `json:"next_state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.NextState == "imported" {
		writeError(w, http.StatusBadRequest, "use the import action")
		return
	}
	item, err := s.downloads.Transition(r.Context(), id, body.NextState)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "download."+item.State, map[string]any{"id": item.ID, "state": item.State}, "download", strconv.FormatInt(item.ID, 10))
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handlePatchIndexer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid indexer id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in indexers.PatchIndexerInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	updated, err := s.indexers.Patch(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "indexer not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAppsQueue(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	snap := s.pollUnifiedQueueSnapshot(r.Context(), force)

	appItems := make([]apps.AppQueueItem, len(snap.appItems))
	copy(appItems, snap.appItems)
	clientItems := snap.clientItems

	// Cross-correlate Sonarr/Radarr downloadId with live downloader external_id (nzo_id / NZBID / torrent hash).
	byDL := make(map[string]downloads.LiveQueueItem, len(clientItems))
	for _, ci := range clientItems {
		if k := strings.ToLower(strings.TrimSpace(ci.ExternalID)); k != "" {
			byDL[k] = ci
		}
	}
	matched := 0
	warnings := 0
	for i := range appItems {
		if k := strings.ToLower(strings.TrimSpace(appItems[i].DownloadID)); k != "" {
			if ci, ok := byDL[k]; ok {
				appItems[i].DownloaderMatched = true
				appItems[i].DownloaderClient = ci.ClientName
				appItems[i].DownloaderState = ci.State
				appItems[i].DownloaderSpeedKBps = ci.SpeedKBps
				matched++
			}
		}
		if appItems[i].TrackedStatus == "warning" || appItems[i].TrackedStatus == "error" || len(appItems[i].StatusMessages) > 0 {
			warnings++
		}
	}
	allErrs := append([]string{}, snap.appErrs...)
	allErrs = append(allErrs, snap.clientErrs...)
	writeJSON(w, http.StatusOK, map[string]any{
		"app_items":    appItems,
		"client_items": clientItems,
		"summary": map[string]int{
			"app_queue_count":    len(appItems),
			"client_queue_count": len(clientItems),
			"matched_count":      matched,
			"warning_count":      warnings,
		},
		"errors": allErrs,
	})
}

func (s *Server) handleListBlocklist(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	q := r.URL.Query()
	page, paged, ok := parsePageRequest(q)
	if !ok {
		writeError(w, http.StatusBadRequest, "limit must be a positive number and offset must not be negative")
		return
	}
	where, args := "", []any{}
	if search := strings.TrimSpace(q.Get("q")); search != "" {
		where = " WHERE release_title LIKE ? " + db.LikeEscape
		args = append(args, db.ContainsPattern(search))
	}
	// Without limit/offset this keeps the original contract: the newest 100 as a bare array.
	limit, offset := 100, 0
	if paged {
		limit, offset = page.Limit, page.Offset
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	rows, err := s.db.Main.QueryContext(r.Context(),
		"SELECT id, release_title, indexer_name, media_type, reason, created_at FROM release_blocklist"+where+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load release blocklist")
		return
	}
	type bl struct {
		ID           int64  `json:"id"`
		ReleaseTitle string `json:"release_title"`
		IndexerName  string `json:"indexer_name"`
		MediaType    string `json:"media_type"`
		Reason       string `json:"reason"`
		CreatedAt    string `json:"created_at"`
	}
	out := []bl{}
	for rows.Next() {
		var b bl
		if rows.Scan(&b.ID, &b.ReleaseTitle, &b.IndexerName, &b.MediaType, &b.Reason, &b.CreatedAt) == nil {
			if !isOwner {
				b.IndexerName = ""
				b.Reason = ""
			}
			out = append(out, b)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load release blocklist")
		return
	}
	if !paged {
		writeJSON(w, http.StatusOK, out)
		return
	}
	var total int
	if err := s.db.Main.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM release_blocklist"+where, args...).Scan(&total); err != nil {
		writeError(w, http.StatusInternalServerError, "could not count release blocklist")
		return
	}
	writePagedList(w, out, total, page)
}

func (s *Server) handleAddBlocklist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReleaseTitle string `json:"release_title"`
		IndexerName  string `json:"indexer_name"`
		MediaType    string `json:"media_type"`
		Reason       string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.ReleaseTitle) == "" {
		writeError(w, http.StatusBadRequest, "release_title is required")
		return
	}
	if body.MediaType == "" {
		body.MediaType = "movie"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(),
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, ?, ?, ?, ?)",
			strings.TrimSpace(body.ReleaseTitle), strings.TrimSpace(body.IndexerName), body.MediaType, strings.TrimSpace(body.Reason), now)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "release_title": strings.TrimSpace(body.ReleaseTitle)})
}

func (s *Server) handleDeleteBlocklist(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var removed int64
	err = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), "DELETE FROM release_blocklist WHERE id = ?", id)
		if err != nil {
			return err
		}
		removed, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not remove the release from the blocklist")
		return
	}
	if removed == 0 {
		writeError(w, http.StatusNotFound, "blocklist entry not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleTestDownloadClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid client id")
		return
	}
	res, err := s.downloads.TestClient(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "client not found")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetSwaparrConfig(w http.ResponseWriter, r *http.Request) {
	s.registerQueueGuardReplacementHook()
	writeJSON(w, http.StatusOK, s.downloads.GetSwaparrConfig(r.Context()))
}

func (s *Server) handleGetQueueGuardConfig(w http.ResponseWriter, r *http.Request) {
	s.registerQueueGuardReplacementHook()
	writeJSON(w, http.StatusOK, map[string]any{
		"config":               s.downloads.GetSwaparrConfig(r.Context()),
		"builtin_blocked_exts": downloads.BuiltinBlockedExtensions(),
	})
}

func (s *Server) handleDeleteQueueGuardStrike(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid strike id")
		return
	}
	if err := s.downloads.DeleteSwaparrStrike(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "strike not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleQueueGuardMalwareCheck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Filename) == "" {
		writeError(w, http.StatusBadRequest, "filename is required")
		return
	}
	blocked, reason := s.downloads.IsBlockedByMalwareGuard(r.Context(), body.Filename)
	writeJSON(w, http.StatusOK, map[string]any{
		"filename": strings.TrimSpace(body.Filename),
		"blocked":  blocked,
		"reason":   reason,
	})
}

func (s *Server) handleSaveSwaparrConfig(w http.ResponseWriter, r *http.Request) {
	s.registerQueueGuardReplacementHook()
	var cfg downloads.SwaparrConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	saved, err := s.downloads.SaveSwaparrConfig(r.Context(), cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleListSwaparrStrikes(w http.ResponseWriter, r *http.Request) {
	if rejectKid(w, r) {
		return
	}
	strikes, err := s.downloads.ListSwaparrStrikes(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, strikes)
}

func (s *Server) handleSwaparrSweep(w http.ResponseWriter, r *http.Request) {
	s.registerQueueGuardReplacementHook()
	rep := s.downloads.RunSwaparrSweep(r.Context())
	if rep.Swapped > 0 {
		_, _ = s.events.Publish(r.Context(), "swaparr.swapped", map[string]any{"swapped": rep.Swapped, "stalled": rep.Stalled}, "swaparr", "sweep")
	}
	writeJSON(w, http.StatusOK, rep)
}

// registerQueueGuardReplacementHook wires automatic replacement release searches onto s.downloads
// once so both manual sweeps and background worker sweeps trigger bounded replacement hunts.
func (s *Server) registerQueueGuardReplacementHook() {
	if s == nil || s.downloads == nil || s.downloads.HasOnSwappedTargets() {
		return
	}
	s.downloads.SetOnSwappedTargets(s.searchSwappedReplacements)
}

func (s *Server) searchSwappedReplacements(ctx context.Context, targets []downloads.SwappedTarget) {
	if s == nil || s.hunt == nil || len(targets) == 0 {
		return
	}
	seenTitles := make(map[int64]bool, len(targets))
	searched := 0
	for _, tgt := range targets {
		if searched >= downloads.MaxSwappedReplacementSearches {
			break
		}
		if tgt.TitleID <= 0 || seenTitles[tgt.TitleID] {
			continue
		}
		seenTitles[tgt.TitleID] = true
		searched++
		hCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, _ = s.hunt.HuntTitle(hCtx, tgt.MediaType, tgt.TitleID, hunt.AutoHuntOptions{
			MaxItems: 1,
			Source:   "queue_guard_swap",
		})
		cancel()
	}
}
