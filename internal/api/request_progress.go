package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/recovery"
	"github.com/vibarr/vibarr/internal/requests"
)

const (
	// Adaptive Sonarr/Radarr queue cache TTL: 15s while external apps have active transfers,
	// 60s while idle so Vibarr never overloads Sonarr or Radarr.
	unifiedQueueActiveTTL = 15 * time.Second
	unifiedQueueIdleTTL   = 60 * time.Second
)

type unifiedQueueSnapshot struct {
	fetchedAt   time.Time
	ttl         time.Duration
	appItems    []apps.AppQueueItem
	appErrs     []string
	clientItems []downloads.LiveQueueItem
	clientErrs  []string
}

func (s *Server) invalidateUnifiedQueueCache() {
	s.queueSnapMu.Lock()
	s.queueSnapGen++
	s.queueSnap = unifiedQueueSnapshot{}
	s.queueSnapMu.Unlock()
}

// pollUnifiedQueueSnapshot coalesces concurrent status polls and caches Sonarr/Radarr + download-client
// queue snapshots adaptively (15s active, 60s idle) so many simultaneous browser tabs or family users
// never overwhelm upstream Sonarr/Radarr APIs.
func (s *Server) pollUnifiedQueueSnapshot(ctx context.Context, force bool) unifiedQueueSnapshot {
	repolled := false
	for {
		s.queueSnapMu.Lock()
		ttl := s.queueSnap.ttl
		if ttl <= 0 {
			ttl = unifiedQueueIdleTTL
		}
		if !force && !s.queueSnap.fetchedAt.IsZero() && time.Since(s.queueSnap.fetchedAt) < ttl {
			snap := s.queueSnap
			s.queueSnapMu.Unlock()
			return snap
		}
		if ch := s.queueSnapInFlight; ch != nil {
			s.queueSnapMu.Unlock()
			select {
			case <-ch:
				// The leader finished populating s.queueSnap; loop to read it.
				force = false
				continue
			case <-ctx.Done():
				s.queueSnapMu.Lock()
				snap := s.queueSnap
				s.queueSnapMu.Unlock()
				return snap
			}
		}
		done := make(chan struct{})
		s.queueSnapInFlight = done
		gen := s.queueSnapGen
		s.queueSnapMu.Unlock()

		// Use a decoupled bounded context so one caller canceling mid-request never aborts the shared poll.
		pollCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		var (
			wg          sync.WaitGroup
			appItems    []apps.AppQueueItem
			appErrs     []string
			clientItems []downloads.LiveQueueItem
			clientErrs  []string
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			if s.apps != nil && s.apps.HasEnabledQueueApps(pollCtx) {
				appItems, appErrs = s.apps.PollQueues(pollCtx)
			} else {
				appItems = []apps.AppQueueItem{}
				appErrs = []string{}
			}
		}()
		go func() {
			defer wg.Done()
			clientItems, clientErrs = s.downloads.PollLiveQueues(pollCtx)
		}()
		wg.Wait()
		cancel()

		nextTTL := unifiedQueueIdleTTL
		if len(appItems) > 0 || len(clientItems) > 0 {
			nextTTL = unifiedQueueActiveTTL
		}
		snap := unifiedQueueSnapshot{
			fetchedAt:   time.Now(),
			ttl:         nextTTL,
			appItems:    appItems,
			appErrs:     appErrs,
			clientItems: clientItems,
			clientErrs:  clientErrs,
		}
		s.queueSnapMu.Lock()
		stale := s.queueSnapGen != gen
		if !stale {
			s.queueSnap = snap
		}
		s.queueSnapInFlight = nil
		close(done)
		s.queueSnapMu.Unlock()
		if stale && !repolled && ctx.Err() == nil {
			repolled = true
			force = false
			continue
		}
		return snap
	}
}

// RequestProgress gives household users and owners real-time visibility into what happened
// after a request was approved: library readiness, live download percentage/speed/ETA,
// and correlated Sonarr/Radarr + download client state.
type RequestProgress struct {
	RequestID      int64    `json:"request_id"`
	TitleID        int64    `json:"title_id,omitempty"`
	MediaType      string   `json:"media_type,omitempty"`
	StreamReady    bool     `json:"stream_ready,omitempty"`
	Stage          string   `json:"stage"` // pending | denied | searching | queued | downloading | paused | unpacking | importing | warning | partial | available
	ProgressPct    float64  `json:"progress_pct"`
	SpeedKBps      float64  `json:"speed_kbps,omitempty"`
	ETASeconds     int64    `json:"eta_seconds,omitempty"`
	SizeMB         float64  `json:"size_mb,omitempty"`
	RemainingMB    float64  `json:"remaining_mb,omitempty"`
	ReadyCount     int      `json:"ready_count,omitempty"`
	TotalCount     int      `json:"total_count,omitempty"`
	Source         string   `json:"source,omitempty"`
	Detail         string   `json:"detail"`
	StatusMessages []string `json:"status_messages,omitempty"`
}

func foldMatchTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchesRequestTitleWithYear(reqTitle string, reqYear int, candTitle string) bool {
	rt := foldMatchTitle(reqTitle)
	ct := foldMatchTitle(candTitle)
	if rt == "" || ct == "" {
		return false
	}
	if len(rt) < 3 {
		// Short titles like "Up", "It", "Us" require exact match OR prefix immediately followed by the release year.
		if ct == rt {
			return true
		}
		if reqYear > 0 {
			yr := fmt.Sprintf("%d", reqYear)
			return strings.HasPrefix(ct, rt+yr)
		}
		return false
	}
	if ct == rt || titleIsWordPrefix(rt, candTitle) {
		return true
	}
	return reqYear > 0 && strings.HasPrefix(ct, rt+fmt.Sprintf("%d", reqYear))
}

// titleIsWordPrefix reports whether cand starts with the folded title and the title ends at a
// word boundary there, so "Her" matches "Her.2013.1080p" but not "Hercules" or "Brotherhood".
func titleIsWordPrefix(folded, cand string) bool {
	want := []rune(folded)
	i := 0
	for _, r := range strings.ToLower(cand) {
		alnum := unicode.IsLetter(r) || unicode.IsDigit(r)
		if i == len(want) {
			return !alnum
		}
		if !alnum {
			continue
		}
		if r != want[i] {
			return false
		}
		i++
	}
	return i == len(want)
}

// clientDownloadNamesRequest reports whether a download name is this very title. A longer name that
// only starts the same is another work, so the title has to be followed by its own year (one off is
// allowed, release dates differ by country; any year when the request has none), by its picture size
// when the name carries no year, or, for a show, by a season or an air date.
func clientDownloadNamesRequest(mediaType, title string, year int, cand string) bool {
	if !matchesRequestTitleWithYear(title, year, cand) {
		return false
	}
	folded := foldMatchTitle(title)
	if foldMatchTitle(cand) == folded {
		return true
	}
	rest := strings.ToLower(cand)
	for range folded {
		i := strings.IndexFunc(rest, isTitleRune)
		if i < 0 {
			return false
		}
		_, size := utf8.DecodeRuneInString(rest[i:])
		rest = rest[i+size:]
	}
	next := strings.FieldsFunc(rest, func(r rune) bool { return !isTitleRune(r) })
	if len(next) == 0 {
		return true
	}
	if y, err := strconv.Atoi(next[0]); err == nil {
		if year <= 0 && y >= 1880 && y <= time.Now().Year()+1 {
			return true
		}
		if year > 0 && y >= year-1 && y <= year+1 {
			return true
		}
	}
	if pictureSizeRe.MatchString(next[0]) {
		return true
	}
	return mediaType == "tv" && seasonMarkerRe.MatchString(strings.Join(next, " "))
}

var countryTagRe = regexp.MustCompile(` \([A-Z]{2}\)$`)

// appItemNamesRequest reports whether a connected app's queue entry is for this request.
func appItemNamesRequest(rq requests.MediaRequest, ai *apps.AppQueueItem) bool {
	if ai.MediaTitle != "" && clientDownloadNamesRequest(rq.MediaType, rq.Title, rq.Year, ai.MediaTitle) {
		return true
	}
	if clientDownloadNamesRequest(rq.MediaType, rq.Title, rq.Year, ai.Title) {
		return true
	}
	// Sonarr tells shows of one name apart by country, "The Office (US)", and older versions send no TMDB id.
	bare := countryTagRe.ReplaceAllString(ai.MediaTitle, "")
	return rq.MediaType == "tv" && bare != ai.MediaTitle && foldMatchTitle(bare) == foldMatchTitle(rq.Title) &&
		(rq.Year <= 0 || ai.Year <= 0 || (ai.Year >= rq.Year-1 && ai.Year <= rq.Year+1))
}

