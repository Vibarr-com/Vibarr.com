package api

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/requests"
)

const (
	defaultHealthScanLimit = 40
	maxHealthScanLimit     = 150

	speedTestDefaultBytes = 2097152 // 2 MiB
	speedTestMinBytes     = 262144  // 256 KiB
	speedTestMaxBytes     = 8388608 // 8 MiB
	speedTestChunkBytes   = 32768
)

type issueReplaceTracker struct {
	mu      sync.Mutex
	closed  bool
	cancels map[uint64]context.CancelFunc
	nextID  uint64
	wg      sync.WaitGroup
}

var serverIssueReplaceTrackers sync.Map // map[*Server]*issueReplaceTracker

func (s *Server) issueReplaceRunner() *issueReplaceTracker {
	if existing, ok := serverIssueReplaceTrackers.Load(s); ok {
		return existing.(*issueReplaceTracker)
	}
	created := &issueReplaceTracker{
		cancels: make(map[uint64]context.CancelFunc),
	}
	actual, _ := serverIssueReplaceTrackers.LoadOrStore(s, created)
	return actual.(*issueReplaceTracker)
}

func (s *Server) waitIssueReplaceJobs() {
	if s == nil {
		return
	}
	if existing, ok := serverIssueReplaceTrackers.Load(s); ok {
		existing.(*issueReplaceTracker).wg.Wait()
	}
}

func (s *Server) shutdownIssueReplaceJobs() {
	if s == nil {
		return
	}
	if existing, ok := serverIssueReplaceTrackers.Load(s); ok {
		tr := existing.(*issueReplaceTracker)
		tr.mu.Lock()
		tr.closed = true
		cancels := make([]context.CancelFunc, 0, len(tr.cancels))
		for _, c := range tr.cancels {
			cancels = append(cancels, c)
		}
		clear(tr.cancels)
		tr.mu.Unlock()
		for _, c := range cancels {
			c()
		}
		tr.wg.Wait()
	}
}

// resolveLibraryFile resolves a relative library path safely inside its configured root folder without leaking host paths.
func (s *Server) resolveLibraryFile(ctx context.Context, requestedRootID, rawRel string) (rel string, abs string, scope library.RootID, err error) {
	raw := strings.TrimSpace(rawRel)
	if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", "", "", errors.New("rel_path is required")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/") {
		if seg == ".." {
			return "", "", "", errors.New("path traversal is forbidden")
		}
	}
	rel = normalizeRelPath(raw)
	base := filepath.Base(rel)
	if player.IsWorkFile(base) {
		return "", "", "", errors.New("temporary work files cannot be scanned")
	}
	if !player.IsVideoExt(filepath.Ext(base)) {
		return "", "", "", errors.New("unsupported video file extension")
	}

	reqRoot := strings.TrimSpace(requestedRootID)
	var rootDir string
	if s.library != nil {
		root, perr := s.library.PickRoot(ctx, reqRoot, rel)
		if perr == nil {
			if root.IsMain {
				rootDir = s.configuredMediaDirCtx(ctx)
			} else {
				rootDir = root.Path
				scope = root.ID
			}
		} else if errors.Is(perr, library.ErrRootRequired) {
			if candRoots, cerr := s.library.CatalogRoots(ctx, rel); cerr == nil {
				for _, rid := range candRoots {
					rf, rerr := s.library.RootOrMain(ctx, rid)
					if rerr != nil {
						continue
					}
					dir := rf.Path
					var sc library.RootID
					if rf.IsMain {
						dir = s.configuredMediaDirCtx(ctx)
					} else {
						sc = rf.ID
					}
					if candAbs, serr := player.SafeResolve(dir, rel); serr == nil {
						if fi, ferr := os.Stat(candAbs); ferr == nil && fi.Mode().IsRegular() {
							return rel, candAbs, sc, nil
						}
					}
				}
			}
		} else if reqRoot != "" && errors.Is(perr, library.ErrRootNotFound) {
			return "", "", "", errors.New("library folder not found")
		}
	}
	if rootDir == "" {
		rootDir = s.configuredMediaDirCtx(ctx)
	}
	abs, err = player.SafeResolve(rootDir, rel)
	if err != nil {
		return "", "", "", errors.New("media path is outside configured library root")
	}
	return rel, abs, scope, nil
}

func sanitizeInspectErrorMessage(err error, absPath string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if absPath != "" {
		msg = strings.ReplaceAll(msg, "file:"+absPath, "<file>")
		msg = strings.ReplaceAll(msg, absPath, "<file>")
	}
	msg = strings.TrimSpace(msg)
	if utf8.RuneCountInString(msg) > 400 {
		runes := []rune(msg)
		msg = string(runes[:400])
	}
	return msg
}

