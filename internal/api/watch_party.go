package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/library"
)

const (
	watchPartyCodeAlphabet    = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	watchPartyCodeLength      = 6
	watchPartyIdleTTL         = 4 * time.Hour
	watchPartyUnseenAfter     = 5 * time.Minute
	watchPartyMaxRooms        = 50
	watchPartyMaxHostedUser   = 2
	watchPartyMaxJoinedUser   = 3
	watchPartyMaxParticipants = 25
	watchPartyMaxMessages     = 40
	watchPartySnapshotMsgCap  = 30
	watchPartyMaxChatRunes    = 160
	watchPartyRateWindow      = 10 * time.Second
	watchPartyRateMaxMsgs     = 10
	watchPartyRateMaxStates   = 30
	watchPartyLookupWindow    = time.Minute
	watchPartyLookupMaxTries  = 30
)

var serverWatchParties sync.Map // map[*Server]*watchPartyHub

type watchPartyHub struct {
	mu            sync.Mutex
	nowFn         func() time.Time
	nextMsg       int64
	rooms         map[string]*watchPartyRoom
	lookupBuckets map[int64][]time.Time
}

type watchPartyParticipant struct {
	UserID     int64     `json:"user_id"`
	Username   string    `json:"username"`
	Role       string    `json:"-"`
	IsHost     bool      `json:"is_host"`
	JoinedAt   time.Time `json:"-"`
	JoinedSeq  int64     `json:"-"`
	LastSeen   time.Time `json:"-"`
	LastSeenAt string    `json:"last_seen_at"`
}

type watchPartyMessage struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"user_id"`
	Username  string `json:"username"`
	Kind      string `json:"kind"` // "reaction" | "chat"
	Emoji     string `json:"emoji,omitempty"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

type watchPartyRoom struct {
	code               string
	mediaType          string
	titleID            int64
	episodeID          int64
	relPath            string
	rootID             string
	title              string
	episodeTitle       string
	hostUserID         int64
	controllerOnlyHost bool
	playing            bool
	positionSec        float64
	playbackRate       float64
	updatedAtUnixMs    int64
	seq                int64
	nextJoinSeq        int64
	createdAt          time.Time
	lastActivityAt     time.Time
	participants       map[int64]*watchPartyParticipant
	messages           []watchPartyMessage
	rateBuckets        map[int64][]time.Time
	stateBuckets       map[int64][]time.Time
}

type watchPartySnapshot struct {
	Code               string                  `json:"code"`
	MediaType          string                  `json:"media_type"`
	TitleID            int64                   `json:"title_id"`
	EpisodeID          int64                   `json:"episode_id"`
	RelPath            string                  `json:"rel_path"`
	RootID             string                  `json:"root_id"`
	Title              string                  `json:"title"`
	EpisodeTitle       string                  `json:"episode_title"`
	HostUserID         int64                   `json:"host_user_id"`
	ControllerOnlyHost bool                    `json:"controller_only_host"`
	AllowMemberControl bool                    `json:"allow_member_control"`
	Playing            bool                    `json:"playing"`
	Paused             bool                    `json:"paused"`
	PositionSec        float64                 `json:"position_sec"`
	CurrentPositionSec float64                 `json:"current_position_sec"`
	PlaybackRate       float64                 `json:"playback_rate"`
	PlaybackSpeed      float64                 `json:"playback_speed"`
	UpdatedAtUnixMs    int64                   `json:"updated_at_unix_ms"`
	UpdatedAtMs        int64                   `json:"updated_at_ms"`
	Seq                int64                   `json:"seq"`
	Revision           int64                   `json:"revision"`
	CreatedAt          string                  `json:"created_at"`
	Participants       []watchPartyParticipant `json:"participants"`
	Messages           []watchPartyMessage     `json:"messages"`
}

func newWatchPartyHub() *watchPartyHub {
	return &watchPartyHub{
		nowFn:         time.Now,
		rooms:         make(map[string]*watchPartyRoom),
		lookupBuckets: make(map[int64][]time.Time),
	}
}

func (h *watchPartyHub) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) watchPartyHub() *watchPartyHub {
	if existing, ok := serverWatchParties.Load(s); ok {
		return existing.(*watchPartyHub)
	}
	created := newWatchPartyHub()
	actual, _ := serverWatchParties.LoadOrStore(s, created)
	return actual.(*watchPartyHub)
}

func (s *Server) resetWatchParties() {
	if s == nil {
		return
	}
	if existing, ok := serverWatchParties.Load(s); ok {
		h := existing.(*watchPartyHub)
		h.mu.Lock()
		clear(h.rooms)
		h.mu.Unlock()
	}
}

func (h *watchPartyHub) pruneLocked(now time.Time) {
	cutoff := now.Add(-watchPartyIdleTTL)
	for code, rm := range h.rooms {
		if rm.lastActivityAt.Before(cutoff) || len(rm.participants) == 0 {
			delete(h.rooms, code)
		}
	}
}

// roomsJoinedLocked counts the rooms the user sits in, leaving out the room with code except.
func (h *watchPartyHub) roomsJoinedLocked(userID int64, except string) int {
	n := 0
	for code, rm := range h.rooms {
		if code == except {
			continue
		}
		if _, in := rm.participants[userID]; in {
			n++
		}
	}
	return n
}

