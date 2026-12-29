package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	watchLiveWindow        = 45 * time.Second
	watchRecentWindow      = 15 * time.Minute
	watchStopTombstoneTTL  = 60 * time.Second
	watchSessionIdleSplit  = 30 * time.Minute
	watchPersistInterval   = 45 * time.Second
	watchMinLogSeconds     = 20
	watchMaxTickCreditSec  = 90.0
	watchMaxHeartbeatsCap  = 2048
	watchMaxAccumCap       = 4096
	watchMaxClientNameRune = 64

	// watchModeScreenTime marks rows that hold only seconds watched, for the daily screen-time limit.
	// They carry no title or device and never appear in the statistics.
	watchModeScreenTime = "screen_time"
	// watchScreenTimeKeep covers "today" in every time zone.
	watchScreenTimeKeep = 48 * time.Hour

	// dailyLimitUsersSQL selects the accounts that have a daily screen-time limit.
	dailyLimitUsersSQL = `SELECT id FROM users WHERE CASE WHEN json_valid(curfew_json)
		THEN json_extract(curfew_json, '$.enabled') = 1 AND json_extract(curfew_json, '$.daily_limit_min') > 0
		ELSE 0 END`
)

var serverWatchTrackers sync.Map // map[*Server]*watchTracker

type ipSighting struct {
	isLAN  bool
	seenAt time.Time
}

type activeDirectStream struct {
	id         uint64
	directKey  string
	userID     int64
	username   string
	role       string
	rootID     string
	relPath    string
	clientName string
	ipHash     string
	isLAN      bool
	startedAt  time.Time
	cancel     func()
	meta       watchMediaMeta
}

type liveHeartbeat struct {
	key        string // directKey, "ondemand:<id>", or "peer:<peerID>:<item>"
	directKey  string // non-empty for file/device direct streams
	streamID   string // stoppable stream ID: "direct:<key>", "ondemand:<id>", "peer:<peerID>"
	userID     int64
	username   string
	role       string
	rootID     string
	relPath    string
	playMode   string
	clientName string
	positionS  float64
	durationS  float64
	paused     bool
	isLAN      bool
	startedAt  time.Time
	updatedAt  time.Time
	recentIPs  map[string]ipSighting // ipHash -> sighting (in-memory only)
	meta       watchMediaMeta
}

type watchMediaMeta struct {
	resolved     bool
	mediaType    string
	titleID      int64
	tmdbID       int64
	title        string
	year         int
	season       int
	episode      int
	episodeTitle string
	posterURL    string
}

type watchAccumSession struct {
	sessionKey         string
	userID             int64
	username           string
	rootID             string
	relPath            string
	ondemandID         string
	playMode           string
	clientName         string
	startedAt          time.Time
	lastTickAt         time.Time
	lastPosS           float64
	hasPos             bool
	durationS          float64
	watchedFloat       float64
	completed          bool
	persistedSec       int
	persistedCompleted bool
	lastPersistAt      time.Time
	meta               watchMediaMeta
}

type watchHistoryRow struct {
	sessionKey   string
	userID       int64
	username     string
	mediaType    string
	titleID      int64
	tmdbID       int64
	title        string
	year         int
	season       int
	episode      int
	episodeTitle string
	posterURL    string
	relPath      string
	playMode     string
	clientName   string
	startedAt    string
	updatedAt    string
	watchedSec   int
	durationS    float64
	completed    int
}

type watchStopTombstone struct {
	until   time.Time
	message string
}

type watchTracker struct {
	mu         sync.Mutex
	salt       [32]byte
	nowFn      func() time.Time
	nextStream uint64
	streams    map[uint64]*activeDirectStream
	tombstones map[string]watchStopTombstone
	heartbeats map[string]*liveHeartbeat
	sessions   map[string]*watchAccumSession
}

func newWatchTracker() *watchTracker {
	t := &watchTracker{
		nowFn:      time.Now,
		streams:    make(map[uint64]*activeDirectStream),
		tombstones: make(map[string]watchStopTombstone),
		heartbeats: make(map[string]*liveHeartbeat),
		sessions:   make(map[string]*watchAccumSession),
	}
	_, _ = rand.Read(t.salt[:])
	return t
}

func (t *watchTracker) now() time.Time {
	if t.nowFn != nil {
		return t.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) watchTracker() *watchTracker {
	if existing, ok := serverWatchTrackers.Load(s); ok {
		return existing.(*watchTracker)
	}
	created := newWatchTracker()
	actual, _ := serverWatchTrackers.LoadOrStore(s, created)
	return actual.(*watchTracker)
}

func (s *Server) resetWatchStatsState() {
	if s == nil {
		return
	}
	if existing, ok := serverWatchTrackers.Load(s); ok {
		tr := existing.(*watchTracker)
		tr.mu.Lock()
		cancels := make([]func(), 0, len(tr.streams))
		for _, st := range tr.streams {
			if st.cancel != nil {
				cancels = append(cancels, st.cancel)
			}
		}
		clear(tr.streams)
		clear(tr.tombstones)
		clear(tr.heartbeats)
		clear(tr.sessions)
		tr.mu.Unlock()
		for _, c := range cancels {
			c()
		}
	}
}

// hasDailyLimit reports whether the account has a daily screen-time limit.
func (s *Server) hasDailyLimit(ctx context.Context, userID int64) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	var limited bool
	err := s.db.ReadMain().QueryRowContext(ctx, "SELECT ? IN ("+dailyLimitUsersSQL+")", userID).Scan(&limited)
	return err == nil && limited
}

// watchStatsEnabled reads general.watch_stats_enabled (default true).
func (s *Server) watchStatsEnabled(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return true
	}
	var raw string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'watch_stats_enabled'",
	).Scan(&raw)
	if err != nil {
		return true
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	var b bool
	if json.Unmarshal([]byte(raw), &b) == nil {
		return b
	}
	var str string
	if json.Unmarshal([]byte(raw), &str) == nil {
		switch strings.ToLower(strings.TrimSpace(str)) {
		case "false", "0", "off", "no":
			return false
		case "true", "1", "on", "yes":
			return true
		}
	}
	return true
}

func directStreamKey(userID int64, rootID, relPath string) string {
	normRel := normalizeRelPath(relPath)
	normRoot := strings.TrimSpace(rootID)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", userID, normRoot, normRel)))
	return hex.EncodeToString(sum[:16])
}

func isValidHexToken(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func normalizeWatchPlayMode(raw string, isPeer bool) string {
	if isPeer {
		return "peer"
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "direct_play":
		return "direct_play"
	case "direct_stream", "remux":
		return "direct_stream"
	case "transcode", "hls", "fmp4":
		return "transcode"
	case "ondemand":
		return "ondemand"
	case "peer":
		return "peer"
	default:
		return "direct_play"
	}
}

func sanitizeClientName(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if utf8.RuneCountInString(cleaned) > watchMaxClientNameRune {
		runes := []rune(cleaned)
		cleaned = string(runes[:watchMaxClientNameRune])
	}
	return strings.TrimSpace(cleaned)
}

func clientNameFromRequest(r *http.Request, preferred string) string {
	if c := sanitizeClientName(preferred); c != "" {
		return c
	}
	if r == nil {
		return "Web Player"
	}
	ua := strings.ToLower(r.UserAgent())
	switch {
	case strings.Contains(ua, "appletv"):
		return "Apple TV"
	case strings.Contains(ua, "ipad"):
		return "iPad"
	case strings.Contains(ua, "iphone"):
		return "iPhone"
	case strings.Contains(ua, "edg/"):
		return "Edge"
	case strings.Contains(ua, "firefox/"):
		return "Firefox"
	case strings.Contains(ua, "chrome/") || strings.Contains(ua, "chromium/"):
		return "Chrome"
	case strings.Contains(ua, "safari/"):
		return "Safari"
	default:
		return "Web Player"
	}
}

func deviceClientLabel(deviceName, platform string) string {
	dn := sanitizeClientName(deviceName)
	pf := sanitizeClientName(platform)
	switch {
	case dn != "" && pf != "" && !strings.Contains(strings.ToLower(dn), strings.ToLower(pf)):
		return sanitizeClientName(dn + " (" + pf + ")")
	case dn != "":
		return dn
	case pf != "":
		return pf
	default:
		return "Connected Device"
	}
}

// hashClientIP hashes the client's remote address using an ephemeral per-boot salt and classifies
// private/loopback addresses as LAN. The raw IP string is never stored.
func (s *Server) hashClientIP(r *http.Request, tr *watchTracker) (ipHash string, isLAN bool) {
	if r == nil || tr == nil {
		return "", true
	}
	raw := strings.TrimSpace(s.requestClientIP(r))
	raw = strings.Trim(raw, "[]")
	if i := strings.IndexByte(raw, '%'); i >= 0 {
		raw = raw[:i]
	}
	if raw == "" {
		return "", true
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", true
	}
	addr = addr.Unmap()
	isLAN = addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified()
	h := sha256.New()
	_, _ = h.Write(tr.salt[:])
	_, _ = h.Write([]byte(addr.String()))
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16]), isLAN
}

func inferFallbackMediaType(relPath string) string {
	clean := strings.ToLower(filepath.ToSlash(strings.TrimSpace(relPath)))
	first, _, _ := strings.Cut(clean, "/")
	switch first {
	case "tv", "shows", "series", "television":
		return "tv"
	case "creators", "channels":
		return "creator"
	case "sports", "events":
		return "sports"
	default:
		return "movie"
	}
}

func fallbackTitleFromPath(relPath string) string {
	base := path.Base(filepath.ToSlash(strings.TrimSpace(relPath)))
	ext := path.Ext(base)
	name := strings.TrimSpace(strings.TrimSuffix(base, ext))
	if name == "" || name == "." || name == "/" {
		return "Untitled"
	}
	return name
}