func applyExpectedMinDuration(ins *media.InspectResult, expectedMinMinutes float64) {
	if ins == nil || expectedMinMinutes <= 0 || ins.DurationSeconds <= 0 {
		return
	}
	if (ins.DurationSeconds / 60.0) >= expectedMinMinutes {
		return
	}
	ins.Probe.VerifiedOK = false
	warn := fmt.Sprintf("Truncated or wrong file: duration %.1f min is below expected %.1f min", ins.DurationSeconds/60.0, expectedMinMinutes)
	for _, existing := range ins.Probe.Warnings {
		if existing == warn {
			return
		}
	}
	ins.Probe.Warnings = append(ins.Probe.Warnings, warn)
}

func detectMediaDefect(ins *media.InspectResult, inspErr error, absPath string) (category, description string, maxAudioDur float64) {
	if inspErr != nil {
		cleanErr := sanitizeInspectErrorMessage(inspErr, absPath)
		if cleanErr == "" {
			cleanErr = "Unreadable, empty, or corrupt media container"
		}
		return "corrupt_file", cleanErr, 0
	}
	if ins == nil || len(ins.Video) == 0 || ins.DurationSeconds <= 0 {
		return "corrupt_file", "No playable video stream or zero duration", 0
	}
	if len(ins.Audio) == 0 {
		return "missing_audio", "No audio track detected in container", 0
	}
	for _, a := range ins.Audio {
		if a.DurationSeconds > maxAudioDur {
			maxAudioDur = a.DurationSeconds
		}
	}
	if ins.DurationSeconds > 180 && maxAudioDur > 30 && maxAudioDur < ins.DurationSeconds*0.75 {
		return "corrupt_file", "Audio stream cuts off significantly earlier than video — possible truncated file", maxAudioDur
	}
	if !ins.Probe.VerifiedOK {
		cat := "wrong_media"
		for _, w := range ins.Probe.Warnings {
			lw := strings.ToLower(w)
			if strings.Contains(lw, "truncated") || strings.Contains(lw, "no playable video") {
				cat = "corrupt_file"
				break
			}
		}
		desc := strings.TrimSpace(strings.Join(ins.Probe.Warnings, "; "))
		if desc == "" {
			desc = "Media stream failed container verification checks"
		}
		return cat, desc, maxAudioDur
	}
	if ins.Video[0].HDR == "DV" && ins.Video[0].DVProfile == 5 {
		return "playback", "Dolby Vision Profile 5 lacks an HDR10 fallback layer and may render wrong colors on standard browsers and TVs", maxAudioDur
	}
	return "", "", maxAudioDur
}

func buildDiagnosticsPayload(rel string, ins *media.InspectResult, inspErr error, absPath, category, description string, maxAudioDur float64) (map[string]any, string) {
	now := time.Now().UTC().Format(time.RFC3339)
	diag := map[string]any{
		"healthy":    category == "",
		"rel_path":   rel,
		"checked_at": now,
	}
	if category != "" {
		diag["defect_category"] = category
		diag["defect_reason"] = description
	}
	if inspErr != nil {
		diag["error"] = sanitizeInspectErrorMessage(inspErr, absPath)
	} else if ins != nil {
		diag["container"] = ins.Container
		diag["duration_seconds"] = ins.DurationSeconds
		diag["size_bytes"] = ins.SizeBytes
		diag["verdict"] = ins.Verdict
		diag["video_streams"] = len(ins.Video)
		diag["audio_streams"] = len(ins.Audio)
		diag["subtitle_streams"] = len(ins.Subtitles)
		diag["verified_ok"] = ins.Probe.VerifiedOK
		if len(ins.Probe.Warnings) > 0 {
			warnings := ins.Probe.Warnings
			if len(warnings) > 8 {
				warnings = warnings[:8]
			}
			diag["warnings"] = warnings
		}
		if len(ins.Video) > 0 {
			v := ins.Video[0]
			diag["video_codec"] = v.Codec
			diag["width"] = v.Width
			diag["height"] = v.Height
			if v.HDR != "" {
				diag["hdr"] = v.HDR
			}
			if v.DVProfile > 0 {
				diag["dv_profile"] = v.DVProfile
			}
		}
		if maxAudioDur > 0 {
			diag["max_audio_duration_seconds"] = maxAudioDur
		}
	}
	raw, err := json.Marshal(diag)
	if err != nil || len(raw) > 4096 {
		fallback := map[string]any{
			"healthy":         category == "",
			"rel_path":        rel,
			"defect_category": category,
			"checked_at":      now,
		}
		raw, _ = json.Marshal(fallback)
		return fallback, string(raw)
	}
	return diag, string(raw)
}