// atRoomLimitLocked reports whether the user sits in too many rooms. Closing the player does not
// leave a room, so rooms the user has not checked in to for a while are left for them first.
func (h *watchPartyHub) atRoomLimitLocked(userID int64, except string, now time.Time) bool {
	if h.roomsJoinedLocked(userID, except) < watchPartyMaxJoinedUser {
		return false
	}
	cutoff := now.Add(-watchPartyUnseenAfter)
	for code, rm := range h.rooms {
		p, in := rm.participants[userID]
		if !in || code == except || !p.LastSeen.Before(cutoff) {
			continue
		}
		delete(rm.participants, userID)
		if len(rm.participants) == 0 {
			delete(h.rooms, code)
			continue
		}
		rm.replaceMissingHostLocked()
	}
	return h.roomsJoinedLocked(userID, except) >= watchPartyMaxJoinedUser
}

// replaceMissingHostLocked hands the room to whoever has been in it longest once the host is gone.
func (rm *watchPartyRoom) replaceMissingHostLocked() {
	if _, in := rm.participants[rm.hostUserID]; in {
		return
	}
	var oldest *watchPartyParticipant
	for _, p := range rm.participants {
		if oldest == nil || p.JoinedSeq < oldest.JoinedSeq {
			oldest = p
		}
	}
	if oldest != nil {
		rm.hostUserID = oldest.UserID
	}
}

func generateWatchPartyCode() (string, error) {
	var raw [watchPartyCodeLength]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var out [watchPartyCodeLength]byte
	for i, b := range raw {
		out[i] = watchPartyCodeAlphabet[int(b)&31]
	}
	return string(out[:]), nil
}

func normalizeWatchPartyCode(raw string) (string, bool) {
	c := strings.ToUpper(strings.TrimSpace(raw))
	if len(c) != watchPartyCodeLength {
		return "", false
	}
	for i := 0; i < len(c); i++ {
		if strings.IndexByte(watchPartyCodeAlphabet, c[i]) < 0 {
			return "", false
		}
	}
	return c, true
}

func clampWatchPartyRate(rate float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return 1.0
	}
	if rate < 0.5 {
		return 0.5
	}
	if rate > 2.0 {
		return 2.0
	}
	return math.Round(rate*100) / 100
}

func clampWatchPartyPos(pos float64) (float64, error) {
	if math.IsNaN(pos) || math.IsInf(pos, 0) || pos < 0 || pos > 86400 {
		return 0, errors.New("position_sec must be between 0 and 86400")
	}
	return math.Round(pos*1000) / 1000, nil
}

func (rm *watchPartyRoom) livePositionLocked(now time.Time) float64 {
	pos := rm.positionSec
	if rm.playing {
		elapsedMs := now.UnixMilli() - rm.updatedAtUnixMs
		if elapsedMs > 0 {
			pos += (float64(elapsedMs) / 1000.0) * rm.playbackRate
		}
	}
	return math.Round(pos*1000) / 1000
}

func (rm *watchPartyRoom) snapshotLocked(now time.Time) watchPartySnapshot {
	parts := make([]watchPartyParticipant, 0, len(rm.participants))
	for _, p := range rm.participants {
		cp := *p
		cp.IsHost = p.UserID == rm.hostUserID
		cp.LastSeenAt = p.LastSeen.UTC().Format(time.RFC3339)
		parts = append(parts, cp)
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].IsHost != parts[j].IsHost {
			return parts[i].IsHost
		}
		return parts[i].JoinedSeq < parts[j].JoinedSeq
	})

	msgs := rm.messages
	if len(msgs) > watchPartySnapshotMsgCap {
		msgs = msgs[len(msgs)-watchPartySnapshotMsgCap:]
	}
	msgCopy := make([]watchPartyMessage, len(msgs))
	copy(msgCopy, msgs)

	return watchPartySnapshot{
		Code:               rm.code,
		MediaType:          rm.mediaType,
		TitleID:            rm.titleID,
		EpisodeID:          rm.episodeID,
		RelPath:            rm.relPath,
		RootID:             rm.rootID,
		Title:              rm.title,
		EpisodeTitle:       rm.episodeTitle,
		HostUserID:         rm.hostUserID,
		ControllerOnlyHost: rm.controllerOnlyHost,
		AllowMemberControl: !rm.controllerOnlyHost,
		Playing:            rm.playing,
		Paused:             !rm.playing,
		PositionSec:        rm.positionSec,
		CurrentPositionSec: rm.livePositionLocked(now),
		PlaybackRate:       rm.playbackRate,
		PlaybackSpeed:      rm.playbackRate,
		UpdatedAtUnixMs:    rm.updatedAtUnixMs,
		UpdatedAtMs:        rm.updatedAtUnixMs,
		Seq:                rm.seq,
		Revision:           rm.seq,
		CreatedAt:          rm.createdAt.UTC().Format(time.RFC3339),
		Participants:       parts,
		Messages:           msgCopy,
	}
}

type watchPartyMediaBinding struct {
	mediaType    string
	titleID      int64
	episodeID    int64
	relPath      string
	rootID       string
	title        string
	episodeTitle string
}

