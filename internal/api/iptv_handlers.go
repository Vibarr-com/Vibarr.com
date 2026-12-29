package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/iptv"
)

// Body caps for IPTV uploads (JSON with plain or base64 content; base64 inflates by 4/3).
const (
	iptvPlaylistBodyCap int64 = 40 << 20
	iptvEPGBodyCap      int64 = 140 << 20
)

// iptvBodyCap returns a larger request-body cap for upload routes, or 0 for the default.
func iptvBodyCap(pattern string) int64 {
	switch pattern {
	case "POST /api/v1/downloads/torrent/add":
		return nativeTorrentAddBodyCap
	case "POST /api/v1/iptv/playlists", "PATCH /api/v1/iptv/playlists/{id}":
		return iptvPlaylistBodyCap
	case "POST /api/v1/iptv/epg", "PATCH /api/v1/iptv/epg/{id}":
		return iptvEPGBodyCap
	}
	return 0
}

func (s *Server) registerIPTVRoutes() {
	// Viewing: the owner always, household accounts only while the owner has switched Live TV on for
	// them. Kids only ever see kid_safe channels.
	s.handleAuth("GET /api/v1/player/iptv/channels", s.iptvViewer(s.handleIPTVChannels))
	s.handleAuth("GET /api/v1/player/iptv/groups", s.iptvViewer(s.handleIPTVGroups))
	s.handleAuth("GET /api/v1/player/iptv/guide", s.iptvViewer(s.handleIPTVGuide))
	s.handleAuth("GET /api/v1/player/iptv/stream/{id}", s.iptvViewer(s.handleIPTVStream))
	s.handleAuth("GET /api/v1/player/iptv/logo/{id}", s.iptvViewer(s.handleIPTVLogo))
	s.handleAuth("GET /api/v1/player/iptv/logical", s.iptvViewer(s.handleIPTVListLogical))
	s.handleAuth("GET /api/v1/player/iptv/logical/{id}/stream", s.iptvViewer(s.handleIPTVLogicalStream))

	// Owner-only management.
	s.handleOwner("GET /api/v1/iptv/playlists", s.handleIPTVListPlaylists)
	s.handleOwner("POST /api/v1/iptv/playlists", s.handleIPTVCreatePlaylist)
	s.handleOwner("PATCH /api/v1/iptv/playlists/{id}", s.handleIPTVUpdatePlaylist)
	s.handleOwner("DELETE /api/v1/iptv/playlists/{id}", s.handleIPTVDeletePlaylist)
	s.handleOwner("POST /api/v1/iptv/playlists/{id}/sync", s.handleIPTVSyncPlaylist)
	s.handleOwner("GET /api/v1/iptv/epg", s.handleIPTVListEPG)
	s.handleOwner("POST /api/v1/iptv/epg", s.handleIPTVCreateEPG)
	s.handleOwner("PATCH /api/v1/iptv/epg/{id}", s.handleIPTVUpdateEPG)
	s.handleOwner("DELETE /api/v1/iptv/epg/{id}", s.handleIPTVDeleteEPG)
	s.handleOwner("POST /api/v1/iptv/epg/{id}/sync", s.handleIPTVSyncEPG)
	s.handleOwner("PATCH /api/v1/iptv/channels/{id}", s.handleIPTVUpdateChannel)
	s.handleOwner("GET /api/v1/iptv/logical", s.handleIPTVListLogical)
	s.handleOwner("POST /api/v1/iptv/logical", s.handleIPTVCreateLogical)
	s.handleOwner("DELETE /api/v1/iptv/logical/{id}", s.handleIPTVDeleteLogical)
	s.handleOwner("GET /api/v1/iptv/logical/suggestions", s.handleIPTVLogicalSuggestions)
	s.handleOwner("GET /api/v1/iptv/export/tokens", s.handleIPTVListExportTokens)
	s.handleOwner("POST /api/v1/iptv/export/tokens", s.handleIPTVCreateExportToken)
	s.RegisterIPTVMultiviewDVRRoutes()
	s.handleOwner("DELETE /api/v1/iptv/export/tokens/{id}", s.handleIPTVRevokeExportToken)

	// Revocable export-token routes for external players (never expose upstream provider URLs).
	s.handleToken("GET /api/v1/iptv/export/playlist.m3u", s.withLockdownGuard(s.handleIPTVExportPlaylist))
	s.handleToken("GET /api/v1/iptv/export/guide.xml", s.withLockdownGuard(s.handleIPTVExportGuide))
	s.handleToken("GET /api/v1/iptv/export/stream/logical/{id}", s.withLockdownGuard(s.handleIPTVExportStreamLogical))
	s.handleToken("GET /api/v1/iptv/export/stream/channel/{id}", s.withLockdownGuard(s.handleIPTVExportStreamChannel))
}