// analyzeAndAutoFlagMediaFile inspects a media file on disk and upserts a deduplicated system media issue if defective.
func (s *Server) analyzeAndAutoFlagMediaFile(
	ctx context.Context,
	mediaType string,
	titleID, episodeID int64,
	titleName, absPath, relPath string,
	expectedMinMinutes float64,
) (*requests.MediaIssue, map[string]any, error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	rel := normalizeRelPath(relPath)
	tName := strings.TrimSpace(titleName)
	if tName == "" {
		tName = fallbackTitleFromPath(rel)
	}

	ins, inspErr := media.InspectFile(ctx, absPath, rel)
	if inspErr != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if strings.Contains(strings.ToLower(inspErr.Error()), "ffprobe not found") {
			return nil, nil, inspErr
		}
	} else {
		ins.RelPath = rel
		ins.Probe.Path = rel
		applyExpectedMinDuration(&ins, expectedMinMinutes)
	}

	var insPtr *media.InspectResult
	if inspErr == nil {
		insPtr = &ins
	}
	category, description, maxAudioDur := detectMediaDefect(insPtr, inspErr, absPath)
	diagMap, diagJSON := buildDiagnosticsPayload(rel, insPtr, inspErr, absPath, category, description, maxAudioDur)
	if category == "" {
		return nil, diagMap, nil
	}

	issue, created, err := s.requests.UpsertSystemIssue(ctx, requests.CreateIssueInput{
		MediaType:       mt,
		TitleID:         titleID,
		EpisodeID:       episodeID,
		RelPath:         rel,
		TitleName:       tName,
		Category:        category,
		Description:     description,
		Source:          "system",
		DiagnosticsJSON: diagJSON,
	})
	if err != nil {
		return nil, diagMap, err
	}
	diagMap["newly_flagged"] = created
	if created && s.events != nil {
		_, _ = s.events.Publish(ctx, "media.issue_reported", map[string]any{
			"id":       issue.ID,
			"title":    issue.TitleName,
			"category": issue.Category,
			"by":       "system",
			"source":   "system",
		}, "issue", strconv.FormatInt(issue.ID, 10))
	}
	return &issue, diagMap, nil
}

type mediaHealthFinding struct {
	IssueID      int64          `json:"issue_id"`
	NewlyFlagged bool           `json:"newly_flagged"`
	MediaType    string         `json:"media_type"`
	TitleID      int64          `json:"title_id"`
	EpisodeID    int64          `json:"episode_id,omitempty"`
	TitleName    string         `json:"title_name"`
	RelPath      string         `json:"rel_path"`
	Category     string         `json:"category"`
	Description  string         `json:"description"`
	Diagnostics  map[string]any `json:"diagnostics"`
}

// healthScanCursor remembers the last file checked, so each scan carries on where the previous
// one stopped and the whole library is covered before any file is checked again.
type healthScanCursor struct {
	mu        sync.Mutex
	started   bool
	updatedAt string
	mediaType string
	rowID     int64
}

var serverHealthScanCursors sync.Map // map[*Server]*healthScanCursor

func (s *Server) healthScanCursor() *healthScanCursor {
	v, _ := serverHealthScanCursors.LoadOrStore(s, &healthScanCursor{})
	return v.(*healthScanCursor)
}

const healthScanFilesSQL = `
	FROM (
		SELECT 'movie' AS media_type, sl.id AS row_id, t.id AS title_id, 0 AS episode_id,
		       COALESCE(t.title, '') AS title_name, '' AS ep_label,
		       sl.file_path AS file_path, COALESCE(sl.root_id, '') AS root_id, sl.updated_at AS updated_at
		FROM slots sl
		INNER JOIN titles t ON t.id = sl.title_id
		WHERE sl.status = 'available' AND sl.file_path != ''
		UNION ALL
		SELECT 'tv' AS media_type, ep.id AS row_id, t.id AS title_id, ep.id AS episode_id,
		       COALESCE(t.title, '') AS title_name,
		       printf('S%02dE%02d', COALESCE(ep.season_number, 0), COALESCE(ep.episode_number, 0)) AS ep_label,
		       ep.file_path AS file_path, COALESCE(ep.root_id, '') AS root_id, ep.updated_at AS updated_at
		FROM episodes ep
		INNER JOIN titles t ON t.id = ep.title_id
		WHERE ep.status = 'available' AND ep.file_path != ''
	)
	WHERE NOT ? OR updated_at < ? OR (updated_at = ? AND (media_type, row_id) > (?, ?))`

