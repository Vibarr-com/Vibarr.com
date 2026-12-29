package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/exchange"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

const (
	maxConcurrentPeerDownloads = 3
	maxRetainedPeerDownloads   = 50
)

var (
	errPeerDownloadDuplicate = errors.New("this item is already being downloaded")
	errPeerDownloadBusy      = errors.New("maximum concurrent peer downloads reached; wait for one to finish")
	errPeerDownloadTempInUse = errors.New("another import may still be writing this file; try again in a few minutes")
	peerDownloadRegistry     sync.Map // map[*Server]*peerDownloadTracker

	activePeerDownloadTemps sync.Map // temp file paths a running peer download owns
)

// peerDownloadTempIdle is how long a temp file no running download owns must sit untouched before
// it counts as left behind by a crash.
const peerDownloadTempIdle = 2 * time.Minute

// PeerDownloadJob tracks an owner-initiated server-to-server file download into a local library root.
type PeerDownloadJob struct {
	ID         string  `json:"id"`
	PeerID     int64   `json:"peer_id"`
	PeerName   string  `json:"peer_name"`
	ItemID     string  `json:"item_id"`
	MediaType  string  `json:"media_type"`
	Title      string  `json:"title"`
	Year       int     `json:"year,omitempty"`
	Season     int     `json:"season,omitempty"`
	Episode    int     `json:"episode,omitempty"`
	RootID     string  `json:"root_id"`
	RootLabel  string  `json:"root_label"`
	RelPath    string  `json:"rel_path"`
	Status     string  `json:"status"` // downloading | importing | completed | failed | cancelled
	BytesDone  int64   `json:"bytes_done"`
	TotalBytes int64   `json:"total_bytes"`
	Pct        float64 `json:"pct"`
	Error      string  `json:"error,omitempty"`
	StartedAt  string  `json:"started_at"`
	FinishedAt string  `json:"finished_at,omitempty"`
}

type peerDownloadEntry struct {
	job    PeerDownloadJob
	cancel context.CancelFunc
	seq    uint64
}

type peerDownloadTracker struct {
	mu      sync.Mutex
	entries map[string]*peerDownloadEntry
	seq     uint64
}

func (s *Server) peerDownloadMgr() *peerDownloadTracker {
	if v, ok := peerDownloadRegistry.Load(s); ok {
		return v.(*peerDownloadTracker)
	}
	fresh := &peerDownloadTracker{entries: make(map[string]*peerDownloadEntry)}
	actual, _ := peerDownloadRegistry.LoadOrStore(s, fresh)
	return actual.(*peerDownloadTracker)
}

func newPeerDownloadID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b[:])
}

func isActivePeerDownloadStatus(status string) bool {
	return status == "downloading" || status == "importing"
}

func (t *peerDownloadTracker) Start(job PeerDownloadJob) (PeerDownloadJob, context.Context, context.CancelFunc, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	active := 0
	for _, e := range t.entries {
		if isActivePeerDownloadStatus(e.job.Status) {
			active++
			if e.job.PeerID == job.PeerID && e.job.ItemID == job.ItemID {
				return PeerDownloadJob{}, nil, nil, errPeerDownloadDuplicate
			}
		}
	}
	if active >= maxConcurrentPeerDownloads {
		return PeerDownloadJob{}, nil, nil, errPeerDownloadBusy
	}

	t.seq++
	job.ID = newPeerDownloadID()
	job.Status = "downloading"
	job.StartedAt = time.Now().UTC().Format(time.RFC3339)

	ctx, cancel := context.WithCancel(context.Background())
	t.entries[job.ID] = &peerDownloadEntry{
		job:    job,
		cancel: cancel,
		seq:    t.seq,
	}
	t.pruneLocked()
	return job, ctx, cancel, nil
}

func (t *peerDownloadTracker) UpdateProgress(id string, bytesDone, totalBytes int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[id]
	if !ok || !isActivePeerDownloadStatus(e.job.Status) {
		return
	}
	e.job.BytesDone = bytesDone
	if totalBytes > 0 {
		e.job.TotalBytes = totalBytes
		pct := float64(bytesDone) * 100 / float64(totalBytes)
		if pct > 100 {
			pct = 100
		}
		e.job.Pct = pct
	}
}

