package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/iptv"
	"github.com/vibarr/vibarr/internal/library"
)

var (
	iptvMultiviewRoutesMu         sync.Mutex
	iptvMultiviewRoutesRegistered = map[weak.Pointer[Server]]bool{}
)

// RegisterIPTVMultiviewDVRRoutes registers the Live TV Multiview and DVR player endpoints on s.
// Safe to call more than once on the same Server (subsequent calls no-op).
func (s *Server) RegisterIPTVMultiviewDVRRoutes() {
	if s == nil {
		return
	}
	iptvMultiviewRoutesMu.Lock()
	for k := range iptvMultiviewRoutesRegistered {
		if k.Value() == nil {
			delete(iptvMultiviewRoutesRegistered, k)
		}
	}
	wp := weak.Make(s)
	if iptvMultiviewRoutesRegistered[wp] {
		iptvMultiviewRoutesMu.Unlock()
		return
	}
	iptvMultiviewRoutesRegistered[wp] = true
	iptvMultiviewRoutesMu.Unlock()

	if s.iptv != nil && s.iptvSlots != nil {
		s.iptv.AttachViewerSlots(s.iptvSlots)
	}

	s.handleAuth("POST /api/v1/player/iptv/multiview/prepare", s.iptvViewer(s.handleIPTVMultiviewPrepare))
	s.handleAuth("GET /api/v1/player/iptv/dvr", s.iptvViewer(s.handleIPTVDVRList))
	s.handleAuth("POST /api/v1/player/iptv/dvr/start", s.iptvViewer(s.handleIPTVDVRStart))
	s.handleAuth("POST /api/v1/player/iptv/dvr/{id}/stop", s.iptvViewer(s.handleIPTVDVRStop))
}

// ShutdownIPTVDVR gracefully finalizes any active Live TV DVR recordings on server shutdown.
func (s *Server) ShutdownIPTVDVR() {
	if s != nil && s.iptv != nil {
		s.iptv.ShutdownDVR()
	}
}

// ClaimIPTVMultiviewOrScreen claims a Multiview group tile slot when ?mv=<group_id> is present on a
// stream request (preventing sibling tiles in the same grid from self-evicting during HLS playback),
// or falls back to single-screen ClaimChannel admission otherwise.
func (s *Server) ClaimIPTVMultiviewOrScreen(w http.ResponseWriter, r *http.Request, viewer, channel string, maxStreams int) (http.ResponseWriter, *http.Request, func(), bool) {
	mvGroup := strings.TrimSpace(r.URL.Query().Get("mv"))
	if mvGroup == "" {
		mvGroup = strings.TrimSpace(r.URL.Query().Get("multiview_group_id"))
	}
	if s.iptvSlots != nil {
		// Segment links and a grid prepared again keep no current group id: use the viewer's own tile.
		if current, ok := s.iptvSlots.MultiviewGroupForChannel(viewer, channel); ok {
			mvGroup = current
		}
	}
	if mvGroup != "" && s.iptvSlots != nil {
		if ctx, release, free := s.iptvSlots.ClaimMultiviewChannel(r.Context(), viewer, mvGroup, channel, maxStreams); free {
			r = r.WithContext(ctx)
			sw := &iptvStreamWriter{ResponseWriter: w}
			return sw, r, func() { release(sw.segmented(r)) }, true
		}
	}
	return s.claimIPTVScreen(w, r, viewer, channel, maxStreams)
}

// SetIPTVDVRIntervalsForTest overrides the DVR auth and disk re-check intervals on srv for fast tests.
func SetIPTVDVRIntervalsForTest(srv *Server, authEvery, diskEvery time.Duration) func() {
	if srv == nil || srv.iptv == nil {
		return func() {}
	}
	mgr := srv.iptv.DVR()
	prevAuth, prevDisk := mgr.AuthCheckInterval, mgr.DiskCheckInterval
	mgr.AuthCheckInterval = authEvery
	mgr.DiskCheckInterval = diskEvery
	return func() {
		mgr.AuthCheckInterval = prevAuth
		mgr.DiskCheckInterval = prevDisk
	}
}