func (c *healthScanCursor) args() []any {
	return []any{c.started, c.updatedAt, c.updatedAt, c.mediaType, c.rowID}
}

type healthScanCandidate struct {
	mediaType string
	rowID     int64
	titleID   int64
	episodeID int64
	titleName string
	epLabel   string
	relPath   string
	rootID    string
	updatedAt string
}

// next returns the files after the cursor, starting over from the newest once the end is reached.
func (c *healthScanCursor) next(ctx context.Context, q *sql.DB, limit int) ([]healthScanCandidate, error) {
	for {
		rows, err := q.QueryContext(ctx, `
			SELECT media_type, row_id, title_id, episode_id, title_name, ep_label, file_path, root_id, updated_at`+
			healthScanFilesSQL+`
			ORDER BY updated_at DESC, media_type ASC, row_id ASC
			LIMIT ?`, append(c.args(), limit)...)
		if err != nil {
			return nil, err
		}
		var out []healthScanCandidate
		for rows.Next() {
			var f healthScanCandidate
			if err := rows.Scan(&f.mediaType, &f.rowID, &f.titleID, &f.episodeID, &f.titleName, &f.epLabel, &f.relPath, &f.rootID, &f.updatedAt); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out = append(out, f)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
		if len(out) > 0 || !c.started {
			return out, nil
		}
		c.started = false
	}
}

// handleScanMediaHealth serves POST /api/v1/issues/scan (owner only). "remaining" in the answer is
// how many files are left before the whole library has been covered.
func (s *Server) handleScanMediaHealth(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}
	limit := defaultHealthScanLimit
	if rawQ := strings.TrimSpace(r.URL.Query().Get("limit")); rawQ != "" {
		v, err := strconv.Atoi(rawQ)
		if err != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = v
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		rawBody, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if trimmed := strings.TrimSpace(string(rawBody)); trimmed != "" {
			var body struct {
				Limit *int `json:"limit"`
			}
			if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON payload")
				return
			}
			if body.Limit != nil {
				if *body.Limit <= 0 {
					writeError(w, http.StatusBadRequest, "limit must be a positive integer")
					return
				}
				limit = *body.Limit
			}
		}
	}
	if limit > maxHealthScanLimit {
		limit = maxHealthScanLimit
	}

	cursor := s.healthScanCursor()
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	candidates, err := cursor.next(r.Context(), s.db.ReadMain(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query library media files")
		return
	}

	scanned := 0
	healthy := 0
	missing := 0
	newlyFlagged := 0
	findings := make([]mediaHealthFinding, 0)

	checked := func(c healthScanCandidate) {
		cursor.started, cursor.updatedAt, cursor.mediaType, cursor.rowID = true, c.updatedAt, c.mediaType, c.rowID
	}
	for _, c := range candidates {
		if r.Context().Err() != nil {
			break
		}
		rel, abs, _, rerr := s.resolveLibraryFile(r.Context(), c.rootID, c.relPath)
		if rerr != nil {
			checked(c)
			continue
		}
		// An offline drive or a moved file says nothing about the file's health.
		if _, serr := os.Stat(abs); serr != nil {
			missing++
			checked(c)
			continue
		}
		displayTitle := strings.TrimSpace(c.titleName)
		if c.epLabel != "" && displayTitle != "" {
			displayTitle = displayTitle + " " + c.epLabel
		}
		scanned++
		issue, diagMap, aerr := s.analyzeAndAutoFlagMediaFile(r.Context(), c.mediaType, c.titleID, c.episodeID, displayTitle, abs, rel, 0)
		if aerr != nil {
			if errors.Is(aerr, requests.ErrOpenIssueCapHit) {
				checked(c)
				continue
			}
			if r.Context().Err() != nil {
				break
			}
			writeError(w, http.StatusBadRequest, sanitizeInspectErrorMessage(aerr, abs))
			return
		}
		checked(c)
		if issue == nil {
			healthy++
			continue
		}
		isNew, _ := diagMap["newly_flagged"].(bool)
		if isNew {
			newlyFlagged++
		}
		findings = append(findings, mediaHealthFinding{
			IssueID:      issue.ID,
			NewlyFlagged: isNew,
			MediaType:    issue.MediaType,
			TitleID:      issue.TitleID,
			EpisodeID:    issue.EpisodeID,
			TitleName:    issue.TitleName,
			RelPath:      issue.RelPath,
			Category:     issue.Category,
			Description:  issue.Description,
			Diagnostics:  diagMap,
		})
	}

	remaining := 0
	if err := s.db.ReadMain().QueryRowContext(r.Context(), "SELECT COUNT(*)"+healthScanFilesSQL, cursor.args()...).Scan(&remaining); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query library media files")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"remaining":     remaining,
		"scanned":       scanned,
		"healthy":       healthy,
		"missing":       missing,
		"newly_flagged": newlyFlagged,
		"total_flagged": len(findings),
		"flagged":       len(findings),
		"findings":      findings,
	})
}

