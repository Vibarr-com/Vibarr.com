package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/webhooks"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// EnrichedMediaRequest extends requests.MediaRequest with household "+1 / Notify Me Too" vote
// counts and plain-English status stages and reasons.
type EnrichedMediaRequest struct {
	requests.MediaRequest
	VoteCount    int      `json:"vote_count"`
	ViewerVoted  bool     `json:"viewer_voted"`
	Voters       []string `json:"voters,omitempty"`
	StatusStage  string   `json:"status_stage"`
	StatusReason string   `json:"status_reason"`
	TitleID      int64    `json:"title_id,omitempty"`
	Playable     bool     `json:"playable,omitempty"`
}

func (s *Server) handleListRequests(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	isOwner := hasOwnerPrivilege(user)
	var (
		list []requests.MediaRequest
		err  error
	)
	if isOwner {
		list, err = s.requests.List(ctx)
	} else {
		list, err = s.requests.ListForUser(ctx, user.ID, user.Username)
		if err == nil && user.ID > 0 {
			list = s.appendVotedRequestsForUser(ctx, user, list)
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list requests")
		return
	}
	enriched := s.enrichMediaRequests(ctx, user, isOwner, list)
	writeJSON(w, http.StatusOK, enriched)
}

func (s *Server) appendVotedRequestsForUser(ctx context.Context, user *auth.User, own []requests.MediaRequest) []requests.MediaRequest {
	if user == nil || user.ID <= 0 || s.db == nil || s.db.Main == nil {
		return own
	}
	seen := make(map[int64]bool, len(own))
	for _, rq := range own {
		seen[rq.ID] = true
	}
	var kidAllowed map[string]bool
	if user.Role == "kid" {
		kidAllowed = s.auth.AllowedKeysForKid(ctx, user.ID)
		if len(kidAllowed) == 0 {
			return own
		}
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT r.id, r.media_type, r.tmdb_id, r.title, r.year, r.status, r.created_at
		FROM request_votes rv
		INNER JOIN requests r ON r.id = rv.request_id
		WHERE rv.user_id = ?
		ORDER BY r.id DESC LIMIT 100`,
		user.ID,
	)
	if err != nil {
		return own
	}
	defer rows.Close()
	for rows.Next() {
		var rq requests.MediaRequest
		if rows.Scan(&rq.ID, &rq.MediaType, &rq.TMDBID, &rq.Title, &rq.Year, &rq.Status, &rq.CreatedAt) != nil {
			continue
		}
		if seen[rq.ID] {
			continue
		}
		if kidAllowed != nil && (rq.TMDBID <= 0 || !kidAllowed[fmt.Sprintf("%s:%d", rq.MediaType, rq.TMDBID)]) {
			continue
		}
		// Redact original requester username and private notes when another household member views a voted request.
		rq.RequestedBy = ""
		rq.Notes = ""
		seen[rq.ID] = true
		own = append(own, rq)
	}
	sort.Slice(own, func(i, j int) bool { return own[i].ID > own[j].ID })
	return own
}

func (s *Server) enrichMediaRequests(ctx context.Context, user *auth.User, isOwner bool, list []requests.MediaRequest) []EnrichedMediaRequest {
	if len(list) == 0 {
		return []EnrichedMediaRequest{}
	}

	type voteMeta struct {
		count       int
		viewerVoted bool
		voters      []string
	}
	votesByReq := make(map[int64]*voteMeta, len(list))
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(list)), ",")
	args := make([]any, len(list))
	for i, rq := range list {
		args[i] = rq.ID
	}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT request_id, user_id, username FROM request_votes WHERE request_id IN ("+placeholders+") ORDER BY created_at ASC",
		args...,
	); err == nil {
		for rows.Next() {
			var reqID, uid int64
			var uname string
			if rows.Scan(&reqID, &uid, &uname) != nil {
				continue
			}
			vm := votesByReq[reqID]
			if vm == nil {
				vm = &voteMeta{}
				votesByReq[reqID] = vm
			}
			vm.count++
			if user != nil && user.ID > 0 && uid == user.ID {
				vm.viewerVoted = true
			}
			if isOwner && strings.TrimSpace(uname) != "" {
				vm.voters = append(vm.voters, strings.TrimSpace(uname))
			}
		}
		_ = rows.Close()
	}

	var onDemandEnabled, zeroStorage bool
	if s.ondemand != nil {
		ocfg := s.ondemand.Config(ctx)
		onDemandEnabled = ocfg.Enabled()
		zeroStorage = ocfg.DeliveryMode == ondemand.DeliveryModeOnDemand
	}
	canStream := onDemandEnabled && user != nil && (isOwner || user.CanStreamOnDemand)

	type libInfo struct {
		titleID            int64
		ready              int
		total              int
		digitalReleaseDate string
		nextAirDate        string
	}
	libByReq := make(map[int64]libInfo, len(list))
	needLivePoll := false
	todayUTC := time.Now().UTC().Format("2006-01-02")

	for _, rq := range list {
		if rq.Status != "approved" && rq.Status != "fulfilled" {
			continue
		}
		tid, rdy, tot := s.lookupLibraryProgress(ctx, rq)
		var digDate, nextAir string
		if tid > 0 {
			_ = s.db.ReadMain().QueryRowContext(ctx,
				"SELECT COALESCE(digital_release_date, '') FROM titles WHERE id = ?", tid,
			).Scan(&digDate)
			if rq.MediaType == "tv" && rdy == 0 {
				_ = s.db.ReadMain().QueryRowContext(ctx,
					"SELECT COALESCE(MIN(air_date), '') FROM episodes WHERE title_id = ? AND monitored = 1 AND status != 'available' AND air_date > ? AND "+requestedEpisodesSQL,
					tid, todayUTC, rq.ID, rq.ID,
				).Scan(&nextAir)
			}
		}
		libByReq[rq.ID] = libInfo{
			titleID:            tid,
			ready:              rdy,
			total:              tot,
			digitalReleaseDate: strings.TrimSpace(digDate),
			nextAirDate:        strings.TrimSpace(nextAir),
		}
		if rq.Status == "approved" && !zeroStorage && (tot == 0 || rdy < tot) {
			needLivePoll = true
		}
	}

	var appItems []apps.AppQueueItem
	var clientItems []downloads.LiveQueueItem
	byExtID := map[string]downloads.LiveQueueItem{}
	trackedByTitle := map[int64]string{}
	dbStateByTitle := map[int64]string{}

	if needLivePoll {
		snap := s.pollUnifiedQueueSnapshot(ctx, false)
		appItems = snap.appItems
		clientItems = snap.clientItems
		for _, ci := range clientItems {
			if k := strings.ToLower(strings.TrimSpace(ci.ExternalID)); k != "" {
				byExtID[k] = ci
			}
		}
		if rows, err := s.db.ReadMain().QueryContext(ctx,
			"SELECT title_id, external_id, state FROM downloads WHERE title_id IS NOT NULL AND title_id > 0 ORDER BY id DESC LIMIT 200",
		); err == nil {
			for rows.Next() {
				var tid int64
				var ext, st string
				if rows.Scan(&tid, &ext, &st) == nil {
					if _, seen := dbStateByTitle[tid]; !seen {
						dbStateByTitle[tid] = st
					}
					if _, seen := trackedByTitle[tid]; !seen && ext != "" && st != "imported" && st != "failed" && st != "blocked" {
						trackedByTitle[tid] = strings.ToLower(strings.TrimSpace(ext))
					}
				}
			}
			_ = rows.Close()
		}
	}

	currentYear := time.Now().UTC().Year()
	out := make([]EnrichedMediaRequest, len(list))
	for i, rq := range list {
		vm := votesByReq[rq.ID]
		voteCount := 1
		viewerVoted := false
		var voters []string
		if vm != nil {
			voteCount += vm.count
			viewerVoted = vm.viewerVoted
			if isOwner {
				voters = vm.voters
			}
		}

		er := EnrichedMediaRequest{
			MediaRequest: rq,
			VoteCount:    voteCount,
			ViewerVoted:  viewerVoted,
			Voters:       voters,
		}

		switch rq.Status {
		case "pending":
			er.StatusStage = "pending_approval"
			er.StatusReason = "Waiting for owner approval"
			out[i] = er
			continue
		case "denied":
			er.StatusStage = "denied"
			er.StatusReason = "Request denied"
			out[i] = er
			continue
		case "fulfilled":
			li := libByReq[rq.ID]
			er.TitleID = li.titleID
			er.Playable = li.ready > 0 || (canStream && li.titleID > 0) || li.titleID > 0
			er.StatusStage = "ready"
			er.StatusReason = "Ready to Watch"
			out[i] = er
			continue
		}

		li := libByReq[rq.ID]
		er.TitleID = li.titleID
		if zeroStorage && li.titleID > 0 {
			er.Playable = canStream
			er.StatusStage = "ready"
			if canStream {
				er.StatusReason = "Ready to Watch"
			} else {
				er.StatusReason = "Added to library"
			}
			out[i] = er
			continue
		}

		if li.total > 0 && li.ready >= li.total {
			er.Playable = true
			er.StatusStage = "ready"
			er.StatusReason = "Ready to Watch"
			out[i] = er
			continue
		}

		// Match live external app or built-in downloader transfer when active.
		if stage, reason, matched := matchLiveRequestTransfer(rq, li.titleID, appItems, clientItems, byExtID, trackedByTitle); matched {
			er.StatusStage = stage
			er.StatusReason = reason
			er.Playable = li.ready > 0
			out[i] = er
			continue
		}

		if li.ready > 0 && li.total > 0 {
			er.Playable = true
			er.StatusStage = "ready"
			er.StatusReason = fmt.Sprintf("Ready to Watch — %d of %d episodes available", li.ready, li.total)
			out[i] = er
			continue
		}

		if st := dbStateByTitle[li.titleID]; st == "completed" || st == "stable" || st == "unpacked" {
			er.StatusStage = "unpacking"
			er.StatusReason = "Unpacking archive..."
			out[i] = er
			continue
		} else if st == "failed" || st == "blocked" {
			er.StatusStage = "attention"
			er.StatusReason = "Last download failed — searching for another release"
			out[i] = er
			continue
		}

		// Check future digital release / premiere dates so unreleased titles give clear expectations.
		if li.digitalReleaseDate != "" && li.digitalReleaseDate > todayUTC {
			er.StatusStage = "unreleased"
			er.StatusReason = "In theaters — digital release expected " + li.digitalReleaseDate
			out[i] = er
			continue
		}
		if rq.MediaType == "tv" && li.nextAirDate != "" && li.nextAirDate > todayUTC {
			er.StatusStage = "unreleased"
			er.StatusReason = "Unreleased — next episode airs " + li.nextAirDate
			out[i] = er
			continue
		}
		if rq.Year > currentYear {
			er.StatusStage = "unreleased"
			er.StatusReason = fmt.Sprintf("Unreleased — expected in %d", rq.Year)
			out[i] = er
			continue
		}

		er.StatusStage = "searching"
		er.StatusReason = s.plainSearchingReason(ctx, rq.MediaType, li.titleID)
		out[i] = er
	}
	return out
}

func matchLiveRequestTransfer(
	rq requests.MediaRequest,
	titleID int64,
	appItems []apps.AppQueueItem,
	clientItems []downloads.LiveQueueItem,
	byExtID map[string]downloads.LiveQueueItem,
	trackedByTitle map[int64]string,
) (stage, reason string, ok bool) {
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
			if ai.AppType != wantApp || (rq.TMDBID > 0 && ai.TMDBID > 0 && ai.TMDBID != rq.TMDBID) {
				continue
			}
			if appItemNamesRequest(rq, ai) {
				matchedApp = ai
				break
			}
		}
	}
	if matchedApp != nil {
		stLow := strings.ToLower(matchedApp.TrackedState)
		if ci, found := byExtID[strings.ToLower(strings.TrimSpace(matchedApp.DownloadID))]; found {
			return classifyLiveClientStage(ci, matchedApp.TrackedStatus == "warning" || matchedApp.TrackedStatus == "error", strings.Contains(stLow, "import"))
		}
		switch {
		case matchedApp.TrackedStatus == "warning" || matchedApp.TrackedStatus == "error":
			return "attention", "Download needs attention", true
		case strings.Contains(stLow, "import"):
			return "unpacking", "Importing into library...", true
		case matchedApp.Status == "paused":
			return "downloading", fmt.Sprintf("Download paused — %.0f%%", math.Round(matchedApp.ProgressPct)), true
		case matchedApp.Status == "downloading":
			return "downloading", formatPlainDownloadingReason(matchedApp.ProgressPct, 0), true
		default:
			return "downloading", fmt.Sprintf("Queued for download — %.0f%%", math.Round(matchedApp.ProgressPct)), true
		}
	}

	var matchedClient *downloads.LiveQueueItem
	if titleID > 0 {
		if ext, found := trackedByTitle[titleID]; found {
			if ci, exists := byExtID[ext]; exists {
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
		return classifyLiveClientStage(*matchedClient, false, false)
	}
	return "", "", false
}

func classifyLiveClientStage(ci downloads.LiveQueueItem, appWarning, importing bool) (string, string, bool) {
	switch {
	case appWarning || ci.Stalled || ci.State == "error":
		return "attention", "Download stalled — waiting for peers or replacement", true
	case importing:
		return "unpacking", "Importing into library...", true
	case ci.State == "unpacking" || ci.State == "checking":
		return "unpacking", "Unpacking archive...", true
	case ci.Paused:
		return "downloading", fmt.Sprintf("Download paused — %.0f%%", math.Round(ci.ProgressPct)), true
	case ci.State == "downloading":
		return "downloading", formatPlainDownloadingReason(ci.ProgressPct, ci.ETASeconds), true
	default:
		if ci.ProgressPct >= 1 {
			return "downloading", fmt.Sprintf("Queued for download — %.0f%%", math.Round(ci.ProgressPct)), true
		}
		return "downloading", "Queued for download", true
	}
}

func formatPlainDownloadingReason(pct float64, etaSeconds int64) string {
	rounded := int(math.Round(pct))
	if rounded < 0 {
		rounded = 0
	}
	if rounded > 100 {
		rounded = 100
	}
	if etaSeconds > 0 && etaSeconds < 8640000 {
		return fmt.Sprintf("Downloading — %d%% (%s left)", rounded, formatPlainETA(etaSeconds))
	}
	return fmt.Sprintf("Downloading — %d%%", rounded)
}

func formatPlainETA(sec int64) string {
	if sec < 60 {
		return fmt.Sprintf("~%ds", max(int64(1), sec))
	}
	mins := (sec + 30) / 60
	if mins < 60 {
		return fmt.Sprintf("~%dm", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if remMins == 0 {
		return fmt.Sprintf("~%dh", hours)
	}
	return fmt.Sprintf("~%dh %dm", hours, remMins)
}

func (s *Server) plainSearchingReason(ctx context.Context, mediaType string, titleID int64) string {
	if titleID > 0 {
		table := "slots"
		if mediaType == "tv" {
			table = "episodes"
		}
		var searched int
		_ = s.db.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM "+table+" WHERE title_id = ? AND status != 'available' AND last_searched_at != ''",
			titleID,
		).Scan(&searched)
		if searched > 0 {
			return "Searched indexers — waiting for a matching release"
		}
	}
	return "Searching indexers for matching release"
}

// handleVoteRequest toggles the caller's "+1 / Notify Me Too" vote on an existing request.
func (s *Server) handleVoteRequest(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid request id")
		return
	}
	if user.ID <= 0 {
		writeError(w, http.StatusForbidden, "sign in with a personal account to vote on requests")
		return
	}

	ctx := r.Context()
	var reqMediaType, reqStatus string
	var reqTMDBID, reqUserID int64
	err = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE(user_id, 0), media_type, tmdb_id, status FROM requests WHERE id = ?", id,
	).Scan(&reqUserID, &reqMediaType, &reqTMDBID, &reqStatus)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "request not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load request")
		return
	}
	if reqUserID > 0 && reqUserID == user.ID {
		writeError(w, http.StatusConflict, "you already created this request")
		return
	}
	if user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(ctx, user.ID)
		if reqTMDBID <= 0 || !allowed[fmt.Sprintf("%s:%d", reqMediaType, reqTMDBID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	if reqStatus == "denied" {
		writeError(w, http.StatusConflict, "cannot vote on a denied request")
		return
	}
	if !hasOwnerPrivilege(user) && reqStatus != "pending" && reqStatus != "approved" && reqStatus != "searching" && reqStatus != "downloading" {
		writeError(w, http.StatusConflict, "request is already completed")
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var voted bool
	var voteCount int
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var existing int
		qerr := tx.QueryRowContext(ctx,
			"SELECT 1 FROM request_votes WHERE request_id = ? AND user_id = ?",
			id, user.ID,
		).Scan(&existing)
		if qerr == nil {
			if _, derr := tx.ExecContext(ctx,
				"DELETE FROM request_votes WHERE request_id = ? AND user_id = ?",
				id, user.ID,
			); derr != nil {
				return derr
			}
			voted = false
		} else if errors.Is(qerr, sql.ErrNoRows) {
			if _, ierr := tx.ExecContext(ctx,
				"INSERT INTO request_votes (request_id, user_id, username, ready_seen, created_at) VALUES (?, ?, ?, 0, ?)",
				id, user.ID, user.Username, now,
			); ierr != nil {
				return ierr
			}
			voted = true
		} else {
			return qerr
		}

		var cnt int
		if cerr := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM request_votes WHERE request_id = ?", id,
		).Scan(&cnt); cerr != nil {
			return cerr
		}
		voteCount = 1 + cnt
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update request vote")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"voted":      voted,
		"vote_count": voteCount,
	})
}

func (s *Server) handleCreateRequest(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	var in requests.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := s.requests.SubmitWorkflow(r.Context(), requesterFor(user), in, s.requestGates())
	if err != nil {
		status, msg := requestSubmitError(err, user)
		writeError(w, status, msg)
		return
	}
	created := res.Request
	_, _ = s.events.Publish(r.Context(), "request.created", map[string]any{"title": created.Title, "by": created.RequestedBy}, "request", strconv.FormatInt(created.ID, 10))
	if res.AutoApproved {
		s.forwardApprovedRequestToApps(r.Context(), &created)
		_, _ = s.events.Publish(r.Context(), "request.approved", map[string]any{"title": created.Title, "by": created.RequestedBy, "auto": true}, "request", strconv.FormatInt(created.ID, 10))
	}
	writeJSON(w, http.StatusCreated, created)
}

// requesterFor describes user to the shared request workflow.
func requesterFor(user *auth.User) requests.Requester {
	return requests.Requester{
		UserID:      user.ID,
		Username:    user.Username,
		Role:        user.Role,
		IsOwner:     hasOwnerPrivilege(user),
		AutoApprove: user.AutoApprove,
		WeeklyQuota: user.WeeklyQuota,
		QuotaPeriod: user.QuotaPeriod,
	}
}

func (s *Server) requestGates() requests.Gates {
	g := requests.Gates{MemberRequestsEnabled: s.effectiveMemberRequestsEnabled}
	if s.auth != nil {
		g.KidAllowlist = s.auth.AllowedKeysForKid
	}
	if s.blacklist != nil {
		g.GlobalBlock = s.blacklist.CheckGlobalBlock
	}
	return g
}

// requestSubmitError maps a refused submission to an HTTP status and message.
func requestSubmitError(err error, user *auth.User) (int, string) {
	var policy *requests.PolicyError
	switch {
	case errors.Is(err, requests.ErrMemberRequestsOff),
		errors.Is(err, requests.ErrNotOnAllowlist),
		errors.Is(err, requests.ErrGloballyBlocked):
		return http.StatusForbidden, err.Error()
	case errors.As(err, &policy):
		return http.StatusForbidden, policy.Error()
	case errors.Is(err, requests.ErrBlockCheckFailed):
		return http.StatusInternalServerError, requests.ErrBlockCheckFailed.Error()
	case errors.Is(err, requests.ErrOptionsUnreadable):
		return http.StatusInternalServerError, requests.ErrOptionsUnreadable.Error()
	case errors.Is(err, requests.ErrQuotaExceeded):
		unit, label := "week", "weekly"
		if strings.EqualFold(user.QuotaPeriod, "daily") {
			unit, label = "day", "daily"
		}
		return http.StatusTooManyRequests, fmt.Sprintf("%s request quota reached (%d/%s)", label, user.WeeklyQuota, unit)
	case errors.Is(err, requests.ErrDuplicateRequest), errors.Is(err, requests.ErrAlreadyInLibrary):
		return http.StatusConflict, err.Error()
	}
	return http.StatusBadRequest, err.Error()
}

// handleGetRequestOptions returns the whole request policy to the owner. Everyone else only gets
// the request sizes they may choose from.
func (s *Server) handleGetRequestOptions(w http.ResponseWriter, r *http.Request) {
	if user, _ := auth.UserFromContext(r.Context()); user == nil || !user.IsOwner() {
		s.handleGetRequestScopes(w, r)
		return
	}
	opts, err := s.requests.Options(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load request options")
		return
	}
	writeJSON(w, http.StatusOK, opts)
}

func (s *Server) handlePatchRequestOptions(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var patch requests.OptionsPatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	updated, err := s.requests.SaveOptions(r.Context(), patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "settings.updated", map[string]any{"namespace": "requests"}, "settings", "requests")
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleApproveRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid request id")
		return
	}
	updated, err := s.requests.Approve(r.Context(), id)
	if err != nil {
		if errors.Is(err, requests.ErrNotPending) {
			writeError(w, http.StatusConflict, "request is already processed")
			return
		}
		if !errors.Is(err, requests.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, "could not approve the request, try again")
			return
		}
		writeError(w, http.StatusNotFound, "request not found")
		return
	}
	s.forwardApprovedRequestToApps(r.Context(), &updated)
	_, _ = s.events.Publish(r.Context(), "request.approved", map[string]any{"title": updated.Title, "by": updated.RequestedBy}, "request", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDenyRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid request id")
		return
	}
	updated, err := s.requests.Deny(r.Context(), id)
	if err != nil {
		if errors.Is(err, requests.ErrNotPending) {
			writeError(w, http.StatusConflict, "request is already processed")
			return
		}
		if !errors.Is(err, requests.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, "could not deny the request, try again")
			return
		}
		writeError(w, http.StatusNotFound, "request not found")
		return
	}
	_, _ = s.events.Publish(r.Context(), "request.denied", map[string]any{"title": updated.Title, "by": updated.RequestedBy}, "request", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, updated)
}

const (
	maxBulkRequestsBatch = 100
	maxBulkNoteRunes     = 500
	maxStoredNotesRunes  = 2000
)

// handleBulkRequests approves or denies up to 100 pending media requests in one batch (owner only).
func (s *Server) handleBulkRequests(w http.ResponseWriter, r *http.Request) {
	caller, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(caller) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in struct {
		Action string  `json:"action"`
		IDs    []int64 `json:"ids"`
		Note   string  `json:"note"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action != "approve" && action != "deny" {
		writeError(w, http.StatusBadRequest, "action must be approve or deny")
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > maxBulkRequestsBatch {
		writeError(w, http.StatusBadRequest, "ids must contain between 1 and 100 request IDs")
		return
	}

	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > maxBulkNoteRunes {
		writeError(w, http.StatusBadRequest, "note is too long")
		return
	}
	for _, ch := range note {
		if (ch < 0x20 && ch != '\n' && ch != '\r' && ch != '\t') || ch == 0x7f {
			writeError(w, http.StatusBadRequest, "note must not contain control characters")
			return
		}
	}

	seen := make(map[int64]bool, len(in.IDs))
	ids := make([]int64, 0, len(in.IDs))
	for _, id := range in.IDs {
		if id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid request id")
			return
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}

	var opts requests.Options
	if action == "approve" {
		var err error
		opts, err = s.requests.Options(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load request options")
			return
		}
	}

	processed := 0
	skipped := 0
	errs := make([]string, 0)
	bctx, bcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
	defer bcancel()

	for _, id := range ids {
		if action == "approve" {
			updated, err := s.requests.ApproveWith(bctx, id, opts)
			if err != nil {
				switch {
				case errors.Is(err, requests.ErrNotPending):
					skipped++
				case errors.Is(err, requests.ErrNotFound):
					errs = append(errs, fmt.Sprintf("request %d: not found", id))
				default:
					slog.Warn("bulk request approve failed", "request_id", id, "err", err)
					errs = append(errs, fmt.Sprintf("request %d: could not approve request", id))
				}
				continue
			}
			if note != "" {
				s.appendRequestDecisionNote(bctx, &updated, note)
			}
			s.forwardApprovedRequestToApps(bctx, &updated)
			_, _ = s.events.Publish(bctx, "request.approved", map[string]any{"title": updated.Title, "by": updated.RequestedBy}, "request", strconv.FormatInt(id, 10))
			processed++
		} else {
			updated, err := s.requests.Deny(bctx, id)
			if err != nil {
				switch {
				case errors.Is(err, requests.ErrNotPending):
					skipped++
				case errors.Is(err, requests.ErrNotFound):
					errs = append(errs, fmt.Sprintf("request %d: not found", id))
				default:
					slog.Warn("bulk request deny failed", "request_id", id, "err", err)
					errs = append(errs, fmt.Sprintf("request %d: could not deny request", id))
				}
				continue
			}
			if note != "" {
				s.appendRequestDecisionNote(r.Context(), &updated, note)
			}
			_, _ = s.events.Publish(r.Context(), "request.denied", map[string]any{"title": updated.Title, "by": updated.RequestedBy}, "request", strconv.FormatInt(id, 10))
			processed++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"processed": processed,
		"skipped":   skipped,
		"errors":    errs,
	})
}

func (s *Server) appendRequestDecisionNote(ctx context.Context, req *requests.MediaRequest, note string) {
	if req == nil || note == "" || s.db == nil {
		return
	}
	merged := strings.TrimSpace(req.Notes + "\n" + note)
	if runes := []rune(merged); len(runes) > maxStoredNotesRunes {
		merged = string(runes[:maxStoredNotesRunes])
	}
	req.Notes = merged
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE requests SET notes = ?, updated_at = ? WHERE id = ?",
			req.Notes, time.Now().UTC().Format(time.RFC3339Nano), req.ID,
		)
		return err
	})
}