// SetIPTVDVRFreeBytesForTest overrides the free-disk-space probe on srv's DVR manager for tests.
func SetIPTVDVRFreeBytesForTest(srv *Server, fn func(string) (uint64, error)) func() {
	if srv == nil || srv.iptv == nil {
		return func() {}
	}
	mgr := srv.iptv.DVR()
	prev := mgr.FreeBytes
	mgr.FreeBytes = fn
	return func() {
		mgr.FreeBytes = prev
	}
}

// ── Multiview prepare ────────────────────────────────────────────────────────

type iptvViewerMultiviewTile struct {
	ChannelID  int64              `json:"channel_id"`
	Name       string             `json:"name"`
	Number     string             `json:"number"`
	GroupTitle string             `json:"group_title"`
	LogoURL    string             `json:"logo_url"`
	StreamPath string             `json:"stream_path"`
	OnNow      *iptvViewerProgram `json:"on_now,omitempty"`
	UpNext     *iptvViewerProgram `json:"up_next,omitempty"`
}

type iptvViewerMultiviewLayout struct {
	GroupID    string                    `json:"multiview_group_id"`
	Layout     string                    `json:"layout"`
	ChannelIDs []int64                   `json:"channel_ids"`
	Tiles      []iptvViewerMultiviewTile `json:"tiles"`
	MaxTiles   int                       `json:"max_tiles"`
}

func (s *Server) handleIPTVMultiviewPrepare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r.Context())
	if u != nil {
		if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
			writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
			return
		}
	}
	var req struct {
		ChannelIDs []int64 `json:"channel_ids"`
	}
	if !decodeIPTVBody(w, r, &req) {
		return
	}

	owner := iptvIsOwner(r)
	kidsOnly := iptvKidsOnly(r)
	_, maxStreams := s.iptvMemberAccess(r.Context())
	var userID int64
	if u != nil {
		userID = u.ID
	}

	layout, err := s.iptv.PrepareMultiview(r.Context(), iptv.MultiviewPrepareInput{
		UserID:              userID,
		Viewer:              iptvViewerKey(r),
		IsOwner:             owner,
		KidsOnly:            kidsOnly,
		ChannelIDs:          req.ChannelIDs,
		MaxHouseholdScreens: maxStreams,
		Slots:               s.iptvSlots,
	})
	if err != nil {
		var scrErr *iptv.ScreensInUseError
		if errors.As(err, &scrErr) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"detail":    scrErr.Error(),
				"code":      "iptv_screens_in_use",
				"needed":    scrErr.Needed,
				"available": scrErr.Available,
				"max":       scrErr.Max,
			})
			return
		}
		if errors.Is(err, iptv.ErrScreensInUse) {
			writeIPTVScreensInUse(w)
			return
		}
		writeIPTVError(w, err, "channel not found")
		return
	}

	if owner {
		writeJSON(w, http.StatusOK, layout)
		return
	}

	tiles := make([]iptvViewerMultiviewTile, 0, len(layout.Tiles))
	for _, t := range layout.Tiles {
		tiles = append(tiles, iptvViewerMultiviewTile{
			ChannelID:  t.ChannelID,
			Name:       t.Name,
			Number:     t.Number,
			GroupTitle: t.GroupTitle,
			LogoURL:    t.LogoURL,
			StreamPath: t.StreamPath,
			OnNow:      iptvViewerProgramOf(t.OnNow),
			UpNext:     iptvViewerProgramOf(t.UpNext),
		})
	}
	writeJSON(w, http.StatusOK, iptvViewerMultiviewLayout{
		GroupID:    layout.GroupID,
		Layout:     layout.Layout,
		ChannelIDs: layout.ChannelIDs,
		Tiles:      tiles,
		MaxTiles:   layout.MaxTiles,
	})
}

// ── Live TV DVR ──────────────────────────────────────────────────────────────