func (t *peerDownloadTracker) SetStatus(id, status, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[id]
	if !ok {
		return
	}
	// Do not overwrite an explicit cancellation with a downstream failure.
	if e.job.Status == "cancelled" && status == "failed" {
		return
	}
	e.job.Status = status
	if errMsg != "" {
		e.job.Error = errMsg
	}
	if !isActivePeerDownloadStatus(status) {
		e.cancel = nil
		if e.job.FinishedAt == "" {
			e.job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if status == "completed" {
			e.job.Pct = 100
		}
		t.pruneLocked()
	}
}

func (t *peerDownloadTracker) Cancel(id string) bool {
	t.mu.Lock()
	e, ok := t.entries[id]
	if !ok || !isActivePeerDownloadStatus(e.job.Status) {
		t.mu.Unlock()
		return false
	}
	cancel := e.cancel
	e.job.Status = "cancelled"
	e.job.Error = "cancelled by owner"
	e.job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	e.cancel = nil
	t.pruneLocked()
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

func (t *peerDownloadTracker) List() []PeerDownloadJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	type ordered struct {
		seq uint64
		job PeerDownloadJob
	}
	items := make([]ordered, 0, len(t.entries))
	for _, e := range t.entries {
		items = append(items, ordered{seq: e.seq, job: e.job})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].seq > items[j].seq })
	out := make([]PeerDownloadJob, len(items))
	for i, it := range items {
		out[i] = it.job
	}
	return out
}

func (t *peerDownloadTracker) pruneLocked() {
	if len(t.entries) <= maxRetainedPeerDownloads {
		return
	}
	type finished struct {
		id  string
		seq uint64
	}
	done := make([]finished, 0, len(t.entries))
	for id, e := range t.entries {
		if !isActivePeerDownloadStatus(e.job.Status) {
			done = append(done, finished{id: id, seq: e.seq})
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].seq < done[j].seq })
	for _, d := range done {
		if len(t.entries) <= maxRetainedPeerDownloads {
			break
		}
		delete(t.entries, d.id)
	}
}

func sanitizeDownloadFilename(raw string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' || r == ';' {
			return -1
		}
		return r
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "download.mkv"
	}
	return base
}

// handleExchangeV1Download serves a shared media file as a download to an authorized peer
// when the host owner has explicitly enabled allow_downloads for that peer.
func (s *Server) handleExchangeV1Download(w http.ResponseWriter, r *http.Request) {
	peer, _ := peerFromContext(r.Context())
	if peer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	if !peer.AllowDownloads {
		writeError(w, http.StatusForbidden, "downloads are not enabled for this peer")
		return
	}
	itemID := strings.TrimSpace(r.URL.Query().Get("item"))
	if itemID == "" || len(itemID) > 64 {
		writeError(w, http.StatusBadRequest, "item is required")
		return
	}

	streamCtx, releasePeerSlot, ok := s.exchange.AcquirePeerStream(r.Context(), peer.ID, peer.MaxStreams)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, exchange.ErrStreamLimitReached.Error())
		return
	}
	defer releasePeerSlot()

	// Re-verify peer credentials and flags after registering the stream cancel hook.
	freshPeer, err := s.exchange.AuthenticatePeer(streamCtx, extractPeerToken(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, exchange.ErrPeerUnauthorized.Error())
		return
	}
	if freshPeer.SharePaused {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}
	if !freshPeer.AllowDownloads {
		writeError(w, http.StatusForbidden, "downloads are not enabled for this peer")
		return
	}
	if s.isLockdownEnabled(streamCtx) {
		writeLockdownError(w)
		return
	}
	peer = freshPeer

	scanned, _, _, err := s.scanAllowedPeerLibrary(streamCtx, r, peer)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read shared library")
		return
	}
	var match *localPeerMedia
	for i := range scanned {
		if scanned[i].Item.ItemID == itemID {
			match = &scanned[i]
			break
		}
	}
	if match == nil {
		writeError(w, http.StatusNotFound, "media item not found")
		return
	}
	if !player.IsVideoExt(filepath.Ext(match.RelPath)) || player.IsWorkFile(filepath.Base(match.RelPath)) {
		writeError(w, http.StatusNotFound, "media item not found")
		return
	}
	full, err := player.SafeResolve(s.configuredMediaDir(r), match.RelPath)
	if err != nil {
		writeError(w, http.StatusForbidden, "media path unavailable")
		return
	}

	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "invalid media file")
		return
	}
	if err := streamCtx.Err(); err != nil {
		writeError(w, http.StatusForbidden, exchange.ErrPeerPaused.Error())
		return
	}

	safeName := sanitizeDownloadFilename(info.Name())
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": safeName})
	if disp == "" {
		disp = `attachment; filename="download.mkv"`
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", disp)
	defer s.endStreamOnMaintenance(w)()
	http.ServeContent(w, r, safeName, info.ModTime(), &ctxReadSeeker{ctx: streamCtx, rs: f})
}