func (s *Server) resolveWatchMediaMeta(ctx context.Context, rootID, relPath string) watchMediaMeta {
	rel := normalizeRelPath(relPath)
	meta := watchMediaMeta{
		resolved:  true,
		mediaType: inferFallbackMediaType(rel),
		title:     fallbackTitleFromPath(rel),
	}
	if s == nil || s.db == nil || s.db.Main == nil || rel == "" {
		return meta
	}
	if peerID, isPeer := isPeerProgressKey(rel); isPeer {
		meta.mediaType = "movie"
		rest := strings.TrimPrefix(rel, "peer:")
		_, itemID, _ := strings.Cut(rest, "/")
		_ = s.db.ReadMain().QueryRowContext(ctx,
			`SELECT COALESCE(media_type, 'movie'), COALESCE(title, ''), COALESCE(year, 0),
			        COALESCE(poster_url, ''), COALESCE(season, 0), COALESCE(episode, 0), COALESCE(episode_name, '')
			 FROM watch_peer_index WHERE peer_id = ? AND item_id = ? LIMIT 1`,
			peerID, itemID,
		).Scan(&meta.mediaType, &meta.title, &meta.year, &meta.posterURL, &meta.season, &meta.episode, &meta.episodeTitle)
		if strings.TrimSpace(meta.title) == "" {
			meta.title = "Shared Media"
		}
		return meta
	}

	scope := library.RootID(strings.TrimSpace(rootID))
	cond, extra := kidRootCond("x", scope)
	args := append([]any{rel}, extra...)

	err := s.db.ReadMain().QueryRowContext(ctx,
		`SELECT t.id, COALESCE(t.media_type, 'movie'), COALESCE(t.tmdb_id, 0),
		        COALESCE(t.title, ''), COALESCE(t.year, 0), COALESCE(t.poster_url, '')
		 FROM slots x
		 INNER JOIN titles t ON t.id = x.title_id
		 WHERE x.file_path = ? AND `+cond+` LIMIT 1`,
		args...,
	).Scan(&meta.titleID, &meta.mediaType, &meta.tmdbID, &meta.title, &meta.year, &meta.posterURL)
	if err == nil {
		if strings.TrimSpace(meta.title) == "" {
			meta.title = fallbackTitleFromPath(rel)
		}
		return meta
	}

	err = s.db.ReadMain().QueryRowContext(ctx,
		`SELECT t.id, COALESCE(t.media_type, 'tv'), COALESCE(t.tmdb_id, 0),
		        COALESCE(t.title, ''), COALESCE(t.year, 0), COALESCE(t.poster_url, ''),
		        COALESCE(x.season_number, 0), COALESCE(x.episode_number, 0), COALESCE(x.name, '')
		 FROM episodes x
		 INNER JOIN titles t ON t.id = x.title_id
		 WHERE x.file_path = ? AND `+cond+` LIMIT 1`,
		args...,
	).Scan(&meta.titleID, &meta.mediaType, &meta.tmdbID, &meta.title, &meta.year, &meta.posterURL,
		&meta.season, &meta.episode, &meta.episodeTitle)
	if err == nil {
		if strings.TrimSpace(meta.title) == "" {
			meta.title = fallbackTitleFromPath(rel)
		}
		return meta
	}

	err = s.db.ReadMain().QueryRowContext(ctx,
		`SELECT t.id, COALESCE(t.media_type, 'creator'),
		        COALESCE(t.title, ''), COALESCE(t.poster_url, ''), COALESCE(x.title, '')
		 FROM channel_items x
		 INNER JOIN titles t ON t.id = x.title_id
		 WHERE x.file_path = ? AND `+cond+` LIMIT 1`,
		args...,
	).Scan(&meta.titleID, &meta.mediaType, &meta.title, &meta.posterURL, &meta.episodeTitle)
	if err == nil {
		if strings.TrimSpace(meta.title) == "" {
			meta.title = fallbackTitleFromPath(rel)
		}
		return meta
	}

	return meta
}

func (s *Server) resolveOnDemandMediaMeta(ctx context.Context, mediaType string, titleID, episodeID int64, fileName string) watchMediaMeta {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "" {
		mt = "movie"
	}
	meta := watchMediaMeta{
		resolved:  true,
		mediaType: mt,
		titleID:   titleID,
		title:     fallbackTitleFromPath(fileName),
	}
	if s == nil || s.db == nil || s.db.Main == nil {
		return meta
	}
	if titleID > 0 {
		var dbTitle, dbType, dbPoster string
		var dbTMDB int64
		var dbYear int
		if err := s.db.ReadMain().QueryRowContext(ctx,
			`SELECT COALESCE(media_type, ''), COALESCE(tmdb_id, 0), COALESCE(title, ''), COALESCE(year, 0), COALESCE(poster_url, '')
			 FROM titles WHERE id = ?`,
			titleID,
		).Scan(&dbType, &dbTMDB, &dbTitle, &dbYear, &dbPoster); err == nil {
			if dbType != "" {
				meta.mediaType = dbType
			}
			meta.tmdbID = dbTMDB
			if strings.TrimSpace(dbTitle) != "" {
				meta.title = dbTitle
			}
			meta.year = dbYear
			meta.posterURL = dbPoster
		}
	}
	if episodeID > 0 {
		_ = s.db.ReadMain().QueryRowContext(ctx,
			`SELECT COALESCE(season_number, 0), COALESCE(episode_number, 0), COALESCE(name, '')
			 FROM episodes WHERE id = ?`,
			episodeID,
		).Scan(&meta.season, &meta.episode, &meta.episodeTitle)
	}
	return meta
}

// isDirectStreamStopped reports whether (userID, rootID, relPath) currently has an active 60s stop tombstone.
func (s *Server) isDirectStreamStopped(userID int64, rootID, relPath string) bool {
	stopped, _ := s.directStreamStopReason(userID, rootID, relPath)
	return stopped
}

// directStreamStopReason reports whether (userID, rootID, relPath) has an active 60s stop tombstone and returns any owner message.
func (s *Server) directStreamStopReason(userID int64, rootID, relPath string) (bool, string) {
	if s == nil || userID <= 0 {
		return false, ""
	}
	tr := s.watchTracker()
	dkey := directStreamKey(userID, rootID, relPath)
	now := tr.now()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	ts, ok := tr.tombstones[dkey]
	if !ok {
		return false, ""
	}
	if !now.Before(ts.until) {
		delete(tr.tombstones, dkey)
		return false, ""
	}
	return true, ts.message
}

// beginDirectWatchStream registers an active direct/device HTTP range stream so it appears in Now Playing
// and can be terminated immediately by the server owner or user revocation.
func (s *Server) beginDirectWatchStream(w http.ResponseWriter, r *http.Request, user *auth.User, rootID, relPath, preferredClient string) (context.Context, func()) {
	if s == nil || user == nil || user.ID <= 0 {
		return r.Context(), func() {}
	}
	tr := s.watchTracker()
	now := tr.now()
	normRel := normalizeRelPath(relPath)
	normRoot := strings.TrimSpace(rootID)
	dkey := directStreamKey(user.ID, normRoot, normRel)
	ipHash, isLAN := s.hashClientIP(r, tr)
	clientName := clientNameFromRequest(r, preferredClient)

	tr.mu.Lock()
	var cachedMeta watchMediaMeta
	if hb, ok := tr.heartbeats[dkey]; ok && hb.meta.resolved {
		cachedMeta = hb.meta
	}
	tr.mu.Unlock()
	if !cachedMeta.resolved {
		cachedMeta = s.resolveWatchMediaMeta(r.Context(), normRoot, normRel)
	}

	streamCtx, ctxCancel := context.WithCancel(r.Context())
	rc := http.NewResponseController(w)
	var cancelOnce sync.Once
	cancelFn := func() {
		cancelOnce.Do(func() {
			ctxCancel()
			if rc != nil {
				_ = rc.SetWriteDeadline(time.Now())
			}
		})
	}

	tr.mu.Lock()
	tr.pruneLocked(now)
	tr.nextStream++
	sid := tr.nextStream
	tr.streams[sid] = &activeDirectStream{
		id:         sid,
		directKey:  dkey,
		userID:     user.ID,
		username:   user.Username,
		role:       user.Role,
		rootID:     normRoot,
		relPath:    normRel,
		clientName: clientName,
		ipHash:     ipHash,
		isLAN:      isLAN,
		startedAt:  now,
		cancel:     cancelFn,
		meta:       cachedMeta,
	}
	hb := tr.heartbeats[dkey]
	if hb == nil {
		hb = &liveHeartbeat{
			key:        dkey,
			directKey:  dkey,
			streamID:   "direct:" + dkey,
			userID:     user.ID,
			username:   user.Username,
			role:       user.Role,
			rootID:     normRoot,
			relPath:    normRel,
			playMode:   "direct_play",
			clientName: clientName,
			isLAN:      isLAN,
			startedAt:  now,
			updatedAt:  now,
			recentIPs:  make(map[string]ipSighting),
			meta:       cachedMeta,
		}
		tr.heartbeats[dkey] = hb
	} else {
		hb.updatedAt = now
		hb.isLAN = isLAN
		if clientName != "" {
			hb.clientName = clientName
		}
		if !hb.meta.resolved && cachedMeta.resolved {
			hb.meta = cachedMeta
		}
	}
	recordIPSightingLocked(hb, ipHash, isLAN, now)
	tr.mu.Unlock()

	return streamCtx, func() {
		ctxCancel()
		tr.mu.Lock()
		delete(tr.streams, sid)
		tr.mu.Unlock()
	}
}

func recordIPSightingLocked(hb *liveHeartbeat, ipHash string, isLAN bool, now time.Time) {
	if hb == nil || ipHash == "" {
		return
	}
	if hb.recentIPs == nil {
		hb.recentIPs = make(map[string]ipSighting)
	}
	cutoff := now.Add(-watchLiveWindow)
	for k, v := range hb.recentIPs {
		if v.seenAt.Before(cutoff) {
			delete(hb.recentIPs, k)
		}
	}
	if len(hb.recentIPs) >= 8 {
		if _, exists := hb.recentIPs[ipHash]; !exists {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range hb.recentIPs {
				if oldestKey == "" || v.seenAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.seenAt
				}
			}
			if oldestKey != "" {
				delete(hb.recentIPs, oldestKey)
			}
		}
	}
	hb.recentIPs[ipHash] = ipSighting{isLAN: isLAN, seenAt: now}
}