var pictureSizeRe = regexp.MustCompile(`^(480|576|720|1080|2160)[pi]$`)

var seasonMarkerRe = regexp.MustCompile(`^(s\d{1,4}(e\d+)*|e\d+|\d{1,2}x\d+|season|series|complete|\d{4} \d{2} \d{2})( |$)`)

func isTitleRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// requestedEpisodesSQL keeps the rows of episodes that a request asked for: its seasons or episodes, or
// all of them when it asked for the whole show. It takes the request id twice.
const requestedEpisodesSQL = `(NOT EXISTS (SELECT 1 FROM request_targets rt WHERE rt.request_id = ? AND rt.scope IN ('season', 'episode'))
	OR EXISTS (SELECT 1 FROM request_targets rt WHERE rt.request_id = ? AND rt.season_number = episodes.season_number
		AND (rt.scope = 'season' OR (rt.scope = 'episode' AND rt.episode_number = episodes.episode_number))))`

func (s *Server) lookupLibraryProgress(ctx context.Context, req requests.MediaRequest) (titleID int64, ready, total int) {
	if req.TMDBID > 0 {
		_ = s.db.Main.QueryRowContext(ctx,
			"SELECT id FROM titles WHERE media_type = ? AND tmdb_id = ? LIMIT 1",
			req.MediaType, req.TMDBID,
		).Scan(&titleID)
	}
	if titleID == 0 && strings.TrimSpace(req.Title) != "" {
		// Same name is not enough: a title with another TMDB id, or another year, is a different work.
		const sameWork = " AND (? = 0 OR COALESCE(tmdb_id, 0) = 0 OR tmdb_id = ?)"
		if req.Year > 0 {
			_ = s.db.Main.QueryRowContext(ctx,
				"SELECT id FROM titles WHERE media_type = ? AND lower(title) = lower(?) AND year IN (?, 0)"+sameWork+" ORDER BY year DESC, id DESC LIMIT 1",
				req.MediaType, strings.TrimSpace(req.Title), req.Year, req.TMDBID, req.TMDBID,
			).Scan(&titleID)
		} else {
			_ = s.db.Main.QueryRowContext(ctx,
				"SELECT id FROM titles WHERE media_type = ? AND lower(title) = lower(?)"+sameWork+" ORDER BY id DESC LIMIT 1",
				req.MediaType, strings.TrimSpace(req.Title), req.TMDBID, req.TMDBID,
			).Scan(&titleID)
		}
	}
	if titleID == 0 {
		return 0, 0, 0
	}
	if req.MediaType == "tv" {
		_ = s.db.Main.QueryRowContext(ctx,
			"SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'available' THEN 1 ELSE 0 END), 0) FROM episodes WHERE title_id = ? AND "+requestedEpisodesSQL,
			titleID, req.ID, req.ID,
		).Scan(&total, &ready)
		if ready > 0 {
			// A requested season or episode that is not listed yet is still missing.
			var unlisted int
			_ = s.db.Main.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM request_targets rt WHERE rt.request_id = ? AND rt.scope IN ('season', 'episode') AND NOT EXISTS "+
					"(SELECT 1 FROM episodes e WHERE e.title_id = ? AND e.season_number = rt.season_number AND (rt.scope = 'season' OR e.episode_number = rt.episode_number))",
				req.ID, titleID,
			).Scan(&unlisted)
			total += unlisted
		}
	} else {
		_ = s.db.Main.QueryRowContext(ctx,
			"SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'available' THEN 1 ELSE 0 END), 0) FROM slots WHERE title_id = ?",
			titleID,
		).Scan(&total, &ready)
	}
	return titleID, ready, total
}