// IPTV exposes the Live TV service (auto-refresh is started from main).
func (s *Server) IPTV() *iptv.Service { return s.iptv }

func iptvPathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

func writeIPTVError(w http.ResponseWriter, err error, notFound string) {
	var inErr *iptv.InputError
	var syncErr *iptv.SyncError
	var maxErr *http.MaxBytesError
	var shrinkErr *iptv.ShrinkError
	switch {
	case errors.As(err, &shrinkErr):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail": shrinkErr.Error(), "code": "lineup_shrink",
			"saved": shrinkErr.Saved, "received": shrinkErr.Received, "would_remove": shrinkErr.WouldRemove,
		})
	case errors.Is(err, iptv.ErrNotFound):
		writeError(w, http.StatusNotFound, notFound)
	case errors.As(err, &inErr):
		writeError(w, http.StatusBadRequest, inErr.Msg)
	case errors.As(err, &maxErr):
		writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
	case errors.Is(err, iptv.ErrSyncInProgress):
		writeError(w, http.StatusConflict, err.Error())
	case errors.As(err, &syncErr):
		writeError(w, http.StatusBadGateway, syncErr.Msg)
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func decodeIPTVBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return false
	}
	return true
}

// Settings that open Live TV to household accounts (general namespace, owner-only to change).
const (
	iptvForMembersKey     = "iptv_for_members"
	iptvMemberStreamsKey  = "iptv_member_streams"
	iptvMemberStreamsMax  = 20
	iptvMemberStreamsDflt = 1
)

// iptvIsOwner reports whether the caller manages Live TV: a signed-in owner or an admin-scoped owner
// API key. Everyone else (members, kids, LAN-bypass viewers, narrower API keys) is a household viewer.
func iptvIsOwner(r *http.Request) bool {
	u, ok := auth.UserFromContext(r.Context())
	return ok && hasOwnerPrivilege(u)
}

// iptvMemberAccess reads whether household accounts may watch Live TV and how many of them at once.
func (s *Server) iptvMemberAccess(ctx context.Context) (enabled bool, maxStreams int) {
	maxStreams = iptvMemberStreamsDflt
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT key, value_json FROM settings WHERE namespace = 'general' AND key IN (?, ?)", iptvForMembersKey, iptvMemberStreamsKey)
	if err != nil {
		return false, maxStreams
	}
	defer rows.Close()
	for rows.Next() {
		var k, raw string
		if rows.Scan(&k, &raw) != nil {
			continue
		}
		switch k {
		case iptvForMembersKey:
			_ = json.Unmarshal([]byte(raw), &enabled)
		case iptvMemberStreamsKey:
			var n float64
			if json.Unmarshal([]byte(raw), &n) == nil && n >= 1 && n <= iptvMemberStreamsMax {
				maxStreams = int(n)
			}
		}
	}
	return enabled, maxStreams
}

// validIPTVMemberStreams checks a settings value for the household stream limit.
func validIPTVMemberStreams(v any) bool {
	n, ok := v.(float64)
	return ok && n == float64(int(n)) && n >= 1 && n <= iptvMemberStreamsMax
}

// iptvViewer guards the viewing routes: household accounts get 403 until the owner switches Live TV on
// for them.
func (s *Server) iptvViewer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !iptvIsOwner(r) {
			if on, _ := s.iptvMemberAccess(r.Context()); !on {
				writeError(w, http.StatusForbidden, "Live TV is not switched on for household accounts")
				return
			}
		}
		next(w, r)
	}
}

func iptvKidsOnly(r *http.Request) bool {
	u, _ := auth.UserFromContext(r.Context())
	return u == nil || u.Role == "kid" // fail closed
}