func (t *watchTracker) pruneLocked(now time.Time) {
	for k, ts := range t.tombstones {
		if !now.Before(ts.until) {
			delete(t.tombstones, k)
		}
	}
	hbCutoff := now.Add(-watchRecentWindow)
	for k, hb := range t.heartbeats {
		if hb.updatedAt.Before(hbCutoff) {
			delete(t.heartbeats, k)
		}
	}
	if len(t.heartbeats) > watchMaxHeartbeatsCap {
		var oldestKey string
		var oldestAt time.Time
		for k, hb := range t.heartbeats {
			if oldestKey == "" || hb.updatedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = hb.updatedAt
			}
		}
		if oldestKey != "" {
			delete(t.heartbeats, oldestKey)
		}
	}
	sessCutoff := now.Add(-2 * watchSessionIdleSplit)
	for k, sess := range t.sessions {
		if sess.lastTickAt.Before(sessCutoff) {
			delete(t.sessions, k)
		}
	}
	if len(t.sessions) > watchMaxAccumCap {
		var oldestKey string
		var oldestAt time.Time
		for k, sess := range t.sessions {
			if oldestKey == "" || sess.lastTickAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = sess.lastTickAt
			}
		}
		if oldestKey != "" {
			delete(t.sessions, oldestKey)
		}
	}
}

func newWatchSessionKey(accumKey string, startedAt time.Time) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", accumKey, startedAt.UnixNano())))
	return hex.EncodeToString(sum[:16])
}

type watchTickInput struct {
	user       *auth.User
	rootID     string
	relPath    string
	ondemandID string
	posS       float64
	hasPos     bool
	durS       float64
	paused     bool
	completed  bool
	playMode   string
	clientName string
	meta       watchMediaMeta
}

func (s *Server) recordWatchProgress(ctx context.Context, r *http.Request, user *auth.User, rootID, relPath string, posS, durS float64, completed, paused bool, rawPlayMode, rawClientName string) {
	if s == nil || user == nil || user.ID <= 0 {
		return
	}
	normRel := normalizeRelPath(relPath)
	if normRel == "" {
		return
	}
	normRoot := strings.TrimSpace(rootID)
	_, isPeer := isPeerProgressKey(normRel)
	playMode := normalizeWatchPlayMode(rawPlayMode, isPeer)
	clientName := clientNameFromRequest(r, rawClientName)

	tr := s.watchTracker()
	dkey := directStreamKey(user.ID, normRoot, normRel)

	tr.mu.Lock()
	var cachedMeta watchMediaMeta
	if hb, ok := tr.heartbeats[dkey]; ok && hb.meta.resolved {
		cachedMeta = hb.meta
	} else if sess, ok := tr.sessions[fmt.Sprintf("file:%d:%s:%s", user.ID, normRoot, normRel)]; ok && sess.meta.resolved {
		cachedMeta = sess.meta
	}
	tr.mu.Unlock()

	if !cachedMeta.resolved {
		cachedMeta = s.resolveWatchMediaMeta(ctx, normRoot, normRel)
	}

	s.processWatchTick(ctx, r, watchTickInput{
		user:       user,
		rootID:     normRoot,
		relPath:    normRel,
		posS:       posS,
		hasPos:     true,
		durS:       durS,
		paused:     paused,
		completed:  completed,
		playMode:   playMode,
		clientName: clientName,
		meta:       cachedMeta,
	})
}

func (s *Server) recordOnDemandKeepalive(ctx context.Context, r *http.Request, user *auth.User, sess *ondemand.ActiveSession, posPtr, durPtr *float64, paused bool, rawClientName string) {
	if s == nil || user == nil || user.ID <= 0 || sess == nil {
		return
	}
	var posS float64
	hasPos := false
	if posPtr != nil && !math.IsNaN(*posPtr) && !math.IsInf(*posPtr, 0) && *posPtr >= 0 {
		posS = *posPtr
		hasPos = true
	}
	durS := sess.Inspect.DurationSeconds
	if durPtr != nil && !math.IsNaN(*durPtr) && !math.IsInf(*durPtr, 0) && *durPtr > 0 && *durPtr <= 86400 {
		durS = *durPtr
	}
	if durS > 0 && hasPos && posS > durS {
		posS = durS
	}
	completed := false
	if durS > 0 && hasPos && (posS >= 0.92*durS || (durS > 300 && durS-posS <= 120)) {
		completed = true
	}
	clientName := clientNameFromRequest(r, rawClientName)

	tr := s.watchTracker()
	hbKey := "ondemand:" + sess.ID
	tr.mu.Lock()
	var cachedMeta watchMediaMeta
	if hb, ok := tr.heartbeats[hbKey]; ok && hb.meta.resolved {
		cachedMeta = hb.meta
	} else if acc, ok := tr.sessions[fmt.Sprintf("ondemand:%d:%s", user.ID, sess.ID)]; ok && acc.meta.resolved {
		cachedMeta = acc.meta
	}
	tr.mu.Unlock()

	if !cachedMeta.resolved {
		cachedMeta = s.resolveOnDemandMediaMeta(ctx, sess.Source.MediaType, sess.Source.TitleID, sess.Source.EpisodeID, sess.FileName)
	}

	s.processWatchTick(ctx, r, watchTickInput{
		user:       user,
		relPath:    sess.FileName,
		ondemandID: sess.ID,
		posS:       posS,
		hasPos:     hasPos,
		durS:       durS,
		paused:     paused,
		completed:  completed,
		playMode:   "ondemand",
		clientName: clientName,
		meta:       cachedMeta,
	})
}

func (s *Server) processWatchTick(ctx context.Context, r *http.Request, in watchTickInput) {
	tr := s.watchTracker()
	now := tr.now()
	ipHash, isLAN := s.hashClientIP(r, tr)

	var hbKey, directKey, streamID, accumKey string
	if in.ondemandID != "" {
		hbKey = "ondemand:" + in.ondemandID
		streamID = "ondemand:" + in.ondemandID
		accumKey = fmt.Sprintf("ondemand:%d:%s", in.user.ID, in.ondemandID)
	} else if peerID, isPeer := isPeerProgressKey(in.relPath); isPeer {
		dkey := directStreamKey(in.user.ID, in.rootID, in.relPath)
		hbKey = dkey
		directKey = dkey
		streamID = fmt.Sprintf("peer:%d", peerID)
		accumKey = fmt.Sprintf("file:%d:%s:%s", in.user.ID, in.rootID, in.relPath)
	} else {
		dkey := directStreamKey(in.user.ID, in.rootID, in.relPath)
		hbKey = dkey
		directKey = dkey
		streamID = "direct:" + dkey
		accumKey = fmt.Sprintf("file:%d:%s:%s", in.user.ID, in.rootID, in.relPath)
	}

	var rowToWrite *watchHistoryRow
	var prevPersistAt time.Time
	var prevPersistedSec int
	var prevPersistedCompleted bool

	tr.mu.Lock()
	tr.pruneLocked(now)

	tombstoned := false
	if directKey != "" {
		if ts, ok := tr.tombstones[directKey]; ok && now.Before(ts.until) {
			tombstoned = true
		}
	}

	if !tombstoned {
		hb := tr.heartbeats[hbKey]
		if hb == nil {
			hb = &liveHeartbeat{
				key:        hbKey,
				directKey:  directKey,
				streamID:   streamID,
				userID:     in.user.ID,
				username:   in.user.Username,
				role:       in.user.Role,
				rootID:     in.rootID,
				relPath:    in.relPath,
				playMode:   in.playMode,
				clientName: in.clientName,
				positionS:  in.posS,
				durationS:  in.durS,
				paused:     in.paused,
				isLAN:      isLAN,
				startedAt:  now,
				updatedAt:  now,
				recentIPs:  make(map[string]ipSighting),
				meta:       in.meta,
			}
			tr.heartbeats[hbKey] = hb
		} else {
			hb.username = in.user.Username
			hb.role = in.user.Role
			if in.playMode != "" {
				hb.playMode = in.playMode
			}
			if in.clientName != "" {
				hb.clientName = in.clientName
			}
			if in.hasPos {
				hb.positionS = in.posS
			}
			if in.durS > 0 {
				hb.durationS = in.durS
			}
			hb.paused = in.paused
			hb.isLAN = isLAN
			hb.updatedAt = now
			if in.meta.resolved {
				hb.meta = in.meta
			}
		}
		recordIPSightingLocked(hb, ipHash, isLAN, now)
	}

	// Accumulate wall-clock clamped watched_sec (split sessions after 30 minutes idle).
	acc := tr.sessions[accumKey]
	if acc == nil || now.Sub(acc.lastTickAt) > watchSessionIdleSplit {
		acc = &watchAccumSession{
			sessionKey: newWatchSessionKey(accumKey, now),
			userID:     in.user.ID,
			username:   in.user.Username,
			rootID:     in.rootID,
			relPath:    in.relPath,
			ondemandID: in.ondemandID,
			playMode:   in.playMode,
			clientName: in.clientName,
			startedAt:  now,
			lastTickAt: now,
			lastPosS:   in.posS,
			hasPos:     in.hasPos,
			durationS:  in.durS,
			completed:  in.completed,
			meta:       in.meta,
		}
		tr.sessions[accumKey] = acc
	} else {
		wallElapsed := now.Sub(acc.lastTickAt).Seconds()
		if wallElapsed < 0 {
			wallElapsed = 0
		}
		if !in.paused && wallElapsed > 0 {
			maxCredit := math.Min(wallElapsed*2.0, watchMaxTickCreditSec)
			var credit float64
			if in.hasPos && acc.hasPos {
				posDelta := in.posS - acc.lastPosS
				if posDelta > 0 {
					credit = math.Min(posDelta, maxCredit)
				}
			} else if !in.hasPos {
				credit = math.Min(wallElapsed, watchMaxTickCreditSec)
			} else {
				credit = math.Min(wallElapsed, maxCredit)
			}
			if credit > 0 {
				acc.watchedFloat += credit
			}
		}
		acc.lastTickAt = now
		if in.hasPos {
			acc.lastPosS = in.posS
			acc.hasPos = true
		}
		if in.durS > 0 {
			acc.durationS = in.durS
		}
		if in.completed {
			acc.completed = true
		}
		acc.username = in.user.Username
		if in.playMode != "" {
			acc.playMode = in.playMode
		}
		if in.clientName != "" {
			acc.clientName = in.clientName
		}
		if in.meta.resolved {
			acc.meta = in.meta
		}
	}

	watchedSec := int(math.Floor(acc.watchedFloat + 1e-6))
	if acc.durationS > 0 && float64(watchedSec) > acc.durationS*2 {
		watchedSec = int(math.Ceil(acc.durationS * 2))
	}
	shouldPersist := false
	if watchedSec >= watchMinLogSeconds || acc.completed {
		newlyCompleted := acc.completed && !acc.persistedCompleted
		intervalElapsed := acc.lastPersistAt.IsZero() || now.Sub(acc.lastPersistAt) >= watchPersistInterval
		if newlyCompleted || (intervalElapsed && (watchedSec > acc.persistedSec || acc.lastPersistAt.IsZero())) {
			shouldPersist = true
		}
	}

	if shouldPersist {
		prevPersistAt = acc.lastPersistAt
		prevPersistedSec = acc.persistedSec
		prevPersistedCompleted = acc.persistedCompleted
		acc.lastPersistAt = now
		acc.persistedSec = watchedSec
		acc.persistedCompleted = acc.completed
		row := buildWatchHistoryRow(acc, watchedSec, now)
		rowToWrite = &row
	}
	tr.mu.Unlock()

	if rowToWrite == nil {
		return
	}
	if !s.watchStatsEnabled(ctx) && !s.hasDailyLimit(ctx, in.user.ID) {
		// Revert persist markers so if re-enabled mid-session or started fresh, opt-out left zero DB state.
		tr.mu.Lock()
		if cur, ok := tr.sessions[accumKey]; ok && cur.sessionKey == rowToWrite.sessionKey {
			cur.lastPersistAt = prevPersistAt
			cur.persistedSec = prevPersistedSec
			cur.persistedCompleted = prevPersistedCompleted
		}
		tr.mu.Unlock()
		return
	}
	if err := s.upsertWatchHistoryRow(ctx, *rowToWrite); err != nil {
		tr.mu.Lock()
		if cur, ok := tr.sessions[accumKey]; ok && cur.sessionKey == rowToWrite.sessionKey {
			cur.lastPersistAt = prevPersistAt
			cur.persistedSec = prevPersistedSec
			cur.persistedCompleted = prevPersistedCompleted
		}
		tr.mu.Unlock()
	}
}