func sanitizeWatchPartyLabel(raw string, maxRunes int) string {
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

func (s *Server) resolveWatchPartyBinding(ctx context.Context, in watchPartyMediaBinding) (watchPartyMediaBinding, error) {
	out := watchPartyMediaBinding{
		mediaType:    strings.ToLower(strings.TrimSpace(in.mediaType)),
		titleID:      in.titleID,
		episodeID:    in.episodeID,
		rootID:       sanitizeWatchPartyLabel(in.rootID, 64),
		title:        sanitizeWatchPartyLabel(in.title, 240),
		episodeTitle: sanitizeWatchPartyLabel(in.episodeTitle, 240),
	}
	rawRel := strings.TrimSpace(in.relPath)
	if rawRel != "" {
		if len(rawRel) > 1024 || strings.ContainsAny(rawRel, "\x00\r\n") {
			return watchPartyMediaBinding{}, errors.New("invalid rel_path")
		}
		for _, seg := range strings.Split(strings.ReplaceAll(rawRel, "\\", "/"), "/") {
			if seg == ".." {
				return watchPartyMediaBinding{}, errors.New("path traversal is forbidden")
			}
		}
		out.relPath = normalizeRelPath(rawRel)
	}
	if out.titleID <= 0 && out.episodeID <= 0 && out.relPath == "" {
		return watchPartyMediaBinding{}, errors.New("title_id, episode_id, or rel_path is required")
	}

	readDB := s.db.ReadMain()
	if out.episodeID > 0 {
		var dbTitleID int64
		var epName, epPath, epRoot, seriesTitle string
		if err := readDB.QueryRowContext(ctx, `
			SELECT e.title_id, COALESCE(e.name, ''), COALESCE(e.file_path, ''), COALESCE(e.root_id, ''), COALESCE(t.title, '')
			FROM episodes e
			INNER JOIN titles t ON t.id = e.title_id
			WHERE e.id = ?`,
			out.episodeID,
		).Scan(&dbTitleID, &epName, &epPath, &epRoot, &seriesTitle); err == nil {
			if out.titleID > 0 && out.titleID != dbTitleID {
				return watchPartyMediaBinding{}, errors.New("episode does not belong to requested title")
			}
			normEpPath := ""
			if epPath != "" {
				normEpPath = normalizeRelPath(epPath)
			}
			if out.relPath != "" && normEpPath != "" && out.relPath != normEpPath {
				return watchPartyMediaBinding{}, errors.New("rel_path does not match requested episode")
			}
			out.mediaType = "tv"
			out.titleID = dbTitleID
			out.title = seriesTitle
			out.episodeTitle = epName
			if out.relPath == "" && normEpPath != "" {
				out.relPath = normEpPath
			}
			if out.rootID == "" && epRoot != "" {
				out.rootID = epRoot
			}
		} else {
			return watchPartyMediaBinding{}, errors.New("episode not found")
		}
	}

	if out.relPath != "" {
		meta := s.resolveWatchMediaMeta(ctx, out.rootID, out.relPath)
		if out.titleID > 0 && meta.titleID > 0 && out.titleID != meta.titleID {
			return watchPartyMediaBinding{}, errors.New("rel_path does not belong to requested title")
		}
		if out.titleID <= 0 && meta.titleID > 0 {
			out.titleID = meta.titleID
		}
		if meta.title != "" {
			out.title = meta.title
		}
		if out.mediaType == "" && meta.mediaType != "" {
			out.mediaType = meta.mediaType
		}
		if out.episodeTitle == "" && meta.episodeTitle != "" {
			out.episodeTitle = meta.episodeTitle
		}
		if out.episodeID <= 0 && out.mediaType == "tv" {
			scope := library.RootID(strings.TrimSpace(out.rootID))
			cond, extra := kidRootCond("x", scope)
			args := append([]any{out.relPath}, extra...)
			_ = readDB.QueryRowContext(ctx,
				"SELECT x.id FROM episodes x WHERE x.file_path = ? AND "+cond+" LIMIT 1",
				args...,
			).Scan(&out.episodeID)
		}
	}

	if out.titleID > 0 && (out.title == "" || out.mediaType == "" || out.relPath == "") {
		var dbType, dbTitle string
		if err := readDB.QueryRowContext(ctx,
			"SELECT COALESCE(media_type, 'movie'), COALESCE(title, '') FROM titles WHERE id = ?",
			out.titleID,
		).Scan(&dbType, &dbTitle); err == nil {
			if out.mediaType == "" {
				out.mediaType = dbType
			}
			if out.title == "" {
				out.title = dbTitle
			}
		}
		if out.relPath == "" && out.mediaType == "movie" {
			var slPath, slRoot string
			if err := readDB.QueryRowContext(ctx,
				"SELECT COALESCE(file_path, ''), COALESCE(root_id, '') FROM slots WHERE title_id = ? AND file_path != '' ORDER BY id ASC LIMIT 1",
				out.titleID,
			).Scan(&slPath, &slRoot); err == nil && slPath != "" {
				out.relPath = normalizeRelPath(slPath)
				if out.rootID == "" {
					out.rootID = slRoot
				}
			}
		}
	}

	switch out.mediaType {
	case "movie", "tv", "creator", "sports":
	default:
		if out.episodeID > 0 {
			out.mediaType = "tv"
		} else if out.relPath != "" {
			out.mediaType = inferFallbackMediaType(out.relPath)
		} else {
			out.mediaType = "movie"
		}
	}
	if out.title == "" {
		if out.relPath != "" {
			out.title = fallbackTitleFromPath(out.relPath)
		} else {
			out.title = "Watch Party"
		}
	}
	return out, nil
}

// canUserAccessWatchPartyMedia enforces strict title allowlists so child accounts can NEVER host, inspect, or join
// a Watch Party for an unapproved title or uncatalogued file.
func (s *Server) canUserAccessWatchPartyMedia(ctx context.Context, user *auth.User, b watchPartyMediaBinding) bool {
	if user == nil || user.ID <= 0 {
		return false
	}
	allowed := s.visibleTitleIDs(ctx, user)
	if allowed == nil {
		return true
	}
	checked := false
	if b.titleID > 0 {
		if !allowed[b.titleID] {
			return false
		}
		checked = true
	}
	if b.episodeID > 0 {
		var epTitleID int64
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT title_id FROM episodes WHERE id = ?", b.episodeID).Scan(&epTitleID); err != nil || !allowed[epTitleID] {
			return false
		}
		checked = true
	}
	if b.relPath != "" {
		if !s.kidCanAccessFileIn(ctx, user, library.RootID(strings.TrimSpace(b.rootID)), b.relPath) {
			return false
		}
		checked = true
	}
	return checked
}