func (s *Server) lookupIssueFileAndTarget(ctx context.Context, issue requests.MediaIssue) (mediaType string, titleID, slotID, episodeID int64, relPath, rootID string) {
	mediaType = issue.MediaType
	if mediaType != "tv" {
		mediaType = "movie"
	}
	titleID = issue.TitleID
	episodeID = issue.EpisodeID
	relPath = normalizeRelPath(issue.RelPath)
	readDB := s.db.ReadMain()

	// A title or episode removed since the report names nothing any more, so the path decides.
	gone := func(query string, id int64) bool {
		var exists bool
		err := readDB.QueryRowContext(ctx, query, id).Scan(&exists)
		return err == nil && !exists
	}
	if titleID > 0 && gone("SELECT EXISTS(SELECT 1 FROM titles WHERE id = ?)", titleID) {
		titleID = 0
	}
	if episodeID > 0 && gone("SELECT EXISTS(SELECT 1 FROM episodes WHERE id = ?)", episodeID) {
		episodeID = 0
	}
	namedTitle, namedEpisode := titleID, episodeID

	if relPath != "" {
		// The path only counts when it belongs to the title and episode the issue names.
		findEpisode := func() bool {
			return readDB.QueryRowContext(ctx, `
				SELECT id, title_id, COALESCE(root_id, '') FROM episodes
				WHERE file_path = ? AND (? = 0 OR title_id = ?) AND (? = 0 OR id = ?)
				ORDER BY id ASC LIMIT 1`,
				relPath, namedTitle, namedTitle, namedEpisode, namedEpisode,
			).Scan(&episodeID, &titleID, &rootID) == nil
		}
		findSlot := func() bool {
			return namedEpisode == 0 && readDB.QueryRowContext(ctx, `
				SELECT id, title_id, COALESCE(root_id, '') FROM slots
				WHERE file_path = ? AND (? = 0 OR title_id = ?)
				ORDER BY id ASC LIMIT 1`,
				relPath, namedTitle, namedTitle,
			).Scan(&slotID, &titleID, &rootID) == nil
		}
		found := false
		if mediaType == "tv" {
			found = findEpisode() || findSlot()
		} else {
			found = findSlot() || findEpisode()
		}
		if found {
			if slotID > 0 {
				mediaType = "movie"
			} else {
				mediaType = "tv"
			}
		} else {
			var ownedElsewhere bool
			_ = readDB.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM slots WHERE file_path = ?)
				    OR EXISTS(SELECT 1 FROM episodes WHERE file_path = ?)`,
				relPath, relPath,
			).Scan(&ownedElsewhere)
			if ownedElsewhere {
				relPath = ""
			}
		}
	}

	if episodeID > 0 {
		mediaType = "tv"
		var epRel, epRoot string
		var epTitleID int64
		if err := readDB.QueryRowContext(ctx,
			"SELECT title_id, COALESCE(file_path, ''), COALESCE(root_id, '') FROM episodes WHERE id = ?",
			episodeID,
		).Scan(&epTitleID, &epRel, &epRoot); err == nil {
			if titleID == 0 {
				titleID = epTitleID
			}
			if relPath == "" && epRel != "" {
				relPath = normalizeRelPath(epRel)
			}
			if rootID == "" {
				rootID = epRoot
			}
		}
	} else if slotID == 0 && titleID > 0 && mediaType == "movie" {
		var slRel, slRoot string
		if err := readDB.QueryRowContext(ctx,
			"SELECT id, COALESCE(file_path, ''), COALESCE(root_id, '') FROM slots WHERE title_id = ? ORDER BY id ASC LIMIT 1",
			titleID,
		).Scan(&slotID, &slRel, &slRoot); err == nil {
			if relPath == "" && slRel != "" {
				relPath = normalizeRelPath(slRel)
			}
			if rootID == "" {
				rootID = slRoot
			}
		}
	}
	return mediaType, titleID, slotID, episodeID, relPath, rootID
}

// handleVerifyMediaIssue serves POST /api/v1/issues/{id}/verify (owner only).
func (s *Server) handleVerifyMediaIssue(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid issue id")
		return
	}
	issue, err := s.requests.GetIssue(r.Context(), id)
	if err != nil {
		if errors.Is(err, requests.ErrIssueNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load media issue")
		return
	}

	_, _, _, _, relCandidate, rootID := s.lookupIssueFileAndTarget(r.Context(), issue)
	if relCandidate == "" {
		writeError(w, http.StatusBadRequest, "issue has no associated media file path")
		return
	}
	rel, abs, _, rerr := s.resolveLibraryFile(r.Context(), rootID, relCandidate)
	if rerr != nil {
		writeError(w, http.StatusBadRequest, rerr.Error())
		return
	}

	ins, inspErr := media.InspectFile(r.Context(), abs, rel)
	var insPtr *media.InspectResult
	if inspErr == nil {
		ins.RelPath = rel
		ins.Probe.Path = rel
		insPtr = &ins
	} else {
		ins = media.InspectResult{RelPath: rel}
	}

	category, description, maxAudioDur := detectMediaDefect(insPtr, inspErr, abs)
	healthy := category == ""
	_, diagJSON := buildDiagnosticsPayload(rel, insPtr, inspErr, abs, category, description, maxAudioDur)

	resolver := user.Username
	updated, uerr := s.requests.UpdateIssue(r.Context(), id, resolver, requests.UpdateIssueInput{
		DiagnosticsJSON: &diagJSON,
	})
	if uerr != nil {
		writeError(w, http.StatusInternalServerError, "failed to update issue diagnostics")
		return
	}

	resp := map[string]any{
		"healthy": healthy,
		"inspect": ins,
		"issue":   updated,
	}
	if !healthy {
		resp["defect_category"] = category
		resp["defect_reason"] = description
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleReplaceMediaIssue serves POST /api/v1/issues/{id}/replace (owner only).
// Existing files on disk are NEVER deleted before a replacement release imports cleanly.
func (s *Server) handleReplaceMediaIssue(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid issue id")
		return
	}
	issue, err := s.requests.GetIssue(r.Context(), id)
	if err != nil {
		if errors.Is(err, requests.ErrIssueNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load media issue")
		return
	}

	mediaType, titleID, slotID, episodeID, relPath, _ := s.lookupIssueFileAndTarget(r.Context(), issue)
	now := time.Now().UTC().Format(time.RFC3339)

	if titleID > 0 || episodeID > 0 || slotID > 0 {
		if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
			if titleID > 0 {
				if _, err := tx.ExecContext(r.Context(),
					"UPDATE titles SET monitored = 1, updated_at = ? WHERE id = ?",
					now, titleID,
				); err != nil {
					return err
				}
			}
			if episodeID > 0 {
				if _, err := tx.ExecContext(r.Context(),
					"UPDATE episodes SET monitored = 1, last_searched_at = '', updated_at = ? WHERE id = ?",
					now, episodeID,
				); err != nil {
					return err
				}
			}
			if slotID > 0 {
				if _, err := tx.ExecContext(r.Context(),
					"UPDATE slots SET last_searched_at = '', updated_at = ? WHERE id = ?",
					now, slotID,
				); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update monitoring status")
			return
		}
	}

	resolver := user.Username
	inProgress := "in_progress"
	note := "Replacement search triggered"
	updated, err := s.requests.UpdateIssue(r.Context(), id, resolver, requests.UpdateIssueInput{
		Status:         &inProgress,
		ResolutionNote: &note,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update issue status")
		return
	}

	searchTriggered := false
	if s.indexers != nil && titleID > 0 && (slotID > 0 || episodeID > 0) {
		if enabled, _, ierr := s.indexers.EnabledCount(r.Context()); ierr == nil && enabled > 0 {
			searchTriggered = true
			if s.jobs != nil {
				_, _ = s.jobs.Enqueue(
					r.Context(),
					"system.sweep",
					map[string]any{"source": "issue_replace", "issue_id": id},
					2,
					fmt.Sprintf("issue.replace:%d", id),
				)
			}
			s.launchAsyncReplacementSearch(mediaType, titleID, slotID, episodeID, relPath)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"issue":            updated,
		"search_triggered": searchTriggered,
	})
}

func (s *Server) launchAsyncReplacementSearch(mediaType string, titleID, slotID, episodeID int64, currentRelPath string) {
	if s == nil || s.hunt == nil || titleID <= 0 {
		return
	}
	runner := s.issueReplaceRunner()
	bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)

	runner.mu.Lock()
	if runner.closed {
		runner.mu.Unlock()
		cancel()
		return
	}
	runner.nextID++
	jobID := runner.nextID
	runner.cancels[jobID] = cancel
	runner.wg.Add(1)
	runner.mu.Unlock()

	curStem := strings.ToLower(strings.TrimSuffix(filepath.Base(currentRelPath), filepath.Ext(currentRelPath)))

	go func() {
		defer runner.wg.Done()
		defer func() {
			cancel()
			runner.mu.Lock()
			delete(runner.cancels, jobID)
			runner.mu.Unlock()
		}()

		if mediaType == "tv" && episodeID > 0 {
			out, err := s.hunt.SearchEpisode(bgCtx, titleID, episodeID, "")
			if err != nil {
				return
			}
			for _, cand := range out.Candidates {
				if !cand.Accepted || cand.Blocklisted {
					continue
				}
				if curStem != "" && strings.EqualFold(strings.TrimSpace(cand.ReleaseTitle), curStem) {
					continue
				}
				if _, gerr := s.hunt.GrabEpisode(bgCtx, titleID, episodeID, cand.ID, false); gerr == nil {
					return
				}
			}
			return
		}

		if slotID > 0 {
			out, err := s.hunt.SearchMovie(bgCtx, titleID, slotID)
			if err != nil {
				return
			}
			for _, cand := range out.Candidates {
				if !cand.Accepted || cand.Blocklisted {
					continue
				}
				if curStem != "" && strings.EqualFold(strings.TrimSpace(cand.ReleaseTitle), curStem) {
					continue
				}
				if _, gerr := s.hunt.GrabMovie(bgCtx, titleID, slotID, cand.ID, false); gerr == nil {
					return
				}
			}
		}
	}()
}

// handlePlayerSpeedTest serves GET /api/v1/player/speed-test (authenticated viewers).
// Streams deterministic non-compressible pseudo-random bytes so viewers can measure connection throughput in one tap.
func (s *Server) handlePlayerSpeedTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := mustUser(w, r); !ok {
		return
	}
	totalBytes := speedTestDefaultBytes
	if raw := strings.TrimSpace(r.URL.Query().Get("bytes")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bytes must be an integer")
			return
		}
		totalBytes = parsed
	}
	if totalBytes < speedTestMinBytes {
		totalBytes = speedTestMinBytes
	}
	if totalBytes > speedTestMaxBytes {
		totalBytes = speedTestMaxBytes
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(totalBytes))
	w.WriteHeader(http.StatusOK)

	var buf [speedTestChunkBytes]byte
	state := uint64(0x9e3779b97f4a7c15)
	remaining := totalBytes
	for remaining > 0 {
		if r.Context().Err() != nil {
			return
		}
		chunk := speedTestChunkBytes
		if remaining < chunk {
			chunk = remaining
		}
		fullWords := chunk &^ 7
		for i := 0; i < fullWords; i += 8 {
			state += 0x9e3779b97f4a7c15
			z := state
			z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
			z = (z ^ (z >> 27)) * 0x94d049bb133111eb
			z = z ^ (z >> 31)
			binary.LittleEndian.PutUint64(buf[i:i+8], z)
		}
		if fullWords < chunk {
			state += 0x9e3779b97f4a7c15
			z := state
			z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
			z = (z ^ (z >> 27)) * 0x94d049bb133111eb
			z = z ^ (z >> 31)
			var tail [8]byte
			binary.LittleEndian.PutUint64(tail[:], z)
			copy(buf[fullWords:chunk], tail[:chunk-fullWords])
		}
		n, err := w.Write(buf[:chunk])
		if err != nil {
			return
		}
		remaining -= n
	}
}

type userShowPrefs struct {
	UserID        int64   `json:"user_id"`
	TitleID       int64   `json:"title_id"`
	AudioLang     string  `json:"audio_lang"`
	AudioTrack    int     `json:"audio_track"`
	SubtitleKey   string  `json:"subtitle_key"`
	SubtitleLang  string  `json:"subtitle_lang"`
	PlaybackSpeed float64 `json:"playback_speed"`
	AudioBoost    string  `json:"audio_boost"`
	UpdatedAt     string  `json:"updated_at"`
	Exists        bool    `json:"exists"`
}

func cleanShowPrefText(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if utf8.RuneCountInString(cleaned) > maxRunes {
		runes := []rune(cleaned)
		cleaned = string(runes[:maxRunes])
	}
	return cleaned
}

func normalizeAudioBoost(raw string) (string, error) {
	b := strings.ToLower(strings.TrimSpace(raw))
	switch b {
	case "", "off":
		return "off", nil
	case "dialogue", "night":
		return b, nil
	default:
		return "", errors.New("audio_boost must be off, dialogue, or night")
	}
}

// handleGetShowPrefs serves GET /api/v1/player/show-prefs?title_id=N.
func (s *Server) handleGetShowPrefs(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	titleID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("title_id")), 10, 64)
	if err != nil || titleID <= 0 {
		writeError(w, http.StatusBadRequest, "valid title_id is required")
		return
	}
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[titleID] {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	out := userShowPrefs{
		UserID:        user.ID,
		TitleID:       titleID,
		AudioTrack:    -1,
		PlaybackSpeed: 1.0,
		AudioBoost:    "off",
	}
	err = s.db.ReadMain().QueryRowContext(r.Context(),
		`SELECT audio_lang, audio_track, subtitle_key, subtitle_lang, playback_speed, audio_boost, updated_at
		 FROM user_show_prefs WHERE user_id = ? AND title_id = ?`,
		user.ID, titleID,
	).Scan(&out.AudioLang, &out.AudioTrack, &out.SubtitleKey, &out.SubtitleLang, &out.PlaybackSpeed, &out.AudioBoost, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load show preferences")
		return
	}
	out.Exists = true
	writeJSON(w, http.StatusOK, out)
}

// handlePutShowPrefs serves PUT /api/v1/player/show-prefs.
func (s *Server) handlePutShowPrefs(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		TitleID       int64    `json:"title_id"`
		AudioLang     string   `json:"audio_lang"`
		AudioTrack    *int     `json:"audio_track"`
		SubtitleKey   string   `json:"subtitle_key"`
		SubtitleLang  string   `json:"subtitle_lang"`
		PlaybackSpeed *float64 `json:"playback_speed"`
		AudioBoost    string   `json:"audio_boost"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	titleID := body.TitleID
	if titleID <= 0 {
		if qID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("title_id")), 10, 64); err == nil {
			titleID = qID
		}
	}
	if titleID <= 0 {
		writeError(w, http.StatusBadRequest, "valid title_id is required")
		return
	}
	if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[titleID] {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	audioTrack := -1
	if body.AudioTrack != nil {
		audioTrack = *body.AudioTrack
		if audioTrack < -1 {
			audioTrack = -1
		}
		if audioTrack > 256 {
			audioTrack = 256
		}
	}

	speed := 1.0
	if body.PlaybackSpeed != nil {
		rawSpeed := *body.PlaybackSpeed
		if math.IsNaN(rawSpeed) || math.IsInf(rawSpeed, 0) || rawSpeed <= 0 {
			writeError(w, http.StatusBadRequest, "playback_speed must be a positive finite number")
			return
		}
		if rawSpeed < 0.5 {
			rawSpeed = 0.5
		}
		if rawSpeed > 2.0 {
			rawSpeed = 2.0
		}
		speed = math.Round(rawSpeed*100) / 100
	}

	boost, err := normalizeAudioBoost(body.AudioBoost)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	audioLang := cleanShowPrefText(body.AudioLang, 32)
	subKey := cleanShowPrefText(body.SubtitleKey, 256)
	subLang := cleanShowPrefText(body.SubtitleLang, 32)
	now := time.Now().UTC().Format(time.RFC3339)

	var titleExists int
	if err := s.db.ReadMain().QueryRowContext(r.Context(),
		"SELECT EXISTS(SELECT 1 FROM titles WHERE id = ?)", titleID,
	).Scan(&titleExists); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify title")
		return
	}
	if titleExists == 0 {
		writeError(w, http.StatusNotFound, "title not found")
		return
	}

	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), `
			INSERT INTO user_show_prefs (
				user_id, title_id, audio_lang, audio_track, subtitle_key, subtitle_lang, playback_speed, audio_boost, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id, title_id) DO UPDATE SET
				audio_lang = excluded.audio_lang,
				audio_track = excluded.audio_track,
				subtitle_key = excluded.subtitle_key,
				subtitle_lang = excluded.subtitle_lang,
				playback_speed = excluded.playback_speed,
				audio_boost = excluded.audio_boost,
				updated_at = excluded.updated_at`,
			user.ID, titleID, audioLang, audioTrack, subKey, subLang, speed, boost, now,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save show preferences")
		return
	}

	writeJSON(w, http.StatusOK, userShowPrefs{
		UserID:        user.ID,
		TitleID:       titleID,
		AudioLang:     audioLang,
		AudioTrack:    audioTrack,
		SubtitleKey:   subKey,
		SubtitleLang:  subLang,
		PlaybackSpeed: speed,
		AudioBoost:    boost,
		UpdatedAt:     now,
		Exists:        true,
	})
}