// handleRequestsReady lists the caller's own and voted "ready to watch" notices. Any signed-in account.
func (s *Server) handleRequestsReady(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	list, err := s.requests.ReadyNotices(ctx, user.ID, user.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list ready notices")
		return
	}
	if list == nil {
		list = []requests.ReadyNotice{}
	}
	if user.ID > 0 && s.db != nil && s.db.Main != nil {
		var kidAllowed map[string]bool
		if user.Role == "kid" {
			kidAllowed = s.auth.AllowedKeysForKid(ctx, user.ID)
		}
		seen := make(map[int64]bool, len(list))
		for _, n := range list {
			seen[n.RequestID] = true
		}
		rows, verr := s.db.ReadMain().QueryContext(ctx, `
			SELECT r.id, r.media_type, r.tmdb_id, r.title, r.year, r.updated_at
			FROM request_votes rv
			INNER JOIN requests r ON r.id = rv.request_id
			WHERE rv.user_id = ? AND rv.ready_seen = 0
			  AND r.status = 'fulfilled'
			ORDER BY r.updated_at DESC, r.id DESC LIMIT 20`,
			user.ID,
		)
		if verr == nil {
			for rows.Next() {
				var n requests.ReadyNotice
				if rows.Scan(&n.RequestID, &n.MediaType, &n.TMDBID, &n.Title, &n.Year, &n.ReadyAt) == nil {
					if seen[n.RequestID] {
						continue
					}
					if kidAllowed != nil && (n.TMDBID <= 0 || !kidAllowed[fmt.Sprintf("%s:%d", n.MediaType, n.TMDBID)]) {
						continue
					}
					seen[n.RequestID] = true
					list = append(list, n)
				}
			}
			_ = rows.Close()
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].ReadyAt != list[j].ReadyAt {
				return list[i].ReadyAt > list[j].ReadyAt
			}
			return list[i].RequestID > list[j].RequestID
		})
		if len(list) > 20 {
			list = list[:20]
		}
	}
	writeJSON(w, http.StatusOK, list)
}