type iptvDVRRecordingView struct {
	ID            string `json:"id"`
	UserID        int64  `json:"user_id"`
	Username      string `json:"username,omitempty"`
	ChannelID     int64  `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	ChannelNumber string `json:"channel_number,omitempty"`
	ProgramTitle  string `json:"program_title"`
	KidSafe       bool   `json:"kid_safe,omitempty"`
	Filename      string `json:"filename"`
	RelPath       string `json:"rel_path,omitempty"`
	FilePath      string `json:"file_path,omitempty"`
	Status        string `json:"status"`
	StopReason    string `json:"stop_reason,omitempty"`
	DurationMin   int    `json:"duration_min"`
	BytesWritten  int64  `json:"bytes_written"`
	StartedAt     string `json:"started_at"`
	EndedAt       string `json:"ended_at,omitempty"`
	CanStop       bool   `json:"can_stop"`
}

func dvrViewForCaller(rec iptv.DVRRecording, caller *auth.User, owner bool) iptvDVRRecordingView {
	canStop := rec.Status == iptv.DVRStatusRecording && (owner || (caller != nil && caller.ID > 0 && rec.UserID == caller.ID))
	v := iptvDVRRecordingView{
		ID:            rec.ID,
		UserID:        rec.UserID,
		Username:      rec.Username,
		ChannelID:     rec.ChannelID,
		ChannelName:   rec.ChannelName,
		ChannelNumber: rec.ChannelNumber,
		ProgramTitle:  rec.ProgramTitle,
		Filename:      rec.Filename,
		Status:        rec.Status,
		StopReason:    rec.StopReason,
		DurationMin:   rec.DurationMin,
		BytesWritten:  rec.BytesWritten,
		StartedAt:     rec.StartedAt,
		EndedAt:       rec.EndedAt,
		CanStop:       canStop,
	}
	if owner {
		v.KidSafe = rec.KidSafe
		v.RelPath = rec.RelPath
		v.FilePath = rec.FilePath
	}
	return v
}

func (s *Server) resolveIPTVRecordingRoot(ctx context.Context) (string, error) {
	if s.library != nil {
		if root, err := s.library.DefaultRoot(ctx, library.KindTV); err == nil {
			if p := strings.TrimSpace(root.Path); p != "" {
				if fi, serr := os.Stat(p); serr == nil && fi.IsDir() {
					return p, nil
				}
			}
		}
	}
	if p := strings.TrimSpace(s.configuredMediaDirCtx(ctx)); p != "" {
		if fi, serr := os.Stat(p); serr == nil && fi.IsDir() {
			return p, nil
		}
	}
	return "", &iptv.InputError{Msg: "media library folder is not reachable"}
}

func (s *Server) handleIPTVDVRList(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r.Context())
	owner := iptvIsOwner(r)
	kidsOnly := iptvKidsOnly(r)

	all := s.iptv.DVR().List()
	out := make([]iptvDVRRecordingView, 0, len(all))
	for _, rec := range all {
		if !owner && (u == nil || u.ID <= 0 || rec.UserID != u.ID || (kidsOnly && !rec.KidSafe)) {
			continue
		}
		out = append(out, dvrViewForCaller(rec, u, owner))
	}
	writeJSON(w, http.StatusOK, out)
}

type iptvMemberRecordingKey struct {
	srv    weak.Pointer[Server]
	userID int64
}

// iptvMemberRecordings holds the household accounts with a recording running: one per account.
var iptvMemberRecordings sync.Map

// claimIPTVRecording takes one of the household's Live TV screens for a recording, which uses a
// provider connection just like a stream. When it is refused the answer is already written.
func (s *Server) claimIPTVRecording(w http.ResponseWriter, r *http.Request, userID int64) (release func(), ok bool) {
	key := iptvMemberRecordingKey{srv: weak.Make(s), userID: userID}
	if _, busy := iptvMemberRecordings.LoadOrStore(key, true); busy {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"detail": "You already have a Live TV recording running. Stop it first.",
			"code":   "dvr_limit_reached",
		})
		return nil, false
	}
	_, maxStreams := s.iptvMemberAccess(r.Context())
	// Its own viewer name, so the member's next channel cannot take the screen from the recording.
	releaseScreen, free := s.iptvSlots.AcquireChannel("dvr:"+iptvViewerKey(r), "", maxStreams)
	if !free {
		iptvMemberRecordings.Delete(key)
		writeIPTVScreensInUse(w)
		return nil, false
	}
	return func() {
		iptvMemberRecordings.Delete(key)
		releaseScreen(false)
	}, true
}

func (s *Server) waitForIPTVRecordingEnd(recID string) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for range tick.C {
		if rec, ok := s.iptv.DVR().Get(recID); !ok || rec.Status != iptv.DVRStatusRecording {
			return
		}
	}
}

func (s *Server) handleIPTVDVRStart(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r.Context())
	owner := iptvIsOwner(r)
	if u == nil || (!owner && u.ID <= 0) {
		writeError(w, http.StatusForbidden, "sign in with an account to record Live TV")
		return
	}
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), u); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}

	var req struct {
		ChannelID   int64 `json:"channel_id"`
		DurationMin int   `json:"duration_min"`
	}
	if !decodeIPTVBody(w, r, &req) {
		return
	}

	mediaRoot, err := s.resolveIPTVRecordingRoot(r.Context())
	if err != nil {
		writeIPTVError(w, err, "media folder not found")
		return
	}

	role := u.Role
	kidsOnly := iptvKidsOnly(r)
	callerSnap := *u
	detachedReq := r.Clone(context.WithoutCancel(r.Context()))
	channelID := req.ChannelID

	authCheck := func() bool {
		doneOp, ok := s.maint.TryBeginOp()
		if !ok {
			return false
		}
		defer doneOp()

		if !s.streamStillAuthorized(detachedReq, false, role) {
			return false
		}
		chkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if !owner {
			if on, _ := s.iptvMemberAccess(chkCtx); !on {
				return false
			}
		}
		if blocked, _, _, _ := s.CheckPlaybackPolicy(chkCtx, &callerSnap); blocked {
			return false
		}
		_, cerr := s.iptv.GetChannelForStream(chkCtx, channelID, kidsOnly)
		return cerr == nil
	}

	release := func() {}
	if !owner {
		var ok bool
		if release, ok = s.claimIPTVRecording(w, r, u.ID); !ok {
			return
		}
	}

	rec, err := s.iptv.DVR().Start(r.Context(), iptv.DVRStartInput{
		UserID:      u.ID,
		Username:    u.Username,
		KidsOnly:    kidsOnly,
		ChannelID:   req.ChannelID,
		DurationMin: req.DurationMin,
		MediaRoot:   mediaRoot,
		AuthCheck:   authCheck,
	})
	if err != nil {
		release()
		switch {
		case errors.Is(err, iptv.ErrDVRLimitReached):
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"detail": "Maximum concurrent Live TV recordings reached (2 active). Stop a recording first.",
				"code":   "dvr_limit_reached",
			})
		case errors.Is(err, iptv.ErrDVRInsufficientSpace):
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{
				"detail": "Not enough free disk space in the library folder to record Live TV. Free some space or lower the Low-Disk Safety Brake in Settings.",
				"code":   "insufficient_disk_space",
			})
		case errors.Is(err, iptv.ErrDVRFFmpegMissing):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": "ffmpeg is not available on this server for Live TV recording.",
				"code":   "ffmpeg_unavailable",
			})
		default:
			writeIPTVError(w, err, "channel not found")
		}
		return
	}

	if !owner {
		go func() {
			defer release()
			s.waitForIPTVRecordingEnd(rec.ID)
		}()
	}

	writeJSON(w, http.StatusCreated, dvrViewForCaller(rec, u, owner))
}

func (s *Server) handleIPTVDVRStop(w http.ResponseWriter, r *http.Request) {
	recID := strings.TrimSpace(r.PathValue("id"))
	if recID == "" || len(recID) > 64 {
		writeError(w, http.StatusBadRequest, "invalid recording id")
		return
	}

	u, _ := auth.UserFromContext(r.Context())
	owner := iptvIsOwner(r)
	kidsOnly := iptvKidsOnly(r)

	existing, ok := s.iptv.DVR().Get(recID)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if !owner {
		if kidsOnly && (u == nil || u.ID <= 0 || existing.UserID != u.ID || !existing.KidSafe) {
			writeError(w, http.StatusNotFound, "recording not found")
			return
		}
		if u == nil || u.ID <= 0 || existing.UserID != u.ID {
			writeError(w, http.StatusForbidden, "you can only stop recordings that you started")
			return
		}
	}

	stopped, err := s.iptv.DVR().Stop(r.Context(), recID)
	if err != nil && !errors.Is(err, iptv.ErrDVRAlreadyStopped) {
		writeIPTVError(w, err, "recording not found")
		return
	}
	writeJSON(w, http.StatusOK, dvrViewForCaller(stopped, u, owner))
}