// allowWatchPartyOrPlayerSSE reports whether a non-owner SSE subscriber may receive a Watch Party or player termination event.
func (s *Server) allowWatchPartyOrPlayerSSE(user *auth.User, ev events.Event) bool {
	if s == nil || user == nil || user.ID <= 0 {
		return false
	}
	switch ev.Type {
	case "player.stream_terminated":
		switch v := ev.Data["user_id"].(type) {
		case int64:
			return v == user.ID
		case float64:
			return int64(v) == user.ID
		}
		return false
	case "watch_party.updated", "watch_party.state", "watch_party.chat":
		code, _ := ev.Data["code"].(string)
		if code == "" {
			return false
		}
		h := s.watchPartyHub()
		h.mu.Lock()
		defer h.mu.Unlock()
		rm, ok := h.rooms[code]
		if !ok {
			return false
		}
		_, inRoom := rm.participants[user.ID]
		return inRoom
	default:
		return false
	}
}

// handleCreateWatchPartyRoom serves POST /api/v1/watch-party/rooms.
func (s *Server) handleCreateWatchPartyRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		MediaType          string   `json:"media_type"`
		TitleID            int64    `json:"title_id"`
		EpisodeID          int64    `json:"episode_id"`
		RelPath            string   `json:"rel_path"`
		RootID             string   `json:"root_id"`
		Title              string   `json:"title"`
		EpisodeTitle       string   `json:"episode_title"`
		PosterURL          string   `json:"poster_url"`
		ControllerOnlyHost *bool    `json:"controller_only_host"`
		Playing            *bool    `json:"playing"`
		Paused             *bool    `json:"paused"`
		PositionSec        *float64 `json:"position_sec"`
		PositionS          *float64 `json:"position_s"`
		PlaybackRate       *float64 `json:"playback_rate"`
		PlaybackSpeed      *float64 `json:"playback_speed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	rawPos := 0.0
	if body.PositionSec != nil {
		rawPos = *body.PositionSec
	} else if body.PositionS != nil {
		rawPos = *body.PositionS
	}
	posSec, err := clampWatchPartyPos(rawPos)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rate := 1.0
	if body.PlaybackRate != nil {
		rate = clampWatchPartyRate(*body.PlaybackRate)
	} else if body.PlaybackSpeed != nil {
		rate = clampWatchPartyRate(*body.PlaybackSpeed)
	}
	playing := false
	if body.Playing != nil {
		playing = *body.Playing
	} else if body.Paused != nil {
		playing = !*body.Paused
	}
	controllerOnlyHost := true
	if body.ControllerOnlyHost != nil {
		controllerOnlyHost = *body.ControllerOnlyHost
	}

	binding, err := s.resolveWatchPartyBinding(r.Context(), watchPartyMediaBinding{
		mediaType:    body.MediaType,
		titleID:      body.TitleID,
		episodeID:    body.EpisodeID,
		relPath:      body.RelPath,
		rootID:       body.RootID,
		title:        body.Title,
		episodeTitle: body.EpisodeTitle,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.canUserAccessWatchPartyMedia(r.Context(), user, binding) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	hostedByUser := 0
	for existingCode, existingRoom := range hub.rooms {
		if existingRoom.hostUserID == user.ID {
			if len(existingRoom.participants) <= 1 {
				delete(hub.rooms, existingCode)
				continue
			}
			hostedByUser++
		}
	}
	if hostedByUser >= watchPartyMaxHostedUser || hub.atRoomLimitLocked(user.ID, "", now) {
		hub.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "leave or close one of your active watch party rooms before starting another")
		return
	}
	if len(hub.rooms) >= watchPartyMaxRooms {
		hub.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "maximum active watch party rooms reached; try again later")
		return
	}
	var code string
	for attempt := 0; attempt < 16; attempt++ {
		cand, cerr := generateWatchPartyCode()
		if cerr != nil {
			hub.mu.Unlock()
			writeError(w, http.StatusInternalServerError, "could not generate room code")
			return
		}
		if _, exists := hub.rooms[cand]; !exists {
			code = cand
			break
		}
	}
	if code == "" {
		hub.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "could not allocate unique room code")
		return
	}

	rm := &watchPartyRoom{
		code:               code,
		mediaType:          binding.mediaType,
		titleID:            binding.titleID,
		episodeID:          binding.episodeID,
		relPath:            binding.relPath,
		rootID:             binding.rootID,
		title:              binding.title,
		episodeTitle:       binding.episodeTitle,
		hostUserID:         user.ID,
		controllerOnlyHost: controllerOnlyHost,
		playing:            playing,
		positionSec:        posSec,
		playbackRate:       rate,
		updatedAtUnixMs:    now.UnixMilli(),
		seq:                1,
		nextJoinSeq:        1,
		createdAt:          now,
		lastActivityAt:     now,
		participants: map[int64]*watchPartyParticipant{
			user.ID: {
				UserID:    user.ID,
				Username:  user.Username,
				Role:      user.Role,
				IsHost:    true,
				JoinedAt:  now,
				JoinedSeq: 1,
				LastSeen:  now,
			},
		},
		messages:     make([]watchPartyMessage, 0, 16),
		rateBuckets:  make(map[int64][]time.Time),
		stateBuckets: make(map[int64][]time.Time),
	}
	hub.rooms[code] = rm
	snap := rm.snapshotLocked(now)
	hub.mu.Unlock()

	if s.events != nil {
		_, _ = s.events.Publish(r.Context(), "watch_party.updated", map[string]any{
			"code":         snap.Code,
			"action":       "created",
			"host_user_id": snap.HostUserID,
			"title":        snap.Title,
			"participants": snap.Participants,
		}, "watch_party", snap.Code)
	}
	writeJSON(w, http.StatusCreated, snap)
}

// handleGetWatchPartyRoom serves GET /api/v1/watch-party/rooms/{code}.
func (s *Server) handleGetWatchPartyRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	code, valid := normalizeWatchPartyCode(r.PathValue("code"))
	if !valid {
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	rm, exists := hub.rooms[code]
	if !exists {
		if !hub.allowLookupLocked(user.ID, now) {
			hub.mu.Unlock()
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many room lookups; wait a moment")
			return
		}
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	_, isMember := rm.participants[user.ID]
	if !isMember && !hub.allowLookupLocked(user.ID, now) {
		hub.mu.Unlock()
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "too many room lookups; wait a moment")
		return
	}
	binding := watchPartyMediaBinding{
		mediaType: rm.mediaType,
		titleID:   rm.titleID,
		episodeID: rm.episodeID,
		relPath:   rm.relPath,
		rootID:    rm.rootID,
	}
	hub.mu.Unlock()

	if !s.canUserAccessWatchPartyMedia(r.Context(), user, binding) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	hub.mu.Lock()
	rm, exists = hub.rooms[code]
	if !exists {
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	_, inRoom := rm.participants[user.ID]
	if p := rm.participants[user.ID]; inRoom && p != nil {
		p.LastSeen = now
		p.Username = user.Username
		rm.lastActivityAt = now
	}
	snap := rm.snapshotLocked(now)
	if !inRoom && !hasOwnerPrivilege(user) {
		snap.RelPath = ""
		snap.RootID = ""
		snap.Messages = []watchPartyMessage{}
	}
	hub.mu.Unlock()

	writeJSON(w, http.StatusOK, snap)
}

func (h *watchPartyHub) allowLookupLocked(userID int64, now time.Time) bool {
	if h.lookupBuckets == nil {
		h.lookupBuckets = make(map[int64][]time.Time)
	}
	cutoff := now.Add(-watchPartyLookupWindow)
	prev := h.lookupBuckets[userID]
	kept := prev[:0]
	for _, ts := range prev {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= watchPartyLookupMaxTries {
		h.lookupBuckets[userID] = kept
		return false
	}
	h.lookupBuckets[userID] = append(kept, now)
	return true
}

// handleJoinWatchPartyRoom serves POST /api/v1/watch-party/rooms/{code}/join.
func (s *Server) handleJoinWatchPartyRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	code, valid := normalizeWatchPartyCode(r.PathValue("code"))
	if !valid {
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	rm, exists := hub.rooms[code]
	already := false
	if exists {
		_, already = rm.participants[user.ID]
	}
	if !exists || !already {
		if !hub.allowLookupLocked(user.ID, now) {
			hub.mu.Unlock()
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many room lookups; wait a moment")
			return
		}
	}
	if !exists {
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	binding := watchPartyMediaBinding{
		mediaType: rm.mediaType,
		titleID:   rm.titleID,
		episodeID: rm.episodeID,
		relPath:   rm.relPath,
		rootID:    rm.rootID,
	}
	hub.mu.Unlock()

	if !s.canUserAccessWatchPartyMedia(r.Context(), user, binding) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	hub.mu.Lock()
	rm, exists = hub.rooms[code]
	if !exists {
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	if rm.titleID != binding.titleID || rm.episodeID != binding.episodeID || rm.relPath != binding.relPath || rm.rootID != binding.rootID {
		hub.mu.Unlock()
		writeError(w, http.StatusConflict, "watch party media changed while joining; please try again")
		return
	}
	if p, already := rm.participants[user.ID]; already {
		p.LastSeen = now
		p.Username = user.Username
		rm.lastActivityAt = now
	} else {
		if len(rm.participants) >= watchPartyMaxParticipants {
			hub.mu.Unlock()
			writeError(w, http.StatusConflict, "watch party room is full (25 participants max)")
			return
		}
		if hub.atRoomLimitLocked(user.ID, code, now) {
			hub.mu.Unlock()
			writeError(w, http.StatusTooManyRequests, "leave one of your active watch party rooms before joining another")
			return
		}
		rm.nextJoinSeq++
		rm.participants[user.ID] = &watchPartyParticipant{
			UserID:    user.ID,
			Username:  user.Username,
			Role:      user.Role,
			IsHost:    user.ID == rm.hostUserID,
			JoinedAt:  now,
			JoinedSeq: rm.nextJoinSeq,
			LastSeen:  now,
		}
		rm.lastActivityAt = now
	}
	snap := rm.snapshotLocked(now)
	hub.mu.Unlock()

	if s.events != nil {
		s.events.PublishEphemeral("watch_party.updated", map[string]any{
			"code":         snap.Code,
			"action":       "joined",
			"user_id":      user.ID,
			"username":     user.Username,
			"host_user_id": snap.HostUserID,
			"participants": snap.Participants,
		}, "watch_party", snap.Code)
	}
	writeJSON(w, http.StatusOK, snap)
}

// handleUpdateWatchPartyState serves POST /api/v1/watch-party/rooms/{code}/state.
func (s *Server) handleUpdateWatchPartyState(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	code, valid := normalizeWatchPartyCode(r.PathValue("code"))
	if !valid {
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Playing            *bool    `json:"playing"`
		Paused             *bool    `json:"paused"`
		PositionSec        *float64 `json:"position_sec"`
		PositionS          *float64 `json:"position_s"`
		PlaybackRate       *float64 `json:"playback_rate"`
		PlaybackSpeed      *float64 `json:"playback_speed"`
		MediaType          *string  `json:"media_type"`
		TitleID            *int64   `json:"title_id"`
		Title              *string  `json:"title"`
		EpisodeID          *int64   `json:"episode_id"`
		RelPath            *string  `json:"rel_path"`
		RootID             *string  `json:"root_id"`
		EpisodeTitle       *string  `json:"episode_title"`
		ControllerOnlyHost *bool    `json:"controller_only_host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	posPtr := body.PositionSec
	if posPtr == nil {
		posPtr = body.PositionS
	}
	ratePtr := body.PlaybackRate
	if ratePtr == nil {
		ratePtr = body.PlaybackSpeed
	}
	playingPtr := body.Playing
	if playingPtr == nil && body.Paused != nil {
		v := !*body.Paused
		playingPtr = &v
	}

	var newPos float64
	if posPtr != nil {
		p, err := clampWatchPartyPos(*posPtr)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		newPos = p
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	rm, exists := hub.rooms[code]
	if !exists {
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	if _, inRoom := rm.participants[user.ID]; !inRoom {
		hub.mu.Unlock()
		writeError(w, http.StatusForbidden, "join the watch party room first")
		return
	}
	if rm.controllerOnlyHost && user.ID != rm.hostUserID {
		hub.mu.Unlock()
		writeError(w, http.StatusForbidden, "only the watch party host can control playback")
		return
	}
	curBinding := watchPartyMediaBinding{
		mediaType:    rm.mediaType,
		titleID:      rm.titleID,
		episodeID:    rm.episodeID,
		relPath:      rm.relPath,
		rootID:       rm.rootID,
		title:        rm.title,
		episodeTitle: rm.episodeTitle,
	}
	var kidParticipants []*auth.User
	for _, p := range rm.participants {
		if p.Role == "kid" {
			kidParticipants = append(kidParticipants, &auth.User{ID: p.UserID, Username: p.Username, Role: "kid"})
		}
	}
	hub.mu.Unlock()

	newRelNorm := ""
	if body.RelPath != nil {
		newRelNorm = normalizeRelPath(*body.RelPath)
	}
	mediaChanged := (body.TitleID != nil && *body.TitleID > 0 && *body.TitleID != curBinding.titleID) ||
		(body.EpisodeID != nil && *body.EpisodeID > 0 && *body.EpisodeID != curBinding.episodeID) ||
		(newRelNorm != "" && newRelNorm != curBinding.relPath)
	nextBinding := curBinding
	if mediaChanged {
		cand := curBinding
		if body.MediaType != nil && strings.TrimSpace(*body.MediaType) != "" {
			cand.mediaType = *body.MediaType
		}
		if body.TitleID != nil && *body.TitleID > 0 {
			cand.titleID = *body.TitleID
			cand.title = ""
			if newRelNorm == "" {
				cand.relPath = ""
			}
		} else if newRelNorm != "" && newRelNorm != curBinding.relPath {
			cand.titleID = 0
			cand.title = ""
		}
		if body.Title != nil && strings.TrimSpace(*body.Title) != "" {
			cand.title = *body.Title
		}
		if body.EpisodeID != nil && *body.EpisodeID >= 0 {
			cand.episodeID = *body.EpisodeID
			cand.episodeTitle = ""
		}
		if newRelNorm != "" {
			cand.relPath = newRelNorm
		}
		if body.RootID != nil {
			cand.rootID = *body.RootID
		}
		if body.EpisodeTitle != nil {
			cand.episodeTitle = *body.EpisodeTitle
		}
		resolved, err := s.resolveWatchPartyBinding(r.Context(), cand)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		nextBinding = resolved
	}
	if !s.canUserAccessWatchPartyMedia(r.Context(), user, nextBinding) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	var checkedKids map[int64]bool
	var evictedKids map[int64]bool
	if mediaChanged {
		checkedKids = make(map[int64]bool, len(kidParticipants))
		evictedKids = make(map[int64]bool)
		for _, kp := range kidParticipants {
			checkedKids[kp.ID] = true
			if !s.canUserAccessWatchPartyMedia(r.Context(), kp, nextBinding) {
				evictedKids[kp.ID] = true
			}
		}
	}

	var p *watchPartyParticipant
	for {
		hub.mu.Lock()
		rm, exists = hub.rooms[code]
		if !exists {
			hub.mu.Unlock()
			writeError(w, http.StatusNotFound, "watch party room not found")
			return
		}
		var inRoom bool
		p, inRoom = rm.participants[user.ID]
		if !inRoom {
			hub.mu.Unlock()
			writeError(w, http.StatusForbidden, "join the watch party room first")
			return
		}
		if rm.controllerOnlyHost && user.ID != rm.hostUserID {
			hub.mu.Unlock()
			writeError(w, http.StatusForbidden, "only the watch party host can control playback")
			return
		}
		if mediaChanged {
			var uncheckedKids []*auth.User
			for _, part := range rm.participants {
				if part.Role == "kid" && !checkedKids[part.UserID] {
					uncheckedKids = append(uncheckedKids, &auth.User{
						ID:       part.UserID,
						Username: part.Username,
						Role:     "kid",
					})
				}
			}
			if len(uncheckedKids) > 0 {
				hub.mu.Unlock()
				for _, kp := range uncheckedKids {
					checkedKids[kp.ID] = true
					if !s.canUserAccessWatchPartyMedia(r.Context(), kp, nextBinding) {
						evictedKids[kp.ID] = true
					}
				}
				continue
			}
		}
		break
	}
	if rm.stateBuckets == nil {
		rm.stateBuckets = make(map[int64][]time.Time)
	}
	stCutoff := now.Add(-watchPartyRateWindow)
	stPrev := rm.stateBuckets[user.ID]
	stKept := stPrev[:0]
	for _, ts := range stPrev {
		if !ts.Before(stCutoff) {
			stKept = append(stKept, ts)
		}
	}
	if len(stKept) >= watchPartyRateMaxStates {
		rm.stateBuckets[user.ID] = stKept
		hub.mu.Unlock()
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "updating playback state too fast; wait a moment")
		return
	}
	rm.stateBuckets[user.ID] = append(stKept, now)

	liveBefore := rm.livePositionLocked(now)
	if posPtr != nil {
		rm.positionSec = newPos
	} else {
		rm.positionSec = liveBefore
	}
	if playingPtr != nil {
		rm.playing = *playingPtr
	}
	if ratePtr != nil {
		rm.playbackRate = clampWatchPartyRate(*ratePtr)
	}
	if body.ControllerOnlyHost != nil && user.ID == rm.hostUserID {
		rm.controllerOnlyHost = *body.ControllerOnlyHost
	}
	if mediaChanged {
		rm.mediaType = nextBinding.mediaType
		rm.titleID = nextBinding.titleID
		rm.episodeID = nextBinding.episodeID
		rm.relPath = nextBinding.relPath
		rm.rootID = nextBinding.rootID
		rm.title = nextBinding.title
		rm.episodeTitle = nextBinding.episodeTitle
		for kidID := range evictedKids {
			delete(rm.participants, kidID)
		}
		rm.replaceMissingHostLocked()
	}
	rm.updatedAtUnixMs = now.UnixMilli()
	rm.lastActivityAt = now
	rm.seq++
	p.LastSeen = now
	snap := rm.snapshotLocked(now)
	hub.mu.Unlock()

	if s.events != nil {
		s.events.PublishEphemeral("watch_party.state", map[string]any{
			"code":                 snap.Code,
			"seq":                  snap.Seq,
			"revision":             snap.Revision,
			"playing":              snap.Playing,
			"paused":               snap.Paused,
			"position_sec":         snap.PositionSec,
			"current_position_sec": snap.CurrentPositionSec,
			"playback_rate":        snap.PlaybackRate,
			"playback_speed":       snap.PlaybackSpeed,
			"updated_at_unix_ms":   snap.UpdatedAtUnixMs,
			"updated_at_ms":        snap.UpdatedAtMs,
			"title_id":             snap.TitleID,
			"episode_id":           snap.EpisodeID,
			"rel_path":             snap.RelPath,
			"root_id":              snap.RootID,
			"media_type":           snap.MediaType,
			"title":                snap.Title,
			"episode_title":        snap.EpisodeTitle,
			"controller_only_host": snap.ControllerOnlyHost,
			"allow_member_control": snap.AllowMemberControl,
			"updated_by":           user.Username,
		}, "watch_party", snap.Code)
	}
	writeJSON(w, http.StatusOK, snap)
}