func buildWatchHistoryRow(acc *watchAccumSession, watchedSec int, now time.Time) watchHistoryRow {
	comp := 0
	if acc.completed {
		comp = 1
	}
	mt := acc.meta.mediaType
	if mt == "" {
		mt = inferFallbackMediaType(acc.relPath)
	}
	title := strings.TrimSpace(acc.meta.title)
	if title == "" {
		title = fallbackTitleFromPath(acc.relPath)
	}
	mode := acc.playMode
	if mode == "" {
		mode = "direct_play"
	}
	if watchedSec < 0 {
		watchedSec = 0
	}
	dur := acc.durationS
	if dur < 0 || math.IsNaN(dur) || math.IsInf(dur, 0) {
		dur = 0
	}
	return watchHistoryRow{
		sessionKey:   acc.sessionKey,
		userID:       acc.userID,
		username:     acc.username,
		mediaType:    mt,
		titleID:      acc.meta.titleID,
		tmdbID:       acc.meta.tmdbID,
		title:        title,
		year:         acc.meta.year,
		season:       acc.meta.season,
		episode:      acc.meta.episode,
		episodeTitle: acc.meta.episodeTitle,
		posterURL:    acc.meta.posterURL,
		relPath:      acc.relPath,
		playMode:     mode,
		clientName:   acc.clientName,
		startedAt:    acc.startedAt.UTC().Format(time.RFC3339),
		updatedAt:    now.UTC().Format(time.RFC3339),
		watchedSec:   watchedSec,
		durationS:    dur,
		completed:    comp,
	}
}