// iptvViewerFilter derives the visibility filter from the caller's role.
func iptvViewerFilter(r *http.Request) iptv.ChannelFilter {
	q := r.URL.Query()
	f := iptv.ChannelFilter{
		Group: strings.TrimSpace(q.Get("group")),
		Query: strings.TrimSpace(q.Get("q")),
	}
	if fav := q.Get("favorites"); fav == "1" || fav == "true" {
		f.FavoritesOnly = true
	}
	if lim, err := strconv.Atoi(q.Get("limit")); err == nil && lim > 0 && lim <= 10000 {
		f.Limit = lim
	}
	if off, err := strconv.Atoi(q.Get("offset")); err == nil && off > 0 && off <= 1000000 {
		f.Offset = off
	}
	switch {
	case iptvKidsOnly(r):
		f.KidsOnly = true
	case iptvIsOwner(r):
		f.ShowSource = true
		f.IncludeDisabled = q.Get("all") == "1" || q.Get("all") == "true"
		if pid, err := strconv.ParseInt(q.Get("playlist_id"), 10, 64); err == nil && pid > 0 {
			f.PlaylistID = pid
		}
	}
	return f
}

// iptvViewerProgram and iptvViewerChannel are what household viewers receive: only what the player
// needs, with nothing that identifies the provider (no source ids, guide ids or logo hosts).
type iptvViewerProgram struct {
	Title       string `json:"title"`
	Subtitle    string `json:"subtitle,omitempty"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	Start       string `json:"start"`
	End         string `json:"end"`
}

type iptvViewerChannel struct {
	ID         int64               `json:"id"`
	Name       string              `json:"name"`
	Number     string              `json:"number"`
	GroupTitle string              `json:"group_title"`
	LogoURL    string              `json:"logo_url"`
	IsFavorite bool                `json:"is_favorite"`
	StreamPath string              `json:"stream_path"`
	OnNow      *iptvViewerProgram  `json:"on_now,omitempty"`
	UpNext     *iptvViewerProgram  `json:"up_next,omitempty"`
	Programs   []iptvViewerProgram `json:"programs,omitempty"`
}

func iptvViewerProgramOf(p *iptv.Program) *iptvViewerProgram {
	if p == nil {
		return nil
	}
	return &iptvViewerProgram{Title: p.Title, Subtitle: p.Subtitle, Description: p.Description, Category: p.Category, Start: p.Start, End: p.End}
}

func iptvViewerChannelOf(c iptv.Channel) iptvViewerChannel {
	v := iptvViewerChannel{
		ID: c.ID, Name: c.Name, Number: c.Number, GroupTitle: c.GroupTitle, IsFavorite: c.IsFavorite,
		StreamPath: c.StreamPath, OnNow: iptvViewerProgramOf(c.OnNow), UpNext: iptvViewerProgramOf(c.UpNext),
	}
	if c.LogoURL != "" {
		v.LogoURL = iptv.LogoPath(c.ID)
	}
	return v
}

func (s *Server) handleIPTVGroups(w http.ResponseWriter, r *http.Request) {
	sum, err := s.iptv.ChannelSummary(r.Context(), iptvViewerFilter(r))
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleIPTVChannels(w http.ResponseWriter, r *http.Request) {
	f := iptvViewerFilter(r)
	list, err := s.iptv.ListChannels(r.Context(), f)
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	if f.Limit > 0 || f.Offset > 0 {
		if total, cerr := s.iptv.CountChannels(r.Context(), f); cerr == nil {
			w.Header().Set("X-Total-Count", strconv.Itoa(total))
		}
	}
	if iptvIsOwner(r) {
		writeJSON(w, http.StatusOK, list)
		return
	}
	out := make([]iptvViewerChannel, 0, len(list))
	for _, c := range list {
		out = append(out, iptvViewerChannelOf(c))
	}
	writeJSON(w, http.StatusOK, out)
}

const (
	defaultIPTVGuideLimit = 250
	maxIPTVGuideLimit     = 1000
)

func iptvGuideFilter(r *http.Request) iptv.ChannelFilter {
	f := iptvViewerFilter(r)
	if f.Limit <= 0 {
		f.Limit = defaultIPTVGuideLimit
	} else if f.Limit > maxIPTVGuideLimit {
		f.Limit = maxIPTVGuideLimit
	}
	return f
}

func (s *Server) handleIPTVGuide(w http.ResponseWriter, r *http.Request) {
	hours := 6
	if h, err := strconv.Atoi(r.URL.Query().Get("hours")); err == nil {
		hours = h
	}
	g, err := s.iptv.ListGuide(r.Context(), iptvGuideFilter(r), hours)
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	if iptvIsOwner(r) {
		writeJSON(w, http.StatusOK, g)
		return
	}
	chans := make([]iptvViewerChannel, 0, len(g.Channels))
	for _, gc := range g.Channels {
		v := iptvViewerChannelOf(gc.Channel)
		v.Programs = make([]iptvViewerProgram, 0, len(gc.Programs))
		for i := range gc.Programs {
			v.Programs = append(v.Programs, *iptvViewerProgramOf(&gc.Programs[i]))
		}
		chans = append(chans, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"start": g.Start, "end": g.End, "hours": g.Hours, "channels": chans})
}

// iptvStreamWriter records what a stream response turned out to be, so a household viewer's slot can
// be released the right way when the request ends.
type iptvStreamWriter struct {
	http.ResponseWriter
	status int
}

func (w *iptvStreamWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *iptvStreamWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the real writer to flush live data.
func (w *iptvStreamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// segmented reports a successful playlist or segment response: playback continues with further short
// requests, so the viewer keeps their slot for a moment after this one.
func (w *iptvStreamWriter) segmented(r *http.Request) bool {
	if w.status >= 400 {
		return false
	}
	return r.URL.Query().Get("seg") != "" || strings.Contains(w.Header().Get("Content-Type"), "mpegurl")
}

func (s *Server) handleIPTVStream(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	target, err := s.iptv.GetChannelForStream(r.Context(), id, iptvKidsOnly(r))
	if err != nil {
		writeIPTVError(w, err, "channel not found")
		return
	}
	// ?check=1 only answers whether this viewer may start the channel; the provider is not contacted.
	// The player uses it to explain a failed start (channel gone, all screens in use).
	check := r.URL.Query().Get("check")
	if check == "1" || check == "true" {
		if !iptvIsOwner(r) {
			_, maxStreams := s.iptvMemberAccess(r.Context())
			if !s.iptvSlots.WouldAdmit(iptvViewerKey(r), "ch:"+strconv.FormatInt(id, 10), maxStreams) {
				writeIPTVScreensInUse(w)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !iptvIsOwner(r) {
		// Every household viewer uses one of the provider's connections; the owner sets how many may.
		_, maxStreams := s.iptvMemberAccess(r.Context())
		var done func()
		var ok bool
		if w, r, done, ok = s.ClaimIPTVMultiviewOrScreen(w, r, iptvViewerKey(r), "ch:"+strconv.FormatInt(id, 10), maxStreams); !ok {
			return
		}
		defer done()
	}
	role := ""
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		role = u.Role
	}
	owner, kidsOnly, req := iptvIsOwner(r), iptvKidsOnly(r), r
	w = &iptvRecheckWriter{ResponseWriter: w, next: time.Now().Add(iptvStreamRecheckEvery()), check: func() bool {
		return s.iptvStreamStillAllowed(req, id, role, owner, kidsOnly)
	}}
	s.iptv.ServeStream(w, r, target)
}

// iptvStreamRecheck is how often a running Live TV stream checks that its viewer may still watch.
var iptvStreamRecheck atomic.Int64

func iptvStreamRecheckEvery() time.Duration {
	if d := iptvStreamRecheck.Load(); d > 0 {
		return time.Duration(d)
	}
	return 15 * time.Second
}

// iptvRecheckWriter ends a continuous stream once its viewer may no longer watch the channel.
// Access is otherwise only checked when the stream opens.
type iptvRecheckWriter struct {
	http.ResponseWriter
	check func() bool
	next  time.Time
}

func (w *iptvRecheckWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *iptvRecheckWriter) Write(p []byte) (int, error) {
	if now := time.Now(); !now.Before(w.next) {
		w.next = now.Add(iptvStreamRecheckEvery())
		if !w.check() {
			return 0, errStreamRevoked
		}
	}
	return w.ResponseWriter.Write(p)
}

// iptvStreamStillAllowed repeats the checks a Live TV stream passed when it opened: the viewer is
// still signed in with the same role, Live TV is still on for the household, and the channel is
// still there and still allowed for this viewer.
func (s *Server) iptvStreamStillAllowed(r *http.Request, channelID int64, role string, owner, kidsOnly bool) bool {
	doneOp, ok := s.maint.TryBeginOp()
	if !ok {
		return false
	}
	defer doneOp()
	if !s.streamStillAuthorized(r, false, role) || s.iptvPlaybackBlocked(r) {
		return false
	}
	if !owner {
		if on, _ := s.iptvMemberAccess(r.Context()); !on {
			return false
		}
	}
	_, err := s.iptv.GetChannelForStream(r.Context(), channelID, kidsOnly)
	return !errors.Is(err, iptv.ErrNotFound)
}

// iptvPlaybackBlocked reports whether Lockdown Mode or the viewer's own bedtime or screen-time
// limit now forbids playback.
func (s *Server) iptvPlaybackBlocked(r *http.Request) bool {
	u, _ := auth.UserFromContext(r.Context())
	if u == nil {
		return false
	}
	blocked, _, _, _ := s.CheckPlaybackPolicy(r.Context(), u)
	return blocked
}

func (s *Server) iptvLogicalStreamStillAllowed(r *http.Request, logicalID, sourceID int64, role string, owner, kidsOnly bool) bool {
	doneOp, ok := s.maint.TryBeginOp()
	if !ok {
		return false
	}
	defer doneOp()
	if !s.streamStillAuthorized(r, false, role) || s.iptvPlaybackBlocked(r) {
		return false
	}
	if !owner {
		if on, _ := s.iptvMemberAccess(r.Context()); !on {
			return false
		}
	}
	lc, err := s.iptv.GetLogicalChannel(r.Context(), logicalID)
	if err != nil || !lc.Enabled || (kidsOnly && !lc.KidSafe) {
		return false
	}
	sourceAttached := false
	for _, src := range lc.Sources {
		if src.ChannelID == sourceID {
			sourceAttached = true
			break
		}
	}
	if !sourceAttached {
		return false
	}
	_, err = s.iptv.GetChannelForStream(r.Context(), sourceID, false)
	return !errors.Is(err, iptv.ErrNotFound)
}

func writeIPTVScreensInUse(w http.ResponseWriter) {
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"detail": "All Live TV screens are in use right now. Try again in a little while.", "code": "iptv_screens_in_use",
	})
}

// claimIPTVScreen takes one of the household's Live TV screens for a stream request. A viewer who
// changes channel takes over their own older stream, which is stopped. When no screen is free the
// refusal is written and ok is false; otherwise done must run when the stream ends.
func (s *Server) claimIPTVScreen(w http.ResponseWriter, r *http.Request, viewer, channel string, maxStreams int) (http.ResponseWriter, *http.Request, func(), bool) {
	ctx, release, free := s.iptvSlots.ClaimChannel(r.Context(), viewer, channel, maxStreams)
	if !free {
		writeIPTVScreensInUse(w)
		return w, r, nil, false
	}
	r = r.WithContext(ctx)
	sw := &iptvStreamWriter{ResponseWriter: w}
	return sw, r, func() { release(sw.segmented(r)) }, true
}

// iptvViewerKey identifies one household viewer for the stream limit. Viewers without an account of
// their own (LAN bypass) are told apart by address.
func iptvViewerKey(r *http.Request) string {
	u, _ := auth.UserFromContext(r.Context())
	if u == nil {
		return "anonymous"
	}
	key := strconv.FormatInt(u.ID, 10) + ":" + u.Username
	if u.AuthMethod == "local_bypass" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			key += "@" + host
		}
	}
	return key
}

func (s *Server) handleIPTVLogo(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	s.iptv.ServeLogo(w, r, id, iptvKidsOnly(r))
}

// ── Owner: playlists ─────────────────────────────────────────────────────────

func wantSync(r *http.Request) bool {
	v := r.URL.Query().Get("sync")
	return v != "0" && v != "false"
}

func (s *Server) handleIPTVListPlaylists(w http.ResponseWriter, r *http.Request) {
	list, err := s.iptv.ListPlaylists(r.Context())
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	if list == nil {
		list = []iptv.Playlist{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleIPTVCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	var in iptv.SourceInput
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	pl, err := s.iptv.CreatePlaylist(r.Context(), in)
	if err != nil {
		writeIPTVError(w, err, "playlist not found")
		return
	}
	resp := map[string]any{"playlist": pl}
	if wantSync(r) && pl.Enabled {
		res, serr := s.iptv.SyncPlaylist(r.Context(), pl.ID)
		if serr != nil {
			resp["sync_error"] = syncErrMessage(serr)
		} else {
			resp["sync"] = res
		}
		if fresh, gerr := s.iptv.GetPlaylist(r.Context(), pl.ID); gerr == nil {
			resp["playlist"] = fresh
		}
	}
	_, _ = s.events.Publish(r.Context(), "iptv.playlist_added", map[string]any{"name": pl.Name, "source_type": pl.SourceType}, "iptv_playlist", strconv.FormatInt(pl.ID, 10))
	writeJSON(w, http.StatusCreated, resp)
}

func syncErrMessage(err error) string {
	var syncErr *iptv.SyncError
	var shrinkErr *iptv.ShrinkError
	if errors.As(err, &syncErr) || errors.As(err, &shrinkErr) || errors.Is(err, iptv.ErrSyncInProgress) {
		return err.Error()
	}
	return "sync failed"
}

func (s *Server) handleIPTVUpdatePlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	var in iptv.SourcePatch
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	pl, err := s.iptv.UpdatePlaylist(r.Context(), id, in)
	if err != nil {
		writeIPTVError(w, err, "playlist not found")
		return
	}
	writeJSON(w, http.StatusOK, pl)
}

func (s *Server) handleIPTVDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	if err := s.iptv.DeletePlaylist(r.Context(), id); err != nil {
		writeIPTVError(w, err, "playlist not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleIPTVSyncPlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	// ?confirm_shrink=1 applies a refresh that removes most of the lineup (refused by default).
	sync := s.iptv.SyncPlaylist
	if v := r.URL.Query().Get("confirm_shrink"); v == "1" || v == "true" {
		sync = s.iptv.SyncPlaylistConfirmed
	}
	res, err := sync(r.Context(), id)
	if err != nil {
		writeIPTVError(w, err, "playlist not found")
		return
	}
	_, _ = s.events.Publish(r.Context(), "iptv.playlist_synced", map[string]any{"channels": res.Count, "added": res.Added, "removed": res.Removed}, "iptv_playlist", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, res)
}

// ── Owner: EPG sources ───────────────────────────────────────────────────────

func (s *Server) handleIPTVListEPG(w http.ResponseWriter, r *http.Request) {
	list, err := s.iptv.ListEPGSources(r.Context())
	if err != nil {
		writeIPTVError(w, err, "not found")
		return
	}
	if list == nil {
		list = []iptv.EPGSource{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleIPTVCreateEPG(w http.ResponseWriter, r *http.Request) {
	var in iptv.SourceInput
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	src, err := s.iptv.CreateEPGSource(r.Context(), in)
	if err != nil {
		writeIPTVError(w, err, "guide source not found")
		return
	}
	resp := map[string]any{"epg": src}
	if wantSync(r) && src.Enabled {
		res, serr := s.iptv.SyncEPG(r.Context(), src.ID)
		if serr != nil {
			resp["sync_error"] = syncErrMessage(serr)
		} else {
			resp["sync"] = res
		}
		if fresh, gerr := s.iptv.GetEPGSource(r.Context(), src.ID); gerr == nil {
			resp["epg"] = fresh
		}
	}
	_, _ = s.events.Publish(r.Context(), "iptv.epg_added", map[string]any{"name": src.Name, "source_type": src.SourceType}, "iptv_epg", strconv.FormatInt(src.ID, 10))
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleIPTVUpdateEPG(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	var in iptv.SourcePatch
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	src, err := s.iptv.UpdateEPGSource(r.Context(), id, in)
	if err != nil {
		writeIPTVError(w, err, "guide source not found")
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (s *Server) handleIPTVDeleteEPG(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	if err := s.iptv.DeleteEPGSource(r.Context(), id); err != nil {
		writeIPTVError(w, err, "guide source not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleIPTVSyncEPG(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	res, err := s.iptv.SyncEPG(r.Context(), id)
	if err != nil {
		writeIPTVError(w, err, "guide source not found")
		return
	}
	_, _ = s.events.Publish(r.Context(), "iptv.epg_synced", map[string]any{"programs": res.Count}, "iptv_epg", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleIPTVUpdateChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := iptvPathID(w, r)
	if !ok {
		return
	}
	if u, _ := auth.UserFromContext(r.Context()); u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	var in iptv.ChannelUpdate
	if !decodeIPTVBody(w, r, &in) {
		return
	}
	ch, err := s.iptv.UpdateChannel(r.Context(), id, in)
	if err != nil {
		writeIPTVError(w, err, "channel not found")
		return
	}
	writeJSON(w, http.StatusOK, ch)
}