func (s *Server) handleRequestsProgress(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if user.ID <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"progress": map[int64]RequestProgress{}})
		return
	}
	var (
		visible []requests.MediaRequest
		err     error
	)
	isOwner := hasOwnerPrivilege(user)
	if isOwner {
		visible, err = s.requests.List(ctx)
	} else {
		visible, err = s.requests.ListForUser(ctx, user.ID, user.Username)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load requests")
		return
	}

	var onDemandEnabled, zeroStorage bool
	if s.ondemand != nil {
		ocfg := s.ondemand.Config(ctx)
		onDemandEnabled = ocfg.Enabled()
		zeroStorage = ocfg.DeliveryMode == ondemand.DeliveryModeOnDemand
	}
	canStream := onDemandEnabled && (isOwner || user.CanStreamOnDemand)

	type libInfo struct {
		titleID int64
		ready   int
		total   int
	}
	libByReq := make(map[int64]libInfo, len(visible))
	needLivePoll := false
	for _, rq := range visible {
		if rq.Status != "approved" && rq.Status != "fulfilled" {
			continue
		}
		tid, rdy, tot := s.lookupLibraryProgress(ctx, rq)
		libByReq[rq.ID] = libInfo{titleID: tid, ready: rdy, total: tot}
		if rq.Status == "approved" && !zeroStorage && (tot == 0 || rdy < tot) {
			needLivePoll = true
		}
	}

	var appItems []apps.AppQueueItem
	var clientItems []downloads.LiveQueueItem
	byExtID := map[string]downloads.LiveQueueItem{}
	trackedByTitle := map[int64]string{} // title_id -> lower(external_id)

	if needLivePoll {
		snap := s.pollUnifiedQueueSnapshot(ctx, false)
		appItems = snap.appItems
		clientItems = snap.clientItems
		for _, ci := range clientItems {
			if k := strings.ToLower(strings.TrimSpace(ci.ExternalID)); k != "" {
				byExtID[k] = ci
			}
		}
		if rows, qerr := s.db.Main.QueryContext(ctx,
			"SELECT title_id, external_id FROM downloads WHERE title_id IS NOT NULL AND external_id != '' AND state IN ('grabbed','downloading','completed','stable','unpacked') ORDER BY id DESC"); qerr == nil {
			for rows.Next() {
				var tid int64
				var ext string
				if rows.Scan(&tid, &ext) == nil {
					if _, exists := trackedByTitle[tid]; !exists {
						trackedByTitle[tid] = strings.ToLower(strings.TrimSpace(ext))
					}
				}
			}
			_ = rows.Close()
		}
	}

	out := make(map[int64]RequestProgress, len(visible))
	for _, rq := range visible {
		switch rq.Status {
		case "pending":
			out[rq.ID] = RequestProgress{RequestID: rq.ID, Stage: "pending", Detail: "Waiting for approval"}
			continue
		case "denied":
			out[rq.ID] = RequestProgress{RequestID: rq.ID, Stage: "denied", Detail: "Request denied"}
			continue
		case "fulfilled":
			li := libByReq[rq.ID]
			out[rq.ID] = RequestProgress{
				RequestID:   rq.ID,
				TitleID:     li.titleID,
				MediaType:   rq.MediaType,
				StreamReady: canStream && li.titleID > 0,
				Stage:       "available",
				ProgressPct: 100,
				Detail:      "Available in library",
			}
			continue
		}

		li := libByReq[rq.ID]
		streamReady := canStream && li.titleID > 0
		if zeroStorage && li.titleID > 0 {
			detail := "Added to library"
			if streamReady {
				detail = "Ready to stream on demand"
			}
			out[rq.ID] = RequestProgress{
				RequestID:   rq.ID,
				TitleID:     li.titleID,
				MediaType:   rq.MediaType,
				StreamReady: streamReady,
				Stage:       "available",
				ProgressPct: 100,
				ReadyCount:  li.ready,
				TotalCount:  li.total,
				Detail:      detail,
			}
			continue
		}
		rp := RequestProgress{
			RequestID:   rq.ID,
			TitleID:     li.titleID,
			MediaType:   rq.MediaType,
			StreamReady: streamReady,
			ReadyCount:  li.ready,
			TotalCount:  li.total,
		}

		// 1. Check live external app queue (Sonarr for TV, Radarr for Movie) correlated with downloader.
		// Prefer exact TMDB ID match first so sequels/remakes/short titles ("Up", "It", "Dune" vs "Dune: Part Two")
		// never collide; fall back to title+year matching only when TMDB IDs are absent.
		wantApp := "radarr"
		if rq.MediaType == "tv" {
			wantApp = "sonarr"
		}
		var matchedApp *apps.AppQueueItem
		if rq.TMDBID > 0 {
			for i := range appItems {
				ai := &appItems[i]
				if ai.AppType == wantApp && ai.TMDBID > 0 && ai.TMDBID == rq.TMDBID {
					matchedApp = ai
					break
				}
			}
		}
		if matchedApp == nil {
			for i := range appItems {
				ai := &appItems[i]
				if ai.AppType != wantApp {
					continue
				}
				// Never fuzzy-match two items that both carry distinct TMDB IDs.
				if rq.TMDBID > 0 && ai.TMDBID > 0 && ai.TMDBID != rq.TMDBID {
					continue
				}
				if appItemNamesRequest(rq, ai) {
					matchedApp = ai
					break
				}
			}
		}

		if matchedApp != nil {
			rp.ProgressPct = matchedApp.ProgressPct
			rp.SizeMB = matchedApp.SizeMB
			rp.RemainingMB = matchedApp.RemainingMB
			rp.StatusMessages = matchedApp.StatusMessages
			rp.Source = matchedApp.AppName
			stLow := strings.ToLower(matchedApp.TrackedState)
			if ci, ok := byExtID[strings.ToLower(strings.TrimSpace(matchedApp.DownloadID))]; ok {
				rp.SpeedKBps = ci.SpeedKBps
				rp.ETASeconds = ci.ETASeconds
				rp.ProgressPct = ci.ProgressPct
				rp.Source = fmt.Sprintf("%s · %s", matchedApp.AppName, ci.ClientName)
				switch {
				case matchedApp.TrackedStatus == "warning" || matchedApp.TrackedStatus == "error" || ci.Stalled || ci.State == "error":
					rp.Stage = "warning"
					rp.Detail = firstNonEmptyStr(ci.StallReason, "Needs attention in "+matchedApp.AppName)
				case strings.Contains(stLow, "import"):
					rp.Stage = "importing"
					rp.ProgressPct = 100
					rp.Detail = fmt.Sprintf("Importing in %s", matchedApp.AppName)
				case ci.State == "unpacking" || ci.State == "checking":
					rp.Stage = "unpacking"
					rp.Detail = fmt.Sprintf("Unpacking in %s (%.0f%%)", ci.ClientName, ci.ProgressPct)
				case ci.Paused:
					rp.Stage = "paused"
					rp.Detail = fmt.Sprintf("Paused in %s · %.1f%%", ci.ClientName, ci.ProgressPct)
				case ci.State == "downloading":
					rp.Stage = "downloading"
					rp.Detail = fmt.Sprintf("Downloading %.1f%% via %s", ci.ProgressPct, ci.ClientName)
				default:
					rp.Stage = "queued"
					rp.Detail = fmt.Sprintf("Queued in %s · %.1f%%", ci.ClientName, ci.ProgressPct)
				}
			} else {
				switch {
				case matchedApp.TrackedStatus == "warning" || matchedApp.TrackedStatus == "error":
					rp.Stage = "warning"
					rp.Detail = fmt.Sprintf("Warning in %s · %.1f%%", matchedApp.AppName, matchedApp.ProgressPct)
				case strings.Contains(stLow, "import"):
					rp.Stage = "importing"
					rp.Detail = fmt.Sprintf("Importing in %s", matchedApp.AppName)
				case matchedApp.Status == "paused":
					rp.Stage = "paused"
					rp.Detail = fmt.Sprintf("Paused in %s · %.1f%%", matchedApp.AppName, matchedApp.ProgressPct)
				case matchedApp.Status == "downloading":
					rp.Stage = "downloading"
					rp.Detail = fmt.Sprintf("Downloading %.1f%% (%s)", matchedApp.ProgressPct, matchedApp.AppName)
				default:
					rp.Stage = "queued"
					rp.Detail = fmt.Sprintf("Queued in %s · %.1f%%", matchedApp.AppName, matchedApp.ProgressPct)
				}
			}
			if !isOwner {
				rp = redactProgressForNonOwner(rp)
			}
			out[rq.ID] = rp
			continue
		}

		// 2. Check direct Vibarr download tracking or live downloader queue item match.
		var matchedClient *downloads.LiveQueueItem
		if li.titleID > 0 {
			if ext, ok := trackedByTitle[li.titleID]; ok {
				if ci, found := byExtID[ext]; found {
					matchedClient = &ci
				}
			}
		}
		if matchedClient == nil {
			for i := range clientItems {
				if clientDownloadNamesRequest(rq.MediaType, rq.Title, rq.Year, clientItems[i].Title) {
					matchedClient = &clientItems[i]
					break
				}
			}
		}
		if matchedClient != nil {
			rp.ProgressPct = matchedClient.ProgressPct
			rp.SpeedKBps = matchedClient.SpeedKBps
			rp.ETASeconds = matchedClient.ETASeconds
			rp.SizeMB = matchedClient.SizeMB
			rp.RemainingMB = matchedClient.RemainingMB
			rp.Source = matchedClient.ClientName
			switch {
			case matchedClient.Stalled || matchedClient.State == "error":
				rp.Stage = "warning"
				rp.Detail = firstNonEmptyStr(matchedClient.StallReason, "Stalled in "+matchedClient.ClientName)
			case matchedClient.State == "unpacking" || matchedClient.State == "checking":
				rp.Stage = "unpacking"
				rp.Detail = fmt.Sprintf("Unpacking in %s (%.0f%%)", matchedClient.ClientName, matchedClient.ProgressPct)
			case matchedClient.Paused:
				rp.Stage = "paused"
				rp.Detail = fmt.Sprintf("Paused in %s · %.1f%%", matchedClient.ClientName, matchedClient.ProgressPct)
			case matchedClient.State == "downloading":
				rp.Stage = "downloading"
				rp.Detail = fmt.Sprintf("Downloading %.1f%% via %s", matchedClient.ProgressPct, matchedClient.ClientName)
			default:
				rp.Stage = "queued"
				rp.Detail = fmt.Sprintf("Queued in %s · %.1f%%", matchedClient.ClientName, matchedClient.ProgressPct)
			}
			if !isOwner {
				rp = redactProgressForNonOwner(rp)
			}
			out[rq.ID] = rp
			continue
		}

		// 3. Fall back to Vibarr Library readiness (Available / Partial / Searching).
		if li.total > 0 && li.ready >= li.total {
			rp.Stage = "available"
			rp.ProgressPct = 100
			rp.Source = "Vibarr Library"
			if rq.MediaType == "tv" {
				rp.Detail = fmt.Sprintf("Ready in Library (%d/%d eps)", li.ready, li.total)
			} else {
				rp.Detail = "Ready in Library"
			}
		} else if li.ready > 0 && li.total > 0 {
			rp.Stage = "partial"
			rp.ProgressPct = float64(li.ready) * 100.0 / float64(li.total)
			rp.Source = "Vibarr Library"
			rp.Detail = fmt.Sprintf("%d of %d ready", li.ready, li.total)
		} else {
			rp.Stage = "searching"
			rp.ProgressPct = 0
			rp.Detail = s.requestWaitingDetail(ctx, rq.MediaType, li.titleID)
		}
		out[rq.ID] = rp
	}

	writeJSON(w, http.StatusOK, map[string]any{"progress": out})
}