func sanitizeWatchPartyChat(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if utf8.RuneCountInString(cleaned) > watchPartyMaxChatRunes {
		runes := []rune(cleaned)
		cleaned = strings.TrimSpace(string(runes[:watchPartyMaxChatRunes]))
	}
	return cleaned
}

var allowedWatchPartyReactions = map[string]bool{
	"👍":  true,
	"🔥":  true,
	"😂":  true,
	"😱":  true,
	"❤️": true,
	"❤":  true,
	"👏":  true,
}

// handleReactWatchPartyRoom serves POST /api/v1/watch-party/rooms/{code}/react.
func (s *Server) handleReactWatchPartyRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	code, valid := normalizeWatchPartyCode(r.PathValue("code"))
	if !valid {
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Emoji    string `json:"emoji"`
		Reaction string `json:"reaction"`
		Text     string `json:"text"`
		Message  string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	emoji := strings.TrimSpace(body.Emoji)
	if emoji == "" {
		emoji = strings.TrimSpace(body.Reaction)
	}
	chatText := body.Text
	if strings.TrimSpace(chatText) == "" {
		chatText = body.Message
	}

	var kind, content string
	if emoji != "" && strings.TrimSpace(chatText) == "" {
		content = sanitizeWatchPartyChat(emoji)
		if allowedWatchPartyReactions[content] {
			kind = "reaction"
		} else {
			kind = "chat"
		}
	} else {
		content = sanitizeWatchPartyChat(chatText)
		if allowedWatchPartyReactions[content] {
			kind = "reaction"
		} else {
			kind = "chat"
		}
	}
	if content == "" {
		writeError(w, http.StatusBadRequest, "emoji or message text is required")
		return
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	rm, exists := hub.rooms[code]
	if !exists {
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	p, inRoom := rm.participants[user.ID]
	if !inRoom {
		hub.mu.Unlock()
		writeError(w, http.StatusForbidden, "join the watch party room first")
		return
	}

	// Enforce 10 messages per 10s sliding window per user.
	cutoff := now.Add(-watchPartyRateWindow)
	prev := rm.rateBuckets[user.ID]
	kept := prev[:0]
	for _, ts := range prev {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= watchPartyRateMaxMsgs {
		rm.rateBuckets[user.ID] = kept
		hub.mu.Unlock()
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "sending reactions or messages too fast; wait a moment")
		return
	}
	rm.rateBuckets[user.ID] = append(kept, now)

	hub.nextMsg++
	var msgEmoji, msgText string
	if kind == "reaction" {
		msgEmoji = content
		msgText = content
	} else {
		msgText = content
	}
	msg := watchPartyMessage{
		ID:        hub.nextMsg,
		UserID:    user.ID,
		Username:  user.Username,
		Kind:      kind,
		Emoji:     msgEmoji,
		Text:      msgText,
		CreatedAt: now.UTC().Format(time.RFC3339),
	}
	if len(rm.messages) >= watchPartyMaxMessages {
		copy(rm.messages, rm.messages[1:])
		rm.messages[len(rm.messages)-1] = msg
	} else {
		rm.messages = append(rm.messages, msg)
	}
	p.LastSeen = now
	rm.lastActivityAt = now
	hub.mu.Unlock()

	if s.events != nil {
		s.events.PublishEphemeral("watch_party.chat", map[string]any{
			"code":    code,
			"chat":    msg,
			"message": msg,
		}, "watch_party", code)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code":    code,
		"chat":    msg,
		"message": msg,
	})
}

// handleLeaveWatchPartyRoom serves POST /api/v1/watch-party/rooms/{code}/leave.
func (s *Server) handleLeaveWatchPartyRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	code, valid := normalizeWatchPartyCode(r.PathValue("code"))
	if !valid {
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}

	hub := s.watchPartyHub()
	now := hub.now()

	hub.mu.Lock()
	hub.pruneLocked(now)
	rm, exists := hub.rooms[code]
	if !exists {
		if !hub.allowLookupLocked(user.ID, now) {
			hub.mu.Unlock()
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many room lookups; wait a moment")
			return
		}
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	if _, inRoom := rm.participants[user.ID]; !inRoom {
		if !hub.allowLookupLocked(user.ID, now) {
			hub.mu.Unlock()
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many room lookups; wait a moment")
			return
		}
		hub.mu.Unlock()
		writeError(w, http.StatusNotFound, "watch party room not found")
		return
	}
	delete(rm.participants, user.ID)

	if len(rm.participants) == 0 {
		delete(hub.rooms, code)
		hub.mu.Unlock()
		if s.events != nil {
			s.events.PublishEphemeral("watch_party.updated", map[string]any{
				"code":   code,
				"action": "closed",
			}, "watch_party", code)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"left":         true,
			"closed":       true,
			"host_user_id": int64(0),
		})
		return
	}

	rm.replaceMissingHostLocked()
	rm.lastActivityAt = now
	newHostID := rm.hostUserID
	snap := rm.snapshotLocked(now)
	hub.mu.Unlock()

	if s.events != nil {
		s.events.PublishEphemeral("watch_party.updated", map[string]any{
			"code":         code,
			"action":       "left",
			"user_id":      user.ID,
			"host_user_id": newHostID,
			"participants": snap.Participants,
		}, "watch_party", code)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"left":         true,
		"closed":       false,
		"host_user_id": newHostID,
	})
}