// handleDismissRequestReady hides one of the caller's own or voted notices for good. Any signed-in account.
func (s *Server) handleDismissRequestReady(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid request id")
		return
	}
	ctx := r.Context()
	ownErr := s.requests.DismissReadyNotice(ctx, user.ID, user.Username, id)
	if ownErr == nil {
		if user.ID > 0 && s.db != nil {
			_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
				_, uerr := tx.ExecContext(ctx, "UPDATE request_votes SET ready_seen = 1 WHERE request_id = ? AND user_id = ?", id, user.ID)
				return uerr
			})
		}
		writeJSON(w, http.StatusOK, map[string]bool{"dismissed": true})
		return
	}
	if !errors.Is(ownErr, requests.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "could not dismiss the notice, try again")
		return
	}
	if user.ID <= 0 || s.db == nil || s.db.Main == nil {
		writeError(w, http.StatusNotFound, "notice not found")
		return
	}

	var votedReady int
	qerr := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT 1 FROM request_votes rv
		INNER JOIN requests r ON r.id = rv.request_id
		WHERE rv.request_id = ? AND rv.user_id = ?
		  AND r.status = 'fulfilled'`,
		id, user.ID,
	).Scan(&votedReady)
	if errors.Is(qerr, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "notice not found")
		return
	}
	if qerr != nil {
		writeError(w, http.StatusInternalServerError, "could not dismiss the notice, try again")
		return
	}
	if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, uerr := tx.ExecContext(ctx, "UPDATE request_votes SET ready_seen = 1 WHERE request_id = ? AND user_id = ?", id, user.ID)
		return uerr
	}); werr != nil {
		writeError(w, http.StatusInternalServerError, "could not dismiss the notice, try again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"dismissed": true})
}

func (s *Server) handleBridgeTest(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in bridge.MigrateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	rep, err := s.bridge.TestConnection(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleBridgeMigrate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var in bridge.MigrateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	report, err := s.bridge.Migrate(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !report.DryRun {
		s.invalidateWatchIndex()
		_, _ = s.events.Publish(r.Context(), "bridge.migrated", map[string]any{"app": report.App, "imported": report.Imported}, "bridge", report.App)
	}
	writeJSON(w, http.StatusOK, report)
}

// handleBridgeUndo takes back the last import from another app (owner only). Files are never touched.
func (s *Server) handleBridgeUndo(w http.ResponseWriter, r *http.Request) {
	rep, err := s.bridge.UndoLastImport(r.Context())
	if err != nil {
		if errors.Is(err, bridge.ErrNothingToUndo) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "undo failed")
		return
	}
	s.invalidateWatchIndex()
	_, _ = s.events.Publish(r.Context(), "bridge.undone", map[string]any{"app": rep.App, "titles": rep.Titles, "indexers": rep.Indexers}, "bridge", rep.App)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	list, err := s.webhooks.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}
	safe := make([]webhooks.Webhook, len(list))
	for i, hk := range list {
		safe[i] = hk.Redacted()
	}
	writeJSON(w, http.StatusOK, safe)
}

func (s *Server) handleWebhookEventTypes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"events":   webhooks.EventCatalog,
		"wildcard": "*",
	})
}

func (s *Server) handleAddWebhook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in webhooks.AddInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	created, err := s.webhooks.Add(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, created.Redacted())
}

func (s *Server) handlePatchWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in webhooks.PatchInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload (unknown fields are rejected)")
		return
	}
	updated, err := s.webhooks.Patch(r.Context(), id, in)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "webhook.updated", map[string]any{"id": updated.ID, "enabled": updated.Enabled}, "webhook", strconv.FormatInt(updated.ID, 10))
	writeJSON(w, http.StatusOK, updated.Redacted())
}

func (s *Server) handleTestWebhookDraft(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	res, err := s.webhooks.TestDraft(r.Context(), body.Kind, body.URL)
	if err != nil && res.Status == 0 && res.LatencyMS == 0 {
		writeError(w, http.StatusBadRequest, webhooks.SanitizeError(err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	res, err := s.webhooks.TestWithResult(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":         false,
			"status":     res.Status,
			"latency_ms": res.LatencyMS,
			"detail":     webhooks.SanitizeError(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	if err := s.webhooks.Delete(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "webhook not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleListBlacklist(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	scope := r.URL.Query().Get("scope")
	isAnon := !ok || user == nil || user.ID <= 0
	if isAnon {
		if strings.EqualFold(strings.TrimSpace(scope), "personal") {
			writeJSON(w, http.StatusOK, []blacklist.Entry{})
			return
		}
		scope = "global"
	}
	uname := ""
	if !isAnon {
		uname = user.Username
	}
	if ok && user != nil && user.Role == "kid" {
		// Kid profiles only see their own entries: the household list names titles hidden from them.
		scope = "personal"
	}
	items, err := s.blacklist.List(r.Context(), scope, uname)
	if err != nil {
		slog.Warn("list blacklist failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load blacklist")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleAddBlacklist(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var in blacklist.AddInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if !hasOwnerPrivilege(user) {
		if strings.EqualFold(strings.TrimSpace(in.Scope), "global") {
			writeError(w, http.StatusForbidden, "only owners may modify the global blacklist")
			return
		}
		in.Scope = "personal"
		in.Username = user.Username
	} else if in.Username == "" {
		in.Username = user.Username
	}
	entry, err := s.blacklist.Add(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Personal hides stay out of the shared activity log: repeating one would push out the household's history.
	if entry.Scope == "global" {
		_, _ = s.events.Publish(r.Context(), "blacklist.added", map[string]any{"title": entry.Title, "scope": entry.Scope}, "blacklist", strconv.FormatInt(entry.ID, 10))
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleDeleteBlacklist(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.blacklist.DeleteForUser(r.Context(), id, hasOwnerPrivilege(user), user.Username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusForbidden, "blacklist entry not found or not owned by you")
			return
		}
		slog.Warn("delete blacklist failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to delete blacklist entry")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleListApps(w http.ResponseWriter, r *http.Request) {
	items, err := s.apps.List(r.Context(), r.URL.Query().Get("app_type"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var in apps.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	inst, err := s.apps.Create(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "apps.connected", map[string]any{"app": inst.AppType, "name": inst.Name}, "app", strconv.FormatInt(inst.ID, 10))
	s.invalidateUnifiedQueueCache()
	writeJSON(w, http.StatusCreated, inst)
}

func (s *Server) handleTestApp(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	inst, err := s.apps.TestConnection(r.Context(), id)
	if err != nil {
		if errors.Is(err, apps.ErrNotFound) {
			writeError(w, http.StatusNotFound, "app not found")
			return
		}
		slog.Error("external app connection test failed to save", "app_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "could not save the test result")
		return
	}
	writeJSON(w, http.StatusOK, inst)
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.apps.Delete(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateUnifiedQueueCache()
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