// requestWaitingDetail says why an approved request has nothing downloading: its last download
// failed, or it was searched and nothing usable was found, or it simply has not been searched yet.
func (s *Server) requestWaitingDetail(ctx context.Context, mediaType string, titleID int64) string {
	const waiting = "Approved — waiting for release grab"
	if titleID <= 0 {
		return waiting
	}
	var lastState string
	_ = s.db.Main.QueryRowContext(ctx, "SELECT state FROM downloads WHERE title_id = ? ORDER BY id DESC LIMIT 1", titleID).Scan(&lastState)
	if lastState == "failed" || lastState == "blocked" {
		if s.db.GeneralBool(ctx, recovery.AutoRetrySettingKey, false) {
			return "The last download failed — looking for another release"
		}
		return "The last download failed"
	}
	table := "slots"
	if mediaType == "tv" {
		table = "episodes"
	}
	var searched int
	_ = s.db.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM "+table+" WHERE title_id = ? AND status != 'available' AND last_searched_at != ''", titleID).Scan(&searched)
	if searched > 0 {
		return "Searched — no release found yet"
	}
	return waiting
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

// redactProgressForNonOwner strips internal download client/app names and raw diagnostic messages
// before returning live progress to household members or kid accounts.
func redactProgressForNonOwner(rp RequestProgress) RequestProgress {
	rp.Source = ""
	rp.StatusMessages = nil
	switch rp.Stage {
	case "downloading":
		rp.Detail = fmt.Sprintf("Downloading %.1f%%", rp.ProgressPct)
	case "unpacking":
		rp.Detail = fmt.Sprintf("Unpacking (%.0f%%)", rp.ProgressPct)
	case "importing":
		rp.Detail = "Importing"
	case "paused":
		rp.Detail = fmt.Sprintf("Paused · %.1f%%", rp.ProgressPct)
	case "queued":
		rp.Detail = fmt.Sprintf("Queued · %.1f%%", rp.ProgressPct)
	case "warning":
		rp.Detail = "Needs attention"
	}
	return rp
}