// upsertWatchHistoryRow saves a play. With statistics off, only the seconds of accounts with a daily
// screen-time limit are saved.
func (s *Server) upsertWatchHistoryRow(ctx context.Context, r watchHistoryRow) error {
	if s == nil || s.db == nil || s.db.Main == nil {
		return nil
	}
	if !s.watchStatsEnabled(ctx) && !s.hasDailyLimit(ctx, r.userID) {
		return nil
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Double-check opt-out inside the write transaction so a concurrent opt-out toggle never races a pending write.
		var raw string
		if err := tx.QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'watch_stats_enabled'",
		).Scan(&raw); err == nil {
			var enabled bool
			if json.Unmarshal([]byte(strings.TrimSpace(raw)), &enabled) == nil && !enabled {
				return upsertScreenTimeRow(ctx, tx, r)
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO watch_history (
				session_key, user_id, username, media_type, title_id, tmdb_id, title, year,
				season, episode, episode_title, poster_url, rel_path, play_mode, client_name,
				started_at, updated_at, watched_sec, duration_s, completed
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_key) DO UPDATE SET
				username = excluded.username,
				media_type = CASE WHEN excluded.media_type <> '' THEN excluded.media_type ELSE watch_history.media_type END,
				title_id = CASE WHEN excluded.title_id > 0 THEN excluded.title_id ELSE watch_history.title_id END,
				tmdb_id = CASE WHEN excluded.tmdb_id > 0 THEN excluded.tmdb_id ELSE watch_history.tmdb_id END,
				title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE watch_history.title END,
				year = CASE WHEN excluded.year > 0 THEN excluded.year ELSE watch_history.year END,
				season = CASE WHEN excluded.season > 0 THEN excluded.season ELSE watch_history.season END,
				episode = CASE WHEN excluded.episode > 0 THEN excluded.episode ELSE watch_history.episode END,
				episode_title = CASE WHEN excluded.episode_title <> '' THEN excluded.episode_title ELSE watch_history.episode_title END,
				poster_url = CASE WHEN excluded.poster_url <> '' THEN excluded.poster_url ELSE watch_history.poster_url END,
				rel_path = CASE WHEN excluded.rel_path <> '' THEN excluded.rel_path ELSE watch_history.rel_path END,
				play_mode = excluded.play_mode,
				client_name = CASE WHEN excluded.client_name <> '' THEN excluded.client_name ELSE watch_history.client_name END,
				updated_at = excluded.updated_at,
				watched_sec = MAX(watch_history.watched_sec, excluded.watched_sec),
				duration_s = CASE WHEN excluded.duration_s > 0 THEN excluded.duration_s ELSE watch_history.duration_s END,
				completed = MAX(watch_history.completed, excluded.completed)
		`,
			r.sessionKey, r.userID, r.username, r.mediaType, r.titleID, r.tmdbID, r.title, r.year,
			r.season, r.episode, r.episodeTitle, r.posterURL, r.relPath, r.playMode, r.clientName,
			r.startedAt, r.updatedAt, r.watchedSec, r.durationS, r.completed,
		)
		return err
	})
}

func upsertScreenTimeRow(ctx context.Context, tx *sql.Tx, r watchHistoryRow) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO watch_history (session_key, user_id, play_mode, started_at, updated_at, watched_sec)
		SELECT ?, ?, ?, ?, ?, ? WHERE ? IN (`+dailyLimitUsersSQL+`)
		ON CONFLICT(session_key) DO UPDATE SET
			updated_at = excluded.updated_at,
			watched_sec = MAX(watch_history.watched_sec, excluded.watched_sec)`,
		r.sessionKey, r.userID, watchModeScreenTime, r.startedAt, r.updatedAt, r.watchedSec, r.userID,
	)
	return err
}

func (s *Server) flushOnDemandSessionHistory(ctx context.Context, sessionID string, userID int64) {
	if s == nil || sessionID == "" {
		return
	}
	tr := s.watchTracker()
	now := tr.now()
	var rows []watchHistoryRow
	tr.mu.Lock()
	delete(tr.heartbeats, "ondemand:"+sessionID)
	for k, acc := range tr.sessions {
		if acc.ondemandID == sessionID && (userID <= 0 || acc.userID == userID) {
			watchedSec := int(math.Floor(acc.watchedFloat + 1e-6))
			if (watchedSec >= watchMinLogSeconds || acc.completed) && (watchedSec > acc.persistedSec || (acc.completed && !acc.persistedCompleted)) {
				acc.persistedSec = watchedSec
				acc.persistedCompleted = acc.completed
				acc.lastPersistAt = now
				rows = append(rows, buildWatchHistoryRow(acc, watchedSec, now))
			}
			delete(tr.sessions, k)
		}
	}
	tr.mu.Unlock()
	for _, r := range rows {
		_ = s.upsertWatchHistoryRow(ctx, r)
	}
}

func (s *Server) stopDirectKeyStreams(ctx context.Context, dkey string, setTombstone bool, stopMessage string) (int, int64, string) {
	tr := s.watchTracker()
	now := tr.now()
	var cancels []func()
	var rows []watchHistoryRow
	var targetUserID int64
	var targetTitle string

	tr.mu.Lock()
	if setTombstone {
		tr.tombstones[dkey] = watchStopTombstone{
			until:   now.Add(watchStopTombstoneTTL),
			message: stopMessage,
		}
	}
	if hb, ok := tr.heartbeats[dkey]; ok {
		targetUserID = hb.userID
		targetTitle = hb.meta.title
		if targetTitle == "" && hb.relPath != "" {
			targetTitle = fallbackTitleFromPath(hb.relPath)
		}
	}
	for id, st := range tr.streams {
		if st.directKey == dkey {
			if targetUserID == 0 {
				targetUserID = st.userID
			}
			if targetTitle == "" {
				targetTitle = st.meta.title
				if targetTitle == "" && st.relPath != "" {
					targetTitle = fallbackTitleFromPath(st.relPath)
				}
			}
			if st.cancel != nil {
				cancels = append(cancels, st.cancel)
			}
			delete(tr.streams, id)
		}
	}
	delete(tr.heartbeats, dkey)
	for k, acc := range tr.sessions {
		if acc.ondemandID == "" && directStreamKey(acc.userID, acc.rootID, acc.relPath) == dkey {
			if targetUserID == 0 {
				targetUserID = acc.userID
			}
			if targetTitle == "" {
				targetTitle = acc.meta.title
				if targetTitle == "" && acc.relPath != "" {
					targetTitle = fallbackTitleFromPath(acc.relPath)
				}
			}
			watchedSec := int(math.Floor(acc.watchedFloat + 1e-6))
			if (watchedSec >= watchMinLogSeconds || acc.completed) && (watchedSec > acc.persistedSec || (acc.completed && !acc.persistedCompleted)) {
				acc.persistedSec = watchedSec
				acc.persistedCompleted = acc.completed
				acc.lastPersistAt = now
				rows = append(rows, buildWatchHistoryRow(acc, watchedSec, now))
			}
			delete(tr.sessions, k)
		}
	}
	tr.mu.Unlock()

	for _, c := range cancels {
		c()
	}
	for _, r := range rows {
		_ = s.upsertWatchHistoryRow(ctx, r)
	}
	return len(cancels), targetUserID, targetTitle
}

// stopUserWatchStreams cancels all active direct/device streams and live heartbeats belonging to userID.
func (s *Server) stopUserWatchStreams(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	tr := s.watchTracker()
	tr.mu.Lock()
	var cancels []func()
	for id, st := range tr.streams {
		if st.userID == userID {
			if st.cancel != nil {
				cancels = append(cancels, st.cancel)
			}
			delete(tr.streams, id)
		}
	}
	for k, hb := range tr.heartbeats {
		if hb.userID == userID {
			delete(tr.heartbeats, k)
		}
	}
	for k, acc := range tr.sessions {
		if acc.userID == userID {
			delete(tr.sessions, k)
		}
	}
	tr.mu.Unlock()

	for _, c := range cancels {
		c()
	}
}

type watchLiveStream struct {
	ID           string  `json:"id"`
	UserID       int64   `json:"user_id"`
	Username     string  `json:"username"`
	Role         string  `json:"role"`
	MediaType    string  `json:"media_type"`
	TitleID      int64   `json:"title_id"`
	TMDBID       int64   `json:"tmdb_id,omitempty"`
	Title        string  `json:"title"`
	Year         int     `json:"year,omitempty"`
	Season       int     `json:"season,omitempty"`
	Episode      int     `json:"episode,omitempty"`
	EpisodeTitle string  `json:"episode_title,omitempty"`
	PosterURL    string  `json:"poster_url,omitempty"`
	PlayMode     string  `json:"play_mode"`
	ClientName   string  `json:"client_name"`
	Codec        string  `json:"codec,omitempty"`
	WorkerName   string  `json:"worker_name,omitempty"`
	PositionS    float64 `json:"position_s"`
	DurationS    float64 `json:"duration_s"`
	ProgressPct  float64 `json:"progress_pct"`
	Paused       bool    `json:"paused"`
	IsLAN        bool    `json:"is_lan"`
	MultiIP      bool    `json:"multi_ip"`
	CanStop      bool    `json:"can_stop"`
	StartedAt    string  `json:"started_at"`
	UpdatedAt    string  `json:"updated_at"`
}

func computeProgressPct(posS, durS float64) float64 {
	if durS <= 0 || posS <= 0 || math.IsNaN(posS) || math.IsNaN(durS) {
		return 0
	}
	return round1(math.Min(100, math.Max(0, (posS/durS)*100)))
}

func (s *Server) lookupUserRoles(ctx context.Context) map[int64]string {
	roles := make(map[int64]string)
	if s == nil || s.db == nil || s.db.Main == nil {
		return roles
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT id, role FROM users")
	if err != nil {
		return roles
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var role string
		if rows.Scan(&id, &role) == nil {
			roles[id] = role
		}
	}
	return roles
}

// recentPlayModesByUser returns each user's most recent known play_mode within the 15m recent window.
func (s *Server) recentPlayModesByUser() map[int64]string {
	out := make(map[int64]string)
	if s == nil {
		return out
	}
	tr := s.watchTracker()
	now := tr.now()
	cutoff := now.Add(-watchRecentWindow)
	latestAt := make(map[int64]time.Time)

	tr.mu.Lock()
	for _, hb := range tr.heartbeats {
		if hb.updatedAt.Before(cutoff) || hb.playMode == "" {
			continue
		}
		if prev, ok := latestAt[hb.userID]; !ok || hb.updatedAt.After(prev) {
			latestAt[hb.userID] = hb.updatedAt
			out[hb.userID] = hb.playMode
		}
	}
	for _, st := range tr.streams {
		if _, ok := out[st.userID]; !ok {
			out[st.userID] = "direct_play"
		}
	}
	tr.mu.Unlock()
	return out
}

// liveWatchSnapshot merges active On-Demand sessions, Live Transcode (HLS/fMP4) sessions,
// open Direct Play / Device streams, and 45s live heartbeats, and computes privacy-safe multi-IP flags.
func (s *Server) liveWatchSnapshot(ctx context.Context) ([]watchLiveStream, map[int64]bool) {
	if s == nil {
		return []watchLiveStream{}, map[int64]bool{}
	}
	rolesByUser := s.lookupUserRoles(ctx)
	tr := s.watchTracker()
	now := tr.now()
	liveCutoff := now.Add(-watchLiveWindow)

	type hbSnap struct {
		hb        liveHeartbeat
		ipHashes  []string
		openCount int
	}

	tr.mu.Lock()
	tr.pruneLocked(now)

	openByKey := make(map[string][]*activeDirectStream)
	userNonLANIPs := make(map[int64]map[string]bool)
	addUserIP := func(uid int64, role, ipHash string, isLAN bool) {
		if uid <= 0 || isLAN || ipHash == "" {
			return
		}
		if r := rolesByUser[uid]; r != "" {
			role = r
		}
		if role == "owner" {
			return
		}
		set := userNonLANIPs[uid]
		if set == nil {
			set = make(map[string]bool)
			userNonLANIPs[uid] = set
		}
		set[ipHash] = true
	}

	for _, st := range tr.streams {
		cp := *st
		openByKey[st.directKey] = append(openByKey[st.directKey], &cp)
		addUserIP(st.userID, st.role, st.ipHash, st.isLAN)
	}

	hbSnaps := make(map[string]*hbSnap, len(tr.heartbeats))
	for k, hb := range tr.heartbeats {
		openList := openByKey[hb.directKey]
		isLive := !hb.updatedAt.Before(liveCutoff) || (hb.directKey != "" && len(openList) > 0)
		if !isLive {
			continue
		}
		cp := *hb
		cp.recentIPs = nil
		snap := &hbSnap{
			hb:        cp,
			openCount: len(openList),
		}
		for ipH, sight := range hb.recentIPs {
			if !sight.seenAt.Before(liveCutoff) {
				snap.ipHashes = append(snap.ipHashes, ipH)
				addUserIP(hb.userID, hb.role, ipH, sight.isLAN)
			}
		}
		hbSnaps[k] = snap
	}

	// Include open direct streams that have no heartbeat entry yet.
	for dkey, list := range openByKey {
		if _, exists := hbSnaps[dkey]; exists || len(list) == 0 {
			continue
		}
		st := list[0]
		hbSnaps[dkey] = &hbSnap{
			hb: liveHeartbeat{
				key:        dkey,
				directKey:  dkey,
				streamID:   "direct:" + dkey,
				userID:     st.userID,
				username:   st.username,
				role:       st.role,
				rootID:     st.rootID,
				relPath:    st.relPath,
				playMode:   "direct_play",
				clientName: st.clientName,
				isLAN:      st.isLAN,
				startedAt:  st.startedAt,
				updatedAt:  now,
				meta:       st.meta,
			},
			openCount: len(list),
		}
	}
	tr.mu.Unlock()

	multiIPUsers := make(map[int64]bool)
	for uid, ips := range userNonLANIPs {
		if len(ips) >= 2 {
			multiIPUsers[uid] = true
		}
	}

	var transcodeSessions []player.LiveSessionInfo
	if s.liveTranscode != nil {
		transcodeSessions = s.liveTranscode.ListActiveSessions()
	}
	var ondemandSessions []ondemand.SessionInfo
	if s.ondemand != nil {
		ondemandSessions = s.ondemand.ListSessions(ctx, 0, true)
	}

	consumedHB := make(map[string]bool)
	consumedHLS := make(map[string]bool)
	out := make([]watchLiveStream, 0, len(ondemandSessions)+len(transcodeSessions)+len(hbSnaps))

	// 1. Active On-Demand sessions (enriching from matching keepalive heartbeat and companion HLS/fMP4 transcode).
	for _, od := range ondemandSessions {
		hbKey := "ondemand:" + od.ID
		snap := hbSnaps[hbKey]
		if snap != nil {
			consumedHB[hbKey] = true
		}
		var meta watchMediaMeta
		if snap != nil && snap.hb.meta.resolved {
			meta = snap.hb.meta
		} else {
			meta = s.resolveOnDemandMediaMeta(ctx, od.MediaType, od.TitleID, od.EpisodeID, od.FileName)
		}
		var codec, worker string
		var durS, posS float64
		clientName := "Web Player"
		isLAN := true
		paused := false
		updatedAt := od.LastActiveAt
		if snap != nil {
			posS = snap.hb.positionS
			durS = snap.hb.durationS
			paused = snap.hb.paused
			isLAN = snap.hb.isLAN
			if snap.hb.clientName != "" {
				clientName = snap.hb.clientName
			}
			if snap.hb.updatedAt.After(updatedAt) {
				updatedAt = snap.hb.updatedAt
			}
		}
		baseFile := path.Base(filepath.ToSlash(od.FileName))
		for _, ts := range transcodeSessions {
			if ts.UserID == od.UserID && baseFile != "" && ts.Title == baseFile {
				consumedHLS[ts.ID] = true
				codec = ts.Codec
				worker = ts.WorkerName
				if durS <= 0 && ts.DurationS > 0 {
					durS = ts.DurationS
				}
				if posS <= 0 && ts.StartS > 0 {
					posS = ts.StartS
				}
				break
			}
		}
		role := rolesByUser[od.UserID]
		if role == "" {
			role = "member"
		}
		out = append(out, watchLiveStream{
			ID:           "ondemand:" + od.ID,
			UserID:       od.UserID,
			Username:     od.Username,
			Role:         role,
			MediaType:    meta.mediaType,
			TitleID:      meta.titleID,
			TMDBID:       meta.tmdbID,
			Title:        meta.title,
			Year:         meta.year,
			Season:       meta.season,
			Episode:      meta.episode,
			EpisodeTitle: meta.episodeTitle,
			PosterURL:    meta.posterURL,
			PlayMode:     "ondemand",
			ClientName:   clientName,
			Codec:        codec,
			WorkerName:   worker,
			PositionS:    round1(posS),
			DurationS:    round1(durS),
			ProgressPct:  computeProgressPct(posS, durS),
			Paused:       paused,
			IsLAN:        isLAN,
			MultiIP:      multiIPUsers[od.UserID],
			CanStop:      true,
			StartedAt:    od.CreatedAt.UTC().Format(time.RFC3339),
			UpdatedAt:    updatedAt.UTC().Format(time.RFC3339),
		})
	}

	// 2. Active Live Transcode (HLS / fMP4) sessions not already bound to an On-Demand session.
	for _, ts := range transcodeSessions {
		if consumedHLS[ts.ID] {
			continue
		}
		var matched *hbSnap
		for k, snap := range hbSnaps {
			if consumedHB[k] || snap.hb.userID != ts.UserID {
				continue
			}
			if path.Base(filepath.ToSlash(snap.hb.relPath)) == ts.Title {
				matched = snap
				consumedHB[k] = true
				break
			}
		}
		title := strings.TrimSuffix(ts.Title, path.Ext(ts.Title))
		if title == "" {
			title = ts.Title
		}
		meta := watchMediaMeta{mediaType: "movie", title: title}
		posS := ts.StartS
		durS := ts.DurationS
		paused := false
		isLAN := true
		clientName := "Web Player"
		updatedAt := ts.LastActiveAt
		if matched != nil {
			if matched.hb.meta.resolved {
				meta = matched.hb.meta
			}
			if matched.hb.positionS > 0 {
				posS = matched.hb.positionS
			}
			if matched.hb.durationS > 0 {
				durS = matched.hb.durationS
			}
			paused = matched.hb.paused
			isLAN = matched.hb.isLAN
			if matched.hb.clientName != "" {
				clientName = matched.hb.clientName
			}
			if matched.hb.updatedAt.After(updatedAt) {
				updatedAt = matched.hb.updatedAt
			}
		}
		mode := normalizeWatchPlayMode(ts.Mode, false)
		role := rolesByUser[ts.UserID]
		if role == "" {
			role = "member"
		}
		out = append(out, watchLiveStream{
			ID:           "hls:" + ts.ID,
			UserID:       ts.UserID,
			Username:     ts.Username,
			Role:         role,
			MediaType:    meta.mediaType,
			TitleID:      meta.titleID,
			TMDBID:       meta.tmdbID,
			Title:        meta.title,
			Year:         meta.year,
			Season:       meta.season,
			Episode:      meta.episode,
			EpisodeTitle: meta.episodeTitle,
			PosterURL:    meta.posterURL,
			PlayMode:     mode,
			ClientName:   clientName,
			Codec:        ts.Codec,
			WorkerName:   ts.WorkerName,
			PositionS:    round1(posS),
			DurationS:    round1(durS),
			ProgressPct:  computeProgressPct(posS, durS),
			Paused:       paused,
			IsLAN:        isLAN,
			MultiIP:      multiIPUsers[ts.UserID],
			CanStop:      true,
			StartedAt:    ts.CreatedAt.UTC().Format(time.RFC3339),
			UpdatedAt:    updatedAt.UTC().Format(time.RFC3339),
		})
	}

	// 3. Remaining Direct Play / Device / Peer streams.
	seenStreamID := make(map[string]bool, len(out))
	for _, item := range out {
		seenStreamID[item.ID] = true
	}
	for k, snap := range hbSnaps {
		if consumedHB[k] {
			continue
		}
		hb := snap.hb
		if seenStreamID[hb.streamID] {
			continue
		}
		seenStreamID[hb.streamID] = true
		meta := hb.meta
		if !meta.resolved {
			meta = s.resolveWatchMediaMeta(ctx, hb.rootID, hb.relPath)
		}
		role := rolesByUser[hb.userID]
		if role == "" {
			role = hb.role
		}
		if role == "" {
			role = "member"
		}
		clientName := hb.clientName
		if clientName == "" {
			clientName = "Web Player"
		}
		out = append(out, watchLiveStream{
			ID:           hb.streamID,
			UserID:       hb.userID,
			Username:     hb.username,
			Role:         role,
			MediaType:    meta.mediaType,
			TitleID:      meta.titleID,
			TMDBID:       meta.tmdbID,
			Title:        meta.title,
			Year:         meta.year,
			Season:       meta.season,
			Episode:      meta.episode,
			EpisodeTitle: meta.episodeTitle,
			PosterURL:    meta.posterURL,
			PlayMode:     hb.playMode,
			ClientName:   clientName,
			PositionS:    round1(hb.positionS),
			DurationS:    round1(hb.durationS),
			ProgressPct:  computeProgressPct(hb.positionS, hb.durationS),
			Paused:       hb.paused,
			IsLAN:        hb.isLAN,
			MultiIP:      multiIPUsers[hb.userID],
			CanStop:      true,
			StartedAt:    hb.startedAt.UTC().Format(time.RFC3339),
			UpdatedAt:    hb.updatedAt.UTC().Format(time.RFC3339),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, multiIPUsers
}

type watchStatsTotals struct {
	TotalPlays      int     `json:"total_plays"`
	CompletedPlays  int     `json:"completed_plays"`
	TotalWatchedSec int64   `json:"total_watched_sec"`
	UniqueViewers   int     `json:"unique_viewers"`
	UniqueTitles    int     `json:"unique_titles"`
	DirectPlayPct   float64 `json:"direct_play_pct"`
}

type watchUserOption struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
}

type watchDailyPoint struct {
	Date       string `json:"date"`
	Plays      int    `json:"plays"`
	WatchedSec int64  `json:"watched_sec"`
}

type watchModeStat struct {
	Mode       string `json:"mode"`
	Plays      int    `json:"plays"`
	WatchedSec int64  `json:"watched_sec"`
}

type watchTopTitle struct {
	TitleID       int64  `json:"title_id"`
	TMDBID        int64  `json:"tmdb_id,omitempty"`
	Title         string `json:"title"`
	Year          int    `json:"year,omitempty"`
	PosterURL     string `json:"poster_url,omitempty"`
	MediaType     string `json:"media_type"`
	Plays         int    `json:"plays"`
	WatchedSec    int64  `json:"watched_sec"`
	UniqueViewers int    `json:"unique_viewers"`
}

type watchTopUser struct {
	UserID        int64  `json:"user_id"`
	Username      string `json:"username"`
	Plays         int    `json:"plays"`
	WatchedSec    int64  `json:"watched_sec"`
	LastWatchedAt string `json:"last_watched_at"`
}

type watchStatsRecap struct {
	TotalHours        float64 `json:"total_hours"`
	TotalPlays        int     `json:"total_plays"`
	CompletedPlays    int     `json:"completed_plays"`
	CompletionRatePct int     `json:"completion_rate_pct"`
	TopMovie          string  `json:"top_movie"`
	TopShow           string  `json:"top_show"`
	PeakDay           string  `json:"peak_day"`
	FavoriteDay       string  `json:"favorite_day,omitempty"`
	PeakHour          string  `json:"peak_hour"`
	ActiveDays        int     `json:"active_days"`
	LongestStreakDays int     `json:"longest_streak_days"`
	ActiveStreakDays  int     `json:"active_streak_days"`
	DirectPlayPct     int     `json:"direct_play_pct"`
}

func parseWatchStartedAt(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

var watchWeekdayNames = [7]string{
	"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday",
}

func sanitizeStopStreamMessage(raw string) string {
	const maxRunes = 280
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
	if utf8.RuneCountInString(cleaned) > maxRunes {
		runes := []rune(cleaned)
		cleaned = strings.TrimSpace(string(runes[:maxRunes]))
	}
	return cleaned
}

type watchHistoryEntry struct {
	ID           int64   `json:"id"`
	UserID       int64   `json:"user_id"`
	Username     string  `json:"username"`
	MediaType    string  `json:"media_type"`
	TitleID      int64   `json:"title_id"`
	TMDBID       int64   `json:"tmdb_id,omitempty"`
	Title        string  `json:"title"`
	Year         int     `json:"year,omitempty"`
	Season       int     `json:"season,omitempty"`
	Episode      int     `json:"episode,omitempty"`
	EpisodeTitle string  `json:"episode_title,omitempty"`
	PosterURL    string  `json:"poster_url,omitempty"`
	RelPath      string  `json:"rel_path,omitempty"`
	PlayMode     string  `json:"play_mode"`
	ClientName   string  `json:"client_name"`
	StartedAt    string  `json:"started_at"`
	UpdatedAt    string  `json:"updated_at"`
	WatchedSec   int64   `json:"watched_sec"`
	DurationS    float64 `json:"duration_s"`
	Completed    bool    `json:"completed"`
}

// handleWatchStatsOverview serves GET /api/v1/watch-stats/overview.
// Non-owners are strictly isolated to their own user_id, their own active streams (can_stop: false),
// and an empty top_users list.
func (s *Server) handleWatchStatsOverview(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	isOwner := hasOwnerPrivilege(user)
	q := r.URL.Query()

	days := 30
	if rawDays := strings.TrimSpace(q.Get("days")); rawDays != "" {
		if v, err := strconv.Atoi(rawDays); err == nil && v > 0 {
			days = v
		}
	}
	if days > 365 {
		days = 365
	}

	limit := 50
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if v, err := strconv.Atoi(rawLimit); err == nil && v > 0 {
			limit = v
		}
	}
	if limit > 200 {
		limit = 200
	}

	var filterUserID int64
	if !isOwner {
		filterUserID = user.ID
	} else if rawUID := strings.TrimSpace(q.Get("user_id")); rawUID != "" {
		if v, err := strconv.ParseInt(rawUID, 10, 64); err == nil && v > 0 {
			filterUserID = v
		}
	}

	mediaType := strings.ToLower(strings.TrimSpace(q.Get("media_type")))
	switch mediaType {
	case "", "movie", "tv", "creator", "sports":
	default:
		mediaType = ""
	}
	searchQ := strings.TrimSpace(q.Get("q"))

	var kidAllowed map[int64]bool
	if user.Role == "kid" {
		kidAllowed = s.visibleTitleIDs(ctx, user)
	}

	allLive, multiIPSet := s.liveWatchSnapshot(ctx)
	visibleLive := make([]watchLiveStream, 0, len(allLive))
	for _, ls := range allLive {
		if !isOwner {
			if ls.UserID != user.ID {
				continue
			}
			if kidAllowed != nil && ls.TitleID > 0 && !kidAllowed[ls.TitleID] {
				continue
			}
			ls.CanStop = false
			ls.MultiIP = false
		} else if filterUserID > 0 && ls.UserID != filterUserID {
			continue
		}
		visibleLive = append(visibleLive, ls)
	}

	multiIPCount := 0
	if isOwner {
		multiIPCount = len(multiIPSet)
	}

	now := s.watchTracker().now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	windowStart := todayStart.AddDate(0, 0, -(days - 1))
	cutoffStr := windowStart.Format(time.RFC3339)

	whereParts := []string{"started_at >= ?", "play_mode <> ?"}
	whereArgs := []any{cutoffStr, watchModeScreenTime}
	if filterUserID > 0 {
		whereParts = append(whereParts, "user_id = ?")
		whereArgs = append(whereArgs, filterUserID)
	}
	if user.Role == "kid" {
		whereParts = append(whereParts, "(title_id = 0 OR title_id IN (SELECT title_id FROM kids_title_allowlist WHERE kid_user_id = ?))")
		whereArgs = append(whereArgs, user.ID)
	}
	baseWhereNoType := strings.Join(whereParts, " AND ")
	baseArgsNoType := append([]any(nil), whereArgs...)

	if mediaType != "" {
		whereParts = append(whereParts, "media_type = ?")
		whereArgs = append(whereArgs, mediaType)
	}
	if searchQ != "" {
		like := likeContains(strings.ToLower(searchQ))
		if isOwner {
			whereParts = append(whereParts, `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(episode_title) LIKE ? ESCAPE '\' OR LOWER(username) LIKE ? ESCAPE '\')`)
			whereArgs = append(whereArgs, like, like, like)
		} else {
			whereParts = append(whereParts, `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(episode_title) LIKE ? ESCAPE '\')`)
			whereArgs = append(whereArgs, like, like)
		}
	}
	filteredWhere := strings.Join(whereParts, " AND ")

	readDB := s.db.ReadMain()

	// 1. Totals
	var totals watchStatsTotals
	var directPlays int
	_ = readDB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN completed <> 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(watched_sec), 0),
		       COUNT(DISTINCT user_id),
		       COUNT(DISTINCT CASE WHEN title_id > 0 THEN 'id:' || title_id ELSE 't:' || LOWER(title) END),
		       COALESCE(SUM(CASE WHEN play_mode = 'direct_play' THEN 1 ELSE 0 END), 0)
		FROM watch_history
		WHERE `+filteredWhere,
		whereArgs...,
	).Scan(&totals.TotalPlays, &totals.CompletedPlays, &totals.TotalWatchedSec, &totals.UniqueViewers, &totals.UniqueTitles, &directPlays)
	if totals.TotalPlays > 0 {
		totals.DirectPlayPct = round1((float64(directPlays) / float64(totals.TotalPlays)) * 100.0)
	}

	// 2. Daily series (fill every day in window cleanly)
	dailyByDate := make(map[string]watchDailyPoint, days)
	if dRows, err := readDB.QueryContext(ctx, `
		SELECT SUBSTR(started_at, 1, 10) AS d, COUNT(*), COALESCE(SUM(watched_sec), 0)
		FROM watch_history
		WHERE `+filteredWhere+`
		GROUP BY d`,
		whereArgs...,
	); err == nil {
		for dRows.Next() {
			var pt watchDailyPoint
			if dRows.Scan(&pt.Date, &pt.Plays, &pt.WatchedSec) == nil {
				dailyByDate[pt.Date] = pt
			}
		}
		_ = dRows.Close()
	}
	daily := make([]watchDailyPoint, 0, days)
	for i := 0; i < days; i++ {
		d := windowStart.AddDate(0, 0, i).Format("2006-01-02")
		if pt, exists := dailyByDate[d]; exists {
			daily = append(daily, pt)
		} else {
			daily = append(daily, watchDailyPoint{Date: d})
		}
	}

	// 3. Play mode breakdown
	modes := make([]watchModeStat, 0, 5)
	if mRows, err := readDB.QueryContext(ctx, `
		SELECT play_mode, COUNT(*), COALESCE(SUM(watched_sec), 0)
		FROM watch_history
		WHERE `+filteredWhere+`
		GROUP BY play_mode
		ORDER BY SUM(watched_sec) DESC, COUNT(*) DESC`,
		whereArgs...,
	); err == nil {
		for mRows.Next() {
			var ms watchModeStat
			if mRows.Scan(&ms.Mode, &ms.Plays, &ms.WatchedSec) == nil {
				modes = append(modes, ms)
			}
		}
		_ = mRows.Close()
	}

	// 4. Top Movies & Top TV
	queryTopTitles := func(wantType string) []watchTopTitle {
		list := make([]watchTopTitle, 0, 10)
		if mediaType != "" && mediaType != wantType {
			return list
		}
		args := append(append([]any(nil), baseArgsNoType...), wantType)
		rows, err := readDB.QueryContext(ctx, `
			SELECT MAX(title_id), MAX(tmdb_id), MAX(title), MAX(year), MAX(poster_url),
			       COUNT(*), COALESCE(SUM(watched_sec), 0), COUNT(DISTINCT user_id)
			FROM watch_history
			WHERE `+baseWhereNoType+` AND media_type = ?
			GROUP BY CASE WHEN title_id > 0 THEN 'id:' || title_id ELSE 't:' || LOWER(title) END
			ORDER BY SUM(watched_sec) DESC, COUNT(*) DESC
			LIMIT 10`,
			args...,
		)
		if err != nil {
			return list
		}
		for rows.Next() {
			var it watchTopTitle
			it.MediaType = wantType
			if rows.Scan(&it.TitleID, &it.TMDBID, &it.Title, &it.Year, &it.PosterURL, &it.Plays, &it.WatchedSec, &it.UniqueViewers) == nil {
				list = append(list, it)
			}
		}
		_ = rows.Close()
		return list
	}
	topMovies := queryTopTitles("movie")
	topTV := queryTopTitles("tv")

	// 5. Top Users & Viewer Filter List (strictly empty for non-owners)
	topUsers := make([]watchTopUser, 0)
	allUsers := make([]watchUserOption, 0)
	if isOwner {
		if uRows, err := readDB.QueryContext(ctx, `
			SELECT watch_history.user_id,
			       COALESCE(NULLIF(MAX(u.username), ''), MAX(watch_history.username)),
			       COUNT(*),
			       COALESCE(SUM(watch_history.watched_sec), 0),
			       MAX(watch_history.updated_at)
			FROM watch_history
			LEFT JOIN users u ON u.id = watch_history.user_id
			WHERE `+filteredWhere+`
			GROUP BY watch_history.user_id
			ORDER BY SUM(watch_history.watched_sec) DESC, COUNT(*) DESC
			LIMIT 15`,
			whereArgs...,
		); err == nil {
			for uRows.Next() {
				var tu watchTopUser
				if uRows.Scan(&tu.UserID, &tu.Username, &tu.Plays, &tu.WatchedSec, &tu.LastWatchedAt) == nil {
					topUsers = append(topUsers, tu)
				}
			}
			_ = uRows.Close()
		}
		if aRows, err := readDB.QueryContext(ctx, "SELECT id, username FROM users ORDER BY username COLLATE NOCASE ASC"); err == nil {
			for aRows.Next() {
				var uo watchUserOption
				if aRows.Scan(&uo.UserID, &uo.Username) == nil {
					allUsers = append(allUsers, uo)
				}
			}
			_ = aRows.Close()
		}
	}

	// 6. Recent history rows
	history := make([]watchHistoryEntry, 0, limit)
	histArgs := append(append([]any(nil), whereArgs...), limit)
	if hRows, err := readDB.QueryContext(ctx, `
		SELECT id, user_id, username, media_type, title_id, tmdb_id, title, year,
		       season, episode, episode_title, poster_url, rel_path, play_mode, client_name,
		       started_at, updated_at, watched_sec, duration_s, completed
		FROM watch_history
		WHERE `+filteredWhere+`
		ORDER BY updated_at DESC, id DESC
		LIMIT ?`,
		histArgs...,
	); err == nil {
		for hRows.Next() {
			var h watchHistoryEntry
			var comp int
			var rel string
			if hRows.Scan(
				&h.ID, &h.UserID, &h.Username, &h.MediaType, &h.TitleID, &h.TMDBID, &h.Title, &h.Year,
				&h.Season, &h.Episode, &h.EpisodeTitle, &h.PosterURL, &rel, &h.PlayMode, &h.ClientName,
				&h.StartedAt, &h.UpdatedAt, &h.WatchedSec, &h.DurationS, &comp,
			) == nil {
				h.Completed = comp != 0
				if isOwner {
					h.RelPath = rel
				}
				history = append(history, h)
			}
		}
		_ = hRows.Close()
	}

	// 7. Hourly & Weekday heatmap + Watch Recap
	var hourlyActivity [24]int
	var weekdayActivity [7]int
	if tRows, err := readDB.QueryContext(ctx,
		"SELECT started_at FROM watch_history WHERE "+filteredWhere,
		whereArgs...,
	); err == nil {
		for tRows.Next() {
			var rawStarted string
			if tRows.Scan(&rawStarted) == nil {
				if ts, ok := parseWatchStartedAt(rawStarted); ok {
					hourlyActivity[ts.Hour()]++
					weekdayActivity[int(ts.Weekday())]++
				}
			}
		}
		_ = tRows.Close()
	}

	activeDays := 0
	curStreak := 0
	longestStreak := 0
	for _, pt := range daily {
		if pt.Plays > 0 {
			activeDays++
			curStreak++
			if curStreak > longestStreak {
				longestStreak = curStreak
			}
		} else {
			curStreak = 0
		}
	}

	recap := watchStatsRecap{
		TotalHours:        math.Round((float64(totals.TotalWatchedSec)/3600.0)*100) / 100,
		TotalPlays:        totals.TotalPlays,
		CompletedPlays:    totals.CompletedPlays,
		ActiveDays:        activeDays,
		LongestStreakDays: longestStreak,
		ActiveStreakDays:  longestStreak,
	}
	if totals.TotalPlays > 0 {
		recap.CompletionRatePct = int(math.Round((float64(totals.CompletedPlays) / float64(totals.TotalPlays)) * 100.0))
		recap.DirectPlayPct = int(math.Round(totals.DirectPlayPct))
	}
	if len(topMovies) > 0 {
		recap.TopMovie = topMovies[0].Title
	}
	if len(topTV) > 0 {
		recap.TopShow = topTV[0].Title
	}
	maxDayCount := 0
	for d, c := range weekdayActivity {
		if c > maxDayCount {
			maxDayCount = c
			recap.PeakDay = watchWeekdayNames[d]
			recap.FavoriteDay = watchWeekdayNames[d]
		}
	}
	maxHourCount := 0
	for h, c := range hourlyActivity {
		if c > maxHourCount {
			maxHourCount = c
			recap.PeakHour = fmt.Sprintf("%02d:00", h)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":          s.watchStatsEnabled(ctx),
		"is_owner":         isOwner,
		"days":             days,
		"multi_ip_users":   multiIPCount,
		"live_streams":     visibleLive,
		"active_streams":   visibleLive,
		"totals":           totals,
		"daily":            daily,
		"mode_breakdown":   modes,
		"top_movies":       topMovies,
		"top_tv":           topTV,
		"top_users":        topUsers,
		"users":            allUsers,
		"history":          history,
		"hourly_activity":  hourlyActivity,
		"weekday_activity": weekdayActivity,
		"recap":            recap,
	})
}

// handlePatchWatchStatsSettings serves PATCH /api/v1/watch-stats/settings (owner interactive session only).
func (s *Server) handlePatchWatchStatsSettings(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) || user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to change watch statistics settings.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled boolean is required")
		return
	}
	enabled := *body.Enabled
	if err := s.writeGeneralSettings(r.Context(), map[string]any{"watch_stats_enabled": enabled}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save watch statistics settings")
		return
	}
	if !enabled {
		tr := s.watchTracker()
		tr.mu.Lock()
		clear(tr.sessions)
		tr.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
}

// handleClearWatchHistory serves DELETE /api/v1/watch-stats/history (owner interactive session only).
func (s *Server) handleClearWatchHistory(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) || user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to clear watch history.")
		return
	}
	var targetUID int64
	if rawUID := strings.TrimSpace(r.URL.Query().Get("user_id")); rawUID != "" {
		v, err := strconv.ParseInt(rawUID, 10, 64)
		if err != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		targetUID = v
	}

	// Today's seconds stay for accounts with a daily screen-time limit, or clearing would reset the limit.
	tr := s.watchTracker()
	keepFrom := tr.now().Add(-watchScreenTimeKeep).Format(time.RFC3339)
	var deleted int64
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COUNT(*) FROM watch_history WHERE (? = 0 OR user_id = ?) AND play_mode <> ?",
			targetUID, targetUID, watchModeScreenTime,
		).Scan(&deleted); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(), `
			UPDATE watch_history SET username = '', media_type = '', title_id = 0, tmdb_id = 0, title = '', year = 0,
				season = 0, episode = 0, episode_title = '', poster_url = '', rel_path = '', play_mode = ?,
				client_name = '', duration_s = 0, completed = 0
			WHERE (? = 0 OR user_id = ?) AND updated_at >= ? AND user_id IN (`+dailyLimitUsersSQL+`)`,
			watchModeScreenTime, targetUID, targetUID, keepFrom,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(r.Context(),
			"DELETE FROM watch_history WHERE (? = 0 OR user_id = ?) AND NOT (updated_at >= ? AND user_id IN ("+dailyLimitUsersSQL+"))",
			targetUID, targetUID, keepFrom,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not clear watch history")
		return
	}

	tr.mu.Lock()
	if targetUID > 0 {
		for k, acc := range tr.sessions {
			if acc.userID == targetUID {
				delete(tr.sessions, k)
			}
		}
	} else {
		clear(tr.sessions)
	}
	tr.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// handleStopWatchStream serves POST /api/v1/watch-stats/streams/{id}/stop (owner interactive session only).
func (s *Server) handleStopWatchStream(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) || user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to stop active streams.")
		return
	}
	rawID := strings.TrimSpace(r.PathValue("id"))
	kind, target, hasSep := strings.Cut(rawID, ":")
	target = strings.TrimSpace(target)
	if !hasSep || target == "" {
		writeError(w, http.StatusBadRequest, "invalid stream id")
		return
	}

	var stopMsg string
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		rawBody, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if trimmed := strings.TrimSpace(string(rawBody)); trimmed != "" {
			var body struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON payload")
				return
			}
			stopMsg = sanitizeStopStreamMessage(body.Message)
		}
	}

	publishStopped := func(targetUserID int64, targetTitle string) {
		if s.events != nil {
			_, _ = s.events.Publish(r.Context(), "player.stream_terminated", map[string]any{
				"stream_id": rawID,
				"user_id":   targetUserID,
				"title":     targetTitle,
				"message":   stopMsg,
			}, "player", rawID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"stopped": true, "message": stopMsg})
	}

	switch kind {
	case "hls":
		if s.liveTranscode == nil {
			writeError(w, http.StatusNotFound, player.ErrSessionNotFound.Error())
			return
		}
		var stoppedFile string
		var stoppedUser int64
		for _, ts := range s.liveTranscode.ListActiveSessions() {
			if ts.ID == target {
				stoppedFile = ts.Title
				stoppedUser = ts.UserID
				break
			}
		}
		if err := s.liveTranscode.StopSessionAsOwner(target); err != nil {
			if errors.Is(err, player.ErrSessionNotFound) {
				writeError(w, http.StatusNotFound, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "could not stop transcode stream")
			return
		}
		stoppedTitle := strings.TrimSuffix(stoppedFile, path.Ext(stoppedFile))
		if stoppedUser > 0 && stoppedFile != "" {
			tr := s.watchTracker()
			now := tr.now()
			tr.mu.Lock()
			for k, hb := range tr.heartbeats {
				if hb.userID == stoppedUser && path.Base(filepath.ToSlash(hb.relPath)) == stoppedFile {
					if hb.meta.title != "" {
						stoppedTitle = hb.meta.title
					}
					if hb.directKey != "" {
						tr.tombstones[hb.directKey] = watchStopTombstone{
							until:   now.Add(watchStopTombstoneTTL),
							message: stopMsg,
						}
					}
					delete(tr.heartbeats, k)
				}
			}
			tr.mu.Unlock()
		}
		publishStopped(stoppedUser, stoppedTitle)

	case "ondemand":
		if s.ondemand == nil {
			writeError(w, http.StatusNotFound, "on-demand stream not found")
			return
		}
		var sessUserID int64
		var sessFile string
		var sessTitle string
		if activeSess, err := s.ondemand.GetSessionAny(target); err == nil && activeSess != nil {
			sessUserID = activeSess.UserID
			sessFile = path.Base(filepath.ToSlash(activeSess.FileName))
			meta := s.resolveOnDemandMediaMeta(r.Context(), activeSess.Source.MediaType, activeSess.Source.TitleID, activeSess.Source.EpisodeID, activeSess.FileName)
			sessTitle = meta.title
		}
		s.flushOnDemandSessionHistory(r.Context(), target, sessUserID)
		if err := s.ondemand.StopSession(target, user.ID, true); err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if sessUserID > 0 && sessFile != "" && s.liveTranscode != nil {
			for _, ts := range s.liveTranscode.ListActiveSessions() {
				if ts.UserID == sessUserID && ts.Title == sessFile {
					_ = s.liveTranscode.StopSessionAsOwner(ts.ID)
				}
			}
		}
		publishStopped(sessUserID, sessTitle)

	case "direct":
		if !isValidHexToken(target) {
			writeError(w, http.StatusBadRequest, "invalid direct stream key")
			return
		}
		_, targetUserID, targetTitle := s.stopDirectKeyStreams(r.Context(), target, true, stopMsg)
		publishStopped(targetUserID, targetTitle)

	case "peer":
		peerID, err := strconv.ParseInt(target, 10, 64)
		if err != nil || peerID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid peer stream id")
			return
		}
		if s.exchange != nil {
			s.exchange.CancelPeerStreams(peerID)
		}
		peerPrefix := fmt.Sprintf("peer:%d", peerID)
		var targetUserID int64
		var targetTitle string
		tr := s.watchTracker()
		tr.mu.Lock()
		for k, hb := range tr.heartbeats {
			if hb.streamID == peerPrefix {
				if targetUserID == 0 {
					targetUserID = hb.userID
				}
				if targetTitle == "" {
					targetTitle = hb.meta.title
				}
				delete(tr.heartbeats, k)
			}
		}
		tr.mu.Unlock()
		publishStopped(targetUserID, targetTitle)

	default:
		writeError(w, http.StatusBadRequest, "unsupported stream type")
	}
}