type peerDownloadRequest struct {
	ItemID      string `json:"item_id"`
	MediaType   string `json:"media_type"`
	Title       string `json:"title"`
	Year        int    `json:"year"`
	Season      int    `json:"season"`
	Episode     int    `json:"episode"`
	EpisodeName string `json:"episode_name"`
	Ext         string `json:"ext"`
	TMDBID      int64  `json:"tmdb_id"`
	PosterURL   string `json:"poster_url"`
	Overview    string `json:"overview"`
	Variant     string `json:"variant"`
}

func (s *Server) handleExchangePeerDownload(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to download from a peer server.")
		return
	}
	peerID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || peerID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid peer id")
		return
	}

	var req peerDownloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	req.ItemID = strings.TrimSpace(req.ItemID)
	if req.ItemID == "" || len(req.ItemID) > 64 {
		writeError(w, http.StatusBadRequest, "item_id is required")
		return
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType != "movie" && mediaType != "tv" {
		writeError(w, http.StatusBadRequest, "media_type must be movie or tv")
		return
	}

	if s.worker != nil && s.worker.Snapshot().LowDiskBrakeOn {
		writeError(w, http.StatusInsufficientStorage, "low-disk safety brake is active; free disk space before downloading")
		return
	}

	peer, err := s.exchange.GetPeer(r.Context(), peerID)
	if err != nil {
		if errors.Is(err, exchange.ErrPeerNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !peer.CanWatchRemote {
		writeError(w, http.StatusBadRequest, "this server has not shared its library with you")
		return
	}
	if !peer.RemoteAllowDownloads {
		writeError(w, http.StatusForbidden, "this peer server does not allow downloads")
		return
	}

	root, err := s.library.DefaultRoot(r.Context(), mediaType)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not resolve target library folder")
		return
	}
	mainRoot, err := s.library.MainRoot(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not resolve main library folder")
		return
	}

	ext := strings.ToLower(strings.TrimSpace(req.Ext))
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	if !player.IsVideoExt(ext) {
		ext = ".mkv"
	}

	safeTitle := importer.SafeName(req.Title)
	var target importer.Target
	if mediaType == "movie" {
		target = importer.Target{
			Kind:      "movie",
			Title:     safeTitle,
			Year:      req.Year,
			SlotLabel: strings.TrimSpace(req.Variant),
			Ext:       ext,
		}
	} else {
		target = importer.Target{
			Kind:    "episode",
			Title:   safeTitle,
			Season:  req.Season,
			Episode: req.Episode,
			Ext:     ext,
		}
	}
	relPath, err := importer.BuildTarget(target)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	dstAbs, err := player.SafeResolve(root.Path, relPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, "target path is outside the library folder")
		return
	}
	if _, err := os.Lstat(dstAbs); err == nil {
		writeError(w, http.StatusConflict, "file already exists in library")
		return
	}

	mgr := s.peerDownloadMgr()
	job, bgCtx, cancel, err := mgr.Start(PeerDownloadJob{
		PeerID:    peer.ID,
		PeerName:  peer.Name,
		ItemID:    req.ItemID,
		MediaType: mediaType,
		Title:     safeTitle,
		Year:      req.Year,
		Season:    req.Season,
		Episode:   req.Episode,
		RootID:    string(root.ID),
		RootLabel: root.Label,
		RelPath:   relPath,
	})
	if err != nil {
		if errors.Is(err, errPeerDownloadDuplicate) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, errPeerDownloadBusy) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	go s.runPeerDownload(bgCtx, cancel, mgr, job, req, mediaType, root, mainRoot, dstAbs)
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) runPeerDownload(
	bgCtx context.Context,
	cancel context.CancelFunc,
	mgr *peerDownloadTracker,
	job PeerDownloadJob,
	req peerDownloadRequest,
	mediaType string,
	root library.RootFolder,
	mainRoot library.RootFolder,
	dstAbs string,
) {
	defer cancel()

	tmpPath := dstAbs + ".vibarr.import.tmp"
	createdTmp := false
	committed := false
	defer func() {
		if !createdTmp {
			return
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
		activePeerDownloadTemps.Delete(tmpPath)
	}()

	var stalled atomic.Bool
	failJob := func(msg string) {
		if !stalled.Load() && errors.Is(bgCtx.Err(), context.Canceled) {
			mgr.SetStatus(job.ID, "cancelled", "cancelled by owner")
			return
		}
		mgr.SetStatus(job.ID, "failed", msg)
		slog.Warn("peer download failed", "job_id", job.ID, "peer_id", job.PeerID, "error", msg)
		if s.events != nil {
			_, _ = s.events.Publish(context.Background(), "exchange.download_failed", map[string]any{
				"job_id":    job.ID,
				"peer_id":   job.PeerID,
				"peer_name": job.PeerName,
				"title":     job.Title,
				"rel_path":  job.RelPath,
				"error":     msg,
			}, "exchange", job.ID)
		}
	}

	resp, err := s.exchange.OpenPeerDownload(bgCtx, job.PeerID, job.ItemID)
	if err != nil {
		failJob(fmt.Sprintf("could not start download from peer: %v", err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			failJob("peer server revoked access")
		case http.StatusForbidden:
			failJob("peer server does not allow downloading this item")
		case http.StatusNotFound:
			failJob("media item not found on peer server")
		case http.StatusTooManyRequests:
			failJob("peer server stream limit reached")
		default:
			failJob(fmt.Sprintf("peer download failed (HTTP %d)", resp.StatusCode))
		}
		return
	}

	totalBytes := resp.ContentLength
	if totalBytes > 0 {
		mgr.UpdateProgress(job.ID, 0, totalBytes)
	}

	parentDir := filepath.Dir(dstAbs)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		failJob(fmt.Sprintf("could not create library directory: %v", err))
		return
	}
	realRoot, err := filepath.EvalSymlinks(root.Path)
	if err != nil {
		failJob(fmt.Sprintf("could not verify library folder: %v", err))
		return
	}
	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil || !player.IsContained(realRoot, realParent) {
		failJob("target directory escaped library folder")
		return
	}

	f, err := openPeerDownloadTemp(tmpPath)
	if err != nil {
		failJob(fmt.Sprintf("could not create temp file: %v", err))
		return
	}
	createdTmp = true

	const (
		peerDownloadMaxBytes      int64 = 250 << 30 // 250 GiB safety cap
		peerDownloadDiskCheckStep int64 = 64 << 20  // re-check low-disk brake every 64 MiB
		peerDownloadStallTimeout        = 2 * time.Minute
	)
	if totalBytes > peerDownloadMaxBytes {
		_ = f.Close()
		failJob("peer file exceeds maximum allowed download size")
		return
	}

	stallTimer := time.AfterFunc(peerDownloadStallTimeout, func() {
		stalled.Store(true)
		cancel()
	})
	defer stallTimer.Stop()

	buf := make([]byte, 256*1024)
	var bytesDone, nextDiskCheck int64
	nextDiskCheck = peerDownloadDiskCheckStep
	for {
		if err := bgCtx.Err(); err != nil {
			_ = f.Close()
			if stalled.Load() {
				failJob("download stalled: peer stopped sending data")
			} else {
				failJob("cancelled")
			}
			return
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stallTimer.Reset(peerDownloadStallTimeout)
			if totalBytes > 0 && bytesDone+int64(n) > totalBytes {
				_ = f.Close()
				failJob("peer sent more data than declared Content-Length")
				return
			}
			if bytesDone+int64(n) > peerDownloadMaxBytes {
				_ = f.Close()
				failJob("peer download exceeded maximum allowed size")
				return
			}
			wn, werr := f.Write(buf[:n])
			bytesDone += int64(wn)
			mgr.UpdateProgress(job.ID, bytesDone, totalBytes)
			if werr != nil {
				_ = f.Close()
				failJob(fmt.Sprintf("write error: %v", werr))
				return
			}
			if bytesDone >= nextDiskCheck {
				nextDiskCheck = bytesDone + peerDownloadDiskCheckStep
				if s.worker != nil && s.worker.Snapshot().LowDiskBrakeOn {
					_ = f.Close()
					failJob("download aborted: low disk safety brake active")
					return
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			if stalled.Load() {
				failJob("download stalled: peer stopped sending data")
			} else {
				failJob(fmt.Sprintf("download interrupted: %v", rerr))
			}
			return
		}
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()
		failJob(fmt.Sprintf("sync error: %v", err))
		return
	}
	if err := f.Close(); err != nil {
		failJob(fmt.Sprintf("close error: %v", err))
		return
	}
	if bytesDone == 0 {
		failJob("peer returned an empty file")
		return
	}

	if err := commitPeerDownloadFile(tmpPath, dstAbs); err != nil {
		failJob(fmt.Sprintf("could not commit downloaded file: %v", err))
		return
	}
	committed = true

	mgr.SetStatus(job.ID, "importing", "")
	kind := scanner.KindMovie
	if mediaType == "tv" {
		kind = scanner.KindEpisode
	}
	importRes, err := scanner.ImportInto(bgCtx, s.db, s.meta, root.Path, scanner.RootTarget{
		ID:     string(root.ID),
		MainID: string(mainRoot.ID),
	}, []scanner.ImportItem{{
		RelPath:   job.RelPath,
		Kind:      kind,
		TMDBID:    req.TMDBID,
		Title:     req.Title,
		Year:      req.Year,
		Overview:  req.Overview,
		PosterURL: req.PosterURL,
		Season:    req.Season,
		Episode:   req.Episode,
		SlotLabel: strings.TrimSpace(req.Variant),
	}})
	if err != nil {
		failJob(fmt.Sprintf("library import failed: %v", err))
		return
	}
	if len(importRes.Errors) > 0 {
		failJob(fmt.Sprintf("library import failed: %s", importRes.Errors[0].Error))
		return
	}

	s.invalidateWatchIndex()
	mgr.UpdateProgress(job.ID, bytesDone, bytesDone)
	mgr.SetStatus(job.ID, "completed", "")

	if s.events != nil {
		_, _ = s.events.Publish(context.Background(), "exchange.download_completed", map[string]any{
			"job_id":     job.ID,
			"peer_id":    job.PeerID,
			"peer_name":  job.PeerName,
			"title":      job.Title,
			"media_type": mediaType,
			"root_id":    string(root.ID),
			"root_label": root.Label,
			"rel_path":   job.RelPath,
			"bytes_done": bytesDone,
		}, "exchange", job.ID)
	}
}

// openPeerDownloadTemp creates tmpPath for one download, replacing a copy a crash left behind.
// On success the caller owns the path until it deletes it from activePeerDownloadTemps.
func openPeerDownloadTemp(tmpPath string) (f *os.File, err error) {
	if _, running := activePeerDownloadTemps.LoadOrStore(tmpPath, struct{}{}); running {
		return nil, errPeerDownloadTempInUse
	}
	defer func() {
		if err != nil {
			activePeerDownloadTemps.Delete(tmpPath)
		}
	}()
	if fi, serr := os.Lstat(tmpPath); serr == nil && fi.Mode().IsRegular() {
		if time.Since(fi.ModTime()) < peerDownloadTempIdle {
			return nil, errPeerDownloadTempInUse
		}
		if rerr := os.Remove(tmpPath); rerr != nil {
			return nil, rerr
		}
	}
	return os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
}

func commitPeerDownloadFile(tmpPath, dstAbs string) error {
	if err := os.Link(tmpPath, dstAbs); err == nil {
		_ = os.Remove(tmpPath)
		return nil
	} else if errors.Is(err, os.ErrExist) {
		return err
	}
	// Fallback when the target filesystem does not support hard links.
	if _, err := os.Lstat(dstAbs); err == nil {
		return os.ErrExist
	}
	return os.Rename(tmpPath, dstAbs)
}

func (s *Server) handleExchangeListDownloads(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"downloads": s.peerDownloadMgr().List(),
	})
}

func (s *Server) handleExchangeCancelDownload(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to cancel a peer download.")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "download id is required")
		return
	}
	if !s.peerDownloadMgr().Cancel(id) {
		writeError(w, http.StatusNotFound, "active peer download not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
}
