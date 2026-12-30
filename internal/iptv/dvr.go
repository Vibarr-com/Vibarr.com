package iptv

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
	"weak"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	// DVRFolderName is the subdirectory inside the library folder where Live TV recordings are saved.
	DVRFolderName = "Live Recordings"

	// MinDVRFreeBytes is the least free space a recording needs, however low the owner's disk floor is.
	MinDVRFreeBytes uint64 = 2 << 30

	defaultDiskFloorGB = 10.0

	// Below the owner's disk floor the whole server pauses its work, so a recording ends this much earlier.
	dvrDiskReserve uint64 = 1 << 30

	// MaxConcurrentDVRRecordings caps simultaneous active recordings across the household.
	MaxConcurrentDVRRecordings = 2

	// Duration bounds (minutes) for a single Live TV recording.
	MinDVRDurationMinutes     = 1
	MaxDVRDurationMinutes     = 240
	DefaultDVRDurationMinutes = 60
	dvrEPGPadding             = 5 * time.Minute

	defaultDVRAuthRecheckEvery = 15 * time.Second
	defaultDVRDiskRecheckEvery = 60 * time.Second
	maxDVRFinishedHistory      = 100
	maxDVRComponentBytes       = 100

	// A fast stream can outrun the timed disk check, so free space is also checked per this many bytes.
	defaultDVRDiskRecheckBytes int64 = 256 << 20

	// A failed HLS playlist or segment request is tried this often, waiting longer each time.
	dvrHLSTries            = 4
	defaultDVRHLSRetryWait = time.Second
)

var (
	ErrDVRLimitReached      = errors.New("maximum concurrent Live TV recordings reached")
	ErrDVRInsufficientSpace = errors.New("not enough free disk space to record Live TV")
	ErrDVRFFmpegMissing     = errors.New("ffmpeg is not available on this server")
	ErrDVRAlreadyStopped    = errors.New("recording has already stopped")

	errDVRStreamEnded = errors.New("upstream ended the stream")
	errDVRPipeClosed  = errors.New("recorder stopped taking data")
)

// DVRStatus names the lifecycle state of a Live TV recording.
const (
	DVRStatusRecording = "recording"
	DVRStatusCompleted = "completed"
	DVRStatusStopped   = "stopped"
	DVRStatusFailed    = "failed"
)

// DVRRecording represents an active or finished Live TV recording.
type DVRRecording struct {
	ID            string `json:"id"`
	UserID        int64  `json:"user_id"`
	Username      string `json:"username,omitempty"`
	ChannelID     int64  `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	ChannelNumber string `json:"channel_number,omitempty"`
	ProgramTitle  string `json:"program_title"`
	KidSafe       bool   `json:"kid_safe"`
	Filename      string `json:"filename"`
	RelPath       string `json:"rel_path,omitempty"`
	FilePath      string `json:"file_path,omitempty"`
	Status        string `json:"status"`
	StopReason    string `json:"stop_reason,omitempty"`
	DurationMin   int    `json:"duration_min"`
	BytesWritten  int64  `json:"bytes_written"`
	StartedAt     string `json:"started_at"`
	EndedAt       string `json:"ended_at,omitempty"`
}

// DVRStartInput configures a new detached Live TV recording.
type DVRStartInput struct {
	UserID      int64
	Username    string
	KidsOnly    bool
	ChannelID   int64
	DurationMin int
	MediaRoot   string
	// AuthCheck is polled every 15 seconds while recording; returning false stops the recording.
	AuthCheck func() bool
}

type dvrJob struct {
	rec          DVRRecording
	bytesWritten atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}

	reasonMu   sync.Mutex
	stopReason string
}

func (j *dvrJob) requestStop(reason string) {
	j.reasonMu.Lock()
	if j.stopReason == "" {
		j.stopReason = reason
	}
	j.reasonMu.Unlock()
	j.stopOnce.Do(func() { close(j.stopCh) })
}

func (j *dvrJob) reason() string {
	j.reasonMu.Lock()
	defer j.reasonMu.Unlock()
	return j.stopReason
}

// DVRManager manages detached Live TV recordings and persists recent recording metadata.
type DVRManager struct {
	svc *Service

	// Tunables overridable in tests.
	FreeBytes         func(path string) (uint64, error)
	MinFreeBytes      uint64
	MaxConcurrent     int
	AuthCheckInterval time.Duration
	DiskCheckInterval time.Duration
	DiskCheckBytes    int64
	HLSRetryWait      time.Duration

	mu        sync.Mutex
	loaded    bool
	closed    bool
	active    map[string]*dvrJob
	history   []DVRRecording
	stateFile string
}

// NewDVRManager creates a DVR recorder manager bound to svc.
func NewDVRManager(svc *Service) *DVRManager {
	stateFile := ""
	if svc != nil && strings.TrimSpace(svc.configDir) != "" {
		stateFile = filepath.Join(svc.configDir, "iptv", "dvr_recordings.json")
	}
	return &DVRManager{
		svc:               svc,
		FreeBytes:         diagnostics.FreeBytes,
		MinFreeBytes:      MinDVRFreeBytes,
		MaxConcurrent:     MaxConcurrentDVRRecordings,
		AuthCheckInterval: defaultDVRAuthRecheckEvery,
		DiskCheckInterval: defaultDVRDiskRecheckEvery,
		active:            map[string]*dvrJob{},
		stateFile:         stateFile,
	}
}

var (
	dvrRegistryMu sync.Mutex
	dvrManagers   = map[weak.Pointer[Service]]*DVRManager{}
)

// DVR returns the DVRManager associated with s, creating one lazily if needed.
func (s *Service) DVR() *DVRManager {
	dvrRegistryMu.Lock()
	defer dvrRegistryMu.Unlock()
	for k := range dvrManagers {
		if k.Value() == nil {
			delete(dvrManagers, k)
		}
	}
	wp := weak.Make(s)
	if m, ok := dvrManagers[wp]; ok {
		return m
	}
	m := NewDVRManager(s)
	dvrManagers[wp] = m
	return m
}

// ShutdownDVR gracefully stops all active DVR recordings on s and waits for trailers to flush.
func (s *Service) ShutdownDVR() {
	dvrRegistryMu.Lock()
	m, ok := dvrManagers[weak.Make(s)]
	dvrRegistryMu.Unlock()
	if ok && m != nil {
		m.Shutdown()
	}
}

func (m *DVRManager) now() time.Time {
	if m.svc != nil && m.svc.Now != nil {
		return m.svc.Now().UTC()
	}
	return time.Now().UTC()
}

func (m *DVRManager) freeBytes(path string) (uint64, error) {
	if m.FreeBytes != nil {
		return m.FreeBytes(path)
	}
	return diagnostics.FreeBytes(path)
}

// minFreeBytes is the free space a recording needs, both to start and to keep going: the reserve above
// the owner's disk floor, which counts as at least MinDVRFreeBytes.
func (m *DVRManager) minFreeBytes() uint64 {
	least := MinDVRFreeBytes
	if m.MinFreeBytes > 0 {
		least = m.MinFreeBytes
	}
	return max(least, m.ownerDiskFloor()) + dvrDiskReserve
}

func (m *DVRManager) belowRecordingFloor(dir string) bool {
	free, err := m.freeBytes(dir)
	return err != nil || free < m.minFreeBytes()
}

func (m *DVRManager) ownerDiskFloor() uint64 {
	gb := defaultDiskFloorGB
	if m.svc != nil && m.svc.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var raw string
		var v float64
		if err := m.svc.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'").Scan(&raw); err == nil &&
			json.Unmarshal([]byte(raw), &v) == nil && v > 0 {
			gb = v
		}
	}
	return uint64(gb * (1 << 30))
}

func (m *DVRManager) maxConcurrent() int {
	if m.MaxConcurrent > 0 {
		return m.MaxConcurrent
	}
	return MaxConcurrentDVRRecordings
}

func (m *DVRManager) authEvery() time.Duration {
	if m.AuthCheckInterval > 0 {
		return m.AuthCheckInterval
	}
	return defaultDVRAuthRecheckEvery
}

func (m *DVRManager) diskEvery() time.Duration {
	if m.DiskCheckInterval > 0 {
		return m.DiskCheckInterval
	}
	return defaultDVRDiskRecheckEvery
}

func (m *DVRManager) diskEveryBytes() int64 {
	if m.DiskCheckBytes > 0 {
		return m.DiskCheckBytes
	}
	return defaultDVRDiskRecheckBytes
}

func (m *DVRManager) hlsRetryWait() time.Duration {
	if m.HLSRetryWait > 0 {
		return m.HLSRetryWait
	}
	return defaultDVRHLSRetryWait
}

// ensureLoadedLocked reads persisted recording history once. Caller must hold m.mu.
func (m *DVRManager) ensureLoadedLocked() {
	if m.loaded {
		return
	}
	m.loaded = true
	if m.stateFile == "" {
		return
	}
	raw, err := os.ReadFile(m.stateFile)
	if err != nil || len(raw) == 0 {
		return
	}
	var saved []DVRRecording
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	nowStr := nowStamp(m.now())
	dirty := false
	for i := range saved {
		if saved[i].Status == DVRStatusRecording {
			saved[i].Status = DVRStatusStopped
			saved[i].StopReason = "server_restarted"
			if saved[i].EndedAt == "" {
				saved[i].EndedAt = nowStr
			}
			dirty = true
		}
	}
	if len(saved) > maxDVRFinishedHistory {
		saved = saved[:maxDVRFinishedHistory]
		dirty = true
	}
	m.history = saved
	if dirty {
		m.saveStateLocked()
	}
}

// saveStateLocked persists active and recent recordings atomically. Caller must hold m.mu.
func (m *DVRManager) saveStateLocked() {
	if m.stateFile == "" {
		return
	}
	dir := filepath.Dir(m.stateFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	all := make([]DVRRecording, 0, len(m.active)+len(m.history))
	for _, j := range m.active {
		cp := j.rec
		cp.BytesWritten = j.bytesWritten.Load()
		all = append(all, cp)
	}
	all = append(all, m.history...)
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return
	}
	tmp := m.stateFile + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, m.stateFile)
}

// SanitizeDVRComponent turns an arbitrary channel or EPG program string into a safe filename segment
// that cannot traverse folders, create hidden or device files, or mimic CLI flags.
func SanitizeDVRComponent(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if r == 0 || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte(' ')
		default:
			if unicode.IsSpace(r) {
				b.WriteByte(' ')
			} else {
				b.WriteRune(r)
			}
		}
	}
	fields := strings.Fields(b.String())
	clean := strings.Join(fields, " ")
	clean = strings.Trim(clean, " .-")
	runes := []rune(clean)
	if len(runes) > 80 {
		clean = strings.Trim(string(runes[:80]), " .-")
	}
	// Most filesystems limit a name to 255 bytes, and two of these share one file name.
	if len(clean) > maxDVRComponentBytes {
		cut := maxDVRComponentBytes
		for cut > 0 && !utf8.RuneStart(clean[cut]) {
			cut--
		}
		clean = strings.Trim(clean[:cut], " .-")
	}
	if clean == "" || isReservedDeviceSegment(clean) || strings.EqualFold(clean, library.TrashDirName) {
		return fallback
	}
	return clean
}

func isReservedDeviceSegment(seg string) bool {
	base := strings.ToUpper(strings.TrimRight(seg, ". "))
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return true
	}
	return false
}

// ClampDVRDuration resolves the recording duration:
//   - requestedMin < 0 clamps to 1m
//   - requestedMin > 0 clamps to [1m, 240m]
//   - requestedMin == 0 uses onNow.End + 5m padding (clamped [1m, 240m]), or 60m when no EPG end is future.
func ClampDVRDuration(requestedMin int, onNow *Program, now time.Time) (time.Duration, int) {
	if requestedMin != 0 {
		m := requestedMin
		if m < MinDVRDurationMinutes {
			m = MinDVRDurationMinutes
		}
		if m > MaxDVRDurationMinutes {
			m = MaxDVRDurationMinutes
		}
		return time.Duration(m) * time.Minute, m
	}
	if onNow != nil && strings.TrimSpace(onNow.End) != "" {
		for _, layout := range []string{tsFormat, time.RFC3339Nano, time.RFC3339} {
			if endT, err := time.Parse(layout, strings.TrimSpace(onNow.End)); err == nil {
				rem := endT.UTC().Add(dvrEPGPadding).Sub(now.UTC())
				if rem > 0 {
					mins := int((rem + time.Minute - 1) / time.Minute)
					if mins < MinDVRDurationMinutes {
						mins = MinDVRDurationMinutes
					}
					if mins > MaxDVRDurationMinutes {
						mins = MaxDVRDurationMinutes
					}
					return time.Duration(mins) * time.Minute, mins
				}
				break
			}
		}
	}
	return time.Duration(DefaultDVRDurationMinutes) * time.Minute, DefaultDVRDurationMinutes
}

func newRecordingID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "rec-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "rec-" + hex.EncodeToString(b[:])
}

// prepareRecordingFile verifies the target folder with library.ResolveIn, refuses symlinks and
// .vibarr-trash, checks the free-space floor, and atomically creates a unique .ts file.
func (m *DVRManager) prepareRecordingFile(mediaRoot, chName, progTitle string, started time.Time) (*os.File, string, string, string, error) {
	rootClean := strings.TrimSpace(mediaRoot)
	if rootClean == "" {
		return nil, "", "", "", inputErr("media library folder is not configured")
	}
	for _, seg := range strings.Split(filepath.ToSlash(rootClean), "/") {
		if strings.EqualFold(seg, library.TrashDirName) {
			return nil, "", "", "", inputErr("recordings cannot be stored inside %s", library.TrashDirName)
		}
	}
	rootInfo, err := os.Lstat(rootClean)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("media library folder is not reachable: %w", err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, "", "", "", inputErr("media library folder must be a real directory, not a symlink")
	}

	recDirFull, err := library.ResolveIn(rootClean, DVRFolderName)
	if err != nil {
		return nil, "", "", "", err
	}
	if lfi, lerr := os.Lstat(recDirFull); lerr == nil {
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
			return nil, "", "", "", inputErr("recordings folder is a symlink or not a directory")
		}
	} else if errors.Is(lerr, os.ErrNotExist) {
		if mkErr := os.MkdirAll(recDirFull, 0o755); mkErr != nil {
			return nil, "", "", "", fmt.Errorf("could not create %s folder: %w", DVRFolderName, mkErr)
		}
		lfi2, lerr2 := os.Lstat(recDirFull)
		if lerr2 != nil || lfi2.Mode()&os.ModeSymlink != 0 || !lfi2.IsDir() {
			return nil, "", "", "", inputErr("recordings folder verification failed")
		}
	} else {
		return nil, "", "", "", lerr
	}

	// Re-verify after directory creation.
	if _, err := library.ResolveIn(rootClean, DVRFolderName); err != nil {
		return nil, "", "", "", err
	}

	free, ferr := m.freeBytes(recDirFull)
	if ferr != nil {
		return nil, "", "", "", fmt.Errorf("could not check free disk space: %w", ferr)
	}
	if free < m.minFreeBytes() {
		return nil, "", "", "", ErrDVRInsufficientSpace
	}

	safeChan := SanitizeDVRComponent(chName, "Channel")
	safeProg := SanitizeDVRComponent(progTitle, "Live Broadcast")
	stamp := started.UTC().Format("2006-01-02 1504")
	stem := safeChan + " - " + safeProg + " - " + stamp

	for attempt := 1; attempt <= 99; attempt++ {
		filename := stem + ".ts"
		if attempt > 1 {
			filename = fmt.Sprintf("%s (%d).ts", stem, attempt)
		}
		relPath := DVRFolderName + "/" + filename
		fullPath, rerr := library.ResolveIn(rootClean, relPath)
		if rerr != nil {
			return nil, "", "", "", rerr
		}
		if _, lerr := os.Lstat(fullPath); lerr == nil {
			continue
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return nil, "", "", "", lerr
		}
		f, oerr := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(oerr, os.ErrExist) {
			continue
		}
		if oerr != nil {
			return nil, "", "", "", oerr
		}
		fInfo, err1 := f.Stat()
		lInfo, err2 := os.Lstat(fullPath)
		if err1 != nil || err2 != nil || lInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(fInfo, lInfo) {
			_ = f.Close()
			_ = os.Remove(fullPath)
			return nil, "", "", "", inputErr("refusing symlinked recording target")
		}
		return f, filename, relPath, fullPath, nil
	}
	return nil, "", "", "", errors.New("too many recordings created in the same minute")
}

// Start launches a detached background recording for an enabled Live TV channel.
// Neither the upstream URL nor raw EPG strings are ever passed in ffmpeg's command-line arguments.
func (m *DVRManager) Start(ctx context.Context, in DVRStartInput) (DVRRecording, error) {
	if m == nil || m.svc == nil {
		return DVRRecording{}, errors.New("dvr service unavailable")
	}
	if in.ChannelID <= 0 {
		return DVRRecording{}, inputErr("channel_id is required")
	}
	ff := strings.TrimSpace(m.svc.FFmpegPath())
	if ff == "" {
		return DVRRecording{}, ErrDVRFFmpegMissing
	}
	target, err := m.svc.GetChannelForStream(ctx, in.ChannelID, in.KidsOnly)
	if err != nil {
		return DVRRecording{}, err
	}
	ch, err := m.svc.GetChannel(ctx, in.ChannelID, ChannelFilter{KidsOnly: in.KidsOnly})
	if err != nil {
		return DVRRecording{}, err
	}
	if in.AuthCheck != nil && !in.AuthCheck() {
		return DVRRecording{}, inputErr("playback access denied")
	}
	if err := checkStreamHostAllowed(ctx, target.URL); err != nil {
		slog.Warn("iptv dvr blocked target host", "url", RedactURL(target.URL), "err", err)
		return DVRRecording{}, &SyncError{Msg: "upstream stream host is blocked by security policy"}
	}

	now := m.now()
	until := now.Add(6 * time.Hour)
	chList := []Channel{ch}
	if idx, lerr := m.svc.loadPrograms(ctx, now, until, chList, newChannelMatcher(chList), false); lerr == nil && idx != nil {
		ch.OnNow, ch.UpNext = pickNowNext(shiftedPrograms(idx.programsFor(ch), ch.guideShift, now, until), now)
	}

	progTitle := "Live Broadcast"
	if ch.OnNow != nil && strings.TrimSpace(ch.OnNow.Title) != "" {
		progTitle = strings.TrimSpace(ch.OnNow.Title)
	}
	dur, durMin := ClampDVRDuration(in.DurationMin, ch.OnNow, now)

	// Atomically reserve one of the household's concurrent DVR slots before opening files or processes.
	m.mu.Lock()
	m.ensureLoadedLocked()
	if m.closed {
		m.mu.Unlock()
		return DVRRecording{}, errors.New("server is shutting down")
	}
	if len(m.active) >= m.maxConcurrent() {
		m.mu.Unlock()
		return DVRRecording{}, ErrDVRLimitReached
	}
	recID := newRecordingID()
	job := &dvrJob{
		rec: DVRRecording{
			ID:            recID,
			UserID:        in.UserID,
			Username:      strings.TrimSpace(in.Username),
			ChannelID:     ch.ID,
			ChannelName:   ch.Name,
			ChannelNumber: ch.Number,
			ProgramTitle:  progTitle,
			KidSafe:       ch.KidSafe,
			Status:        DVRStatusRecording,
			DurationMin:   durMin,
			StartedAt:     nowStamp(now),
		},
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	m.active[recID] = job
	m.mu.Unlock()

	outFile, filename, relPath, fullPath, ferr := m.prepareRecordingFile(in.MediaRoot, ch.Name, progTitle, now)
	if ferr != nil {
		m.mu.Lock()
		delete(m.active, recID)
		m.mu.Unlock()
		close(job.doneCh)
		return DVRRecording{}, ferr
	}

	m.mu.Lock()
	job.rec.Filename = filename
	job.rec.RelPath = relPath
	job.rec.FilePath = fullPath
	snap := job.rec
	m.saveStateLocked()
	m.mu.Unlock()

	// Detach from the caller's HTTP request context so closing the browser never aborts the recording.
	detachedBase := context.WithoutCancel(context.Background())
	go m.runRecording(detachedBase, job, ff, target, outFile, fullPath, dur, in.AuthCheck)

	return snap, nil
}

// dvrFFmpegArgs returns static ffmpeg arguments with zero untrusted URLs, titles, or paths.
func dvrFFmpegArgs() []string {
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostats",
		"-protocol_whitelist", "pipe,crypto",
		"-i", "pipe:0",
		"-map", "0:v:0?", "-map", "0:a:0?",
		"-c", "copy",
		"-f", "mpegts",
		"pipe:1",
	}
}

func (m *DVRManager) runRecording(baseCtx context.Context, job *dvrJob, ff string, target StreamTarget, outFile *os.File, fullPath string, maxDur time.Duration, authCheck func() bool) {
	defer close(job.doneCh)

	recCtx, cancelRec := context.WithTimeout(baseCtx, maxDur)
	defer cancelRec()

	upstreamCtx, cancelUpstream := context.WithCancel(withStreamGuardForTarget(recCtx, target.URL, target.PublicOrigin))
	defer cancelUpstream()

	procCtx, cancelProc := context.WithCancel(baseCtx)
	defer cancelProc()

	cmd := exec.CommandContext(procCtx, ff, dvrFFmpegArgs()...)
	procutil.Configure(cmd)
	stderr := &limitedBuffer{max: 4096}
	cmd.Stderr = stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = outFile.Close()
		_ = os.Remove(fullPath)
		m.finishJob(job, DVRStatusFailed, "pipe_error")
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = outFile.Close()
		_ = os.Remove(fullPath)
		m.finishJob(job, DVRStatusFailed, "pipe_error")
		return
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = outFile.Close()
		_ = os.Remove(fullPath)
		m.finishJob(job, DVRStatusFailed, "ffmpeg_start_failed")
		return
	}

	// Copy muxed MPEG-TS output from ffmpeg stdout to the verified file handle, counting bytes live.
	writerDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 64*1024)
		var writeErr error
		var sinceDiskCheck int64
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 && writeErr == nil {
				wn, werr := outFile.Write(buf[:n])
				if wn > 0 {
					job.bytesWritten.Add(int64(wn))
					sinceDiskCheck += int64(wn)
				}
				if sinceDiskCheck >= m.diskEveryBytes() {
					sinceDiskCheck = 0
					if m.belowRecordingFloor(filepath.Dir(fullPath)) {
						job.requestStop("low_disk_space")
					}
				}
				if werr != nil {
					// Keep draining so ffmpeg can exit, but end the recording now.
					writeErr = werr
					job.requestStop("disk_write_error")
				}
			}
			if rerr != nil {
				writerDone <- writeErr
				return
			}
		}
	}()

	// Pump upstream bytes through Go's SSRF-guarded streamClient into ffmpeg stdin.
	pumpErrCh := make(chan error, 1)
	go func() {
		err := m.pumpUpstreamToPipe(upstreamCtx, target, stdin)
		_ = stdin.Close()
		pumpErrCh <- err
	}()

	// Periodic 15s authorization/policy re-check and 60s free-space check.
	recDir := filepath.Dir(fullPath)
	authTick := time.NewTicker(m.authEvery())
	defer authTick.Stop()
	diskTick := time.NewTicker(m.diskEvery())
	defer diskTick.Stop()

	var pumpErr error
	pumpFinished := false
loop:
	for {
		select {
		case <-job.stopCh:
			cancelUpstream()
			break loop
		case <-recCtx.Done():
			job.requestStop("duration_completed")
			cancelUpstream()
			break loop
		case err := <-pumpErrCh:
			pumpErr = err
			pumpFinished = true
			if recCtx.Err() != nil {
				// The time ran out and that is what ended the stream.
				job.requestStop("duration_completed")
			}
			break loop
		case <-authTick.C:
			if authCheck != nil && !authCheck() {
				job.requestStop("access_revoked")
				cancelUpstream()
				break loop
			}
		case <-diskTick.C:
			if m.belowRecordingFloor(recDir) {
				job.requestStop("low_disk_space")
				cancelUpstream()
				break loop
			}
		}
	}

	// Wait briefly for upstream pump to unwind and close stdin so ffmpeg flushes its container cleanly.
	if !pumpFinished {
		select {
		case pumpErr = <-pumpErrCh:
		case <-time.After(2 * time.Second):
		}
	}

	// Let the copy drain ffmpeg's last output before reaping it: Wait closes the pipe.
	var writeErr error
	writerFinished := false
	select {
	case writeErr = <-writerDone:
		writerFinished = true
	case <-time.After(2 * time.Second):
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
		}
		select {
		case writeErr = <-writerDone:
			writerFinished = true
		case <-time.After(2 * time.Second):
			cancelProc()
		}
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case <-waitCh:
	case <-time.After(2 * time.Second):
		cancelProc()
		<-waitCh
	}
	if !writerFinished {
		writeErr = <-writerDone
	}
	_ = outFile.Sync()
	_ = outFile.Close()

	written := job.bytesWritten.Load()
	reason := job.reason()

	if msg := strings.TrimSpace(stderr.String()); msg != "" && reason == "" && written == 0 {
		slog.Warn("iptv dvr ffmpeg error", "recording_id", job.rec.ID, "detail", redactToolOutput(msg, target.URL))
	}

	finalStatus := DVRStatusCompleted
	switch {
	case writeErr != nil:
		finalStatus = DVRStatusFailed
		if reason == "" {
			reason = "disk_write_error"
		}
	case written == 0 && (pumpErr != nil || reason == ""):
		finalStatus = DVRStatusFailed
		if reason == "" {
			reason = "upstream_error"
		}
		_ = os.Remove(fullPath)
	case reason == "" && pumpErr != nil:
		// The provider dropped the stream early; the partial file is kept.
		slog.Warn("iptv dvr recording ended early", "recording_id", job.rec.ID, "err", redactToolOutput(pumpErr.Error(), target.URL))
		finalStatus = DVRStatusStopped
		reason = "upstream_error"
	case reason == "user_stopped" || reason == "access_revoked" || reason == "low_disk_space" || reason == "server_shutdown":
		finalStatus = DVRStatusStopped
	case reason == "duration_completed" || reason == "":
		finalStatus = DVRStatusCompleted
	}

	m.finishJob(job, finalStatus, reason)
}

func (m *DVRManager) finishJob(job *dvrJob, status, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.active, job.rec.ID)
	job.rec.Status = status
	job.rec.StopReason = reason
	job.rec.BytesWritten = job.bytesWritten.Load()
	job.rec.EndedAt = nowStamp(m.now())
	m.history = append([]DVRRecording{job.rec}, m.history...)
	if len(m.history) > maxDVRFinishedHistory {
		m.history = m.history[:maxDVRFinishedHistory]
	}
	m.saveStateLocked()
}

// pumpUpstreamToPipe opens target.URL with s.streamClient and streams media bytes into dst.
// Supports both continuous MPEG-TS/MP4 live streams and HLS (.m3u8) live playlists in Go
// without ever passing upstream URLs to external processes.
func (m *DVRManager) pumpUpstreamToPipe(ctx context.Context, target StreamTarget, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		return err
	}
	if err := checkStreamTarget(ctx, req.URL); err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := m.svc.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("upstream HTTP %d", resp.StatusCode)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	ext := urlExt(resp.Request.URL.String())
	streamCtx, cancelStall := context.WithCancel(ctx)
	defer cancelStall()
	sr := newStallReader(resp.Body, m.svc.stallLimit(), cancelStall)
	defer sr.stop()
	br := bufio.NewReaderSize(sr, 16*1024)

	isHLS := ext == ".m3u8" || ext == ".m3u" || strings.Contains(ct, "mpegurl")
	if !isHLS {
		if peek, _ := br.Peek(64); len(peek) > 0 {
			trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))
			if bytes.HasPrefix(bytes.ToUpper(trimmed), []byte("#EXTM3U")) {
				isHLS = true
			}
		}
	}
	if isHLS {
		plBody, rerr := io.ReadAll(newCapReader(br, maxHLSPlaylistBytes))
		_ = resp.Body.Close()
		if rerr != nil {
			return rerr
		}
		return m.pumpHLSPlaylist(streamCtx, resp.Request.URL, plBody, dst)
	}
	if !relayableType(ct) {
		if head, _ := br.Peek(512); looksLikeText(head) {
			return errors.New("upstream did not return a media stream")
		}
	}
	if _, err = io.Copy(dst, br); err != nil {
		return err
	}
	// A live channel has no end of its own.
	return errDVRStreamEnded
}

func (m *DVRManager) pumpHLSPlaylist(ctx context.Context, playlistURL *url.URL, initialBody []byte, dst io.Writer) error {
	curURL := playlistURL
	body := initialBody
	seenSegs := map[string]bool{}
	var seenOrder []string

	for round := 0; ; round++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if round > 0 {
			b, finalURL, err := m.fetchHLSPlaylistRetry(ctx, curURL.String())
			if err != nil {
				return err
			}
			body = b
			curURL = finalURL
		}

		variant, segs, targetDur, endList, err := parseSimpleHLS(body, curURL)
		if err != nil {
			return err
		}
		if variant != nil {
			curURL = variant
			round = 0
			b, finalURL, err := m.fetchHLSPlaylistRetry(ctx, curURL.String())
			if err != nil {
				return err
			}
			body = b
			curURL = finalURL
			if _, segs, targetDur, endList, err = parseSimpleHLS(body, curURL); err != nil {
				return err
			}
		}

		// Remember at least two playlists' worth of segments, or a long playlist is recorded over and over.
		keep := 256
		if 2*len(segs) > keep {
			keep = 2 * len(segs)
		}
		fetchedAny := false
		for _, segURL := range segs {
			key := segURL.String()
			if seenSegs[key] {
				continue
			}
			seenSegs[key] = true
			seenOrder = append(seenOrder, key)
			for len(seenOrder) > keep {
				delete(seenSegs, seenOrder[0])
				seenOrder = seenOrder[1:]
			}
			out := &dvrPipeWriter{w: dst}
			if err := m.retryHLS(ctx, func() error { return m.fetchHLSSegmentTo(ctx, segURL, out) }); err != nil {
				return err
			}
			fetchedAny = true
		}
		if endList {
			return nil
		}
		wait := targetDur / 2
		if !fetchedAny {
			wait = targetDur
		}
		if wait < 500*time.Millisecond {
			wait = time.Second
		}
		if wait > 10*time.Second {
			wait = 10 * time.Second
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// retryHLS runs fetch until it works, the recording ends, or dvrHLSTries is used up.
func (m *DVRManager) retryHLS(ctx context.Context, fetch func() error) error {
	wait := m.hlsRetryWait()
	for try := 1; ; try++ {
		err := fetch()
		if err == nil || try >= dvrHLSTries || errors.Is(err, errDVRPipeClosed) {
			return err
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		wait *= 2
	}
}

func (m *DVRManager) fetchHLSPlaylistRetry(ctx context.Context, rawURL string) (body []byte, finalURL *url.URL, err error) {
	err = m.retryHLS(ctx, func() error {
		var ferr error
		body, finalURL, ferr = m.fetchHLSPlaylistBytes(ctx, rawURL)
		return ferr
	})
	return body, finalURL, err
}

// dvrPipeWriter counts what reached ffmpeg and marks its write errors, which a new request cannot fix.
type dvrPipeWriter struct {
	w io.Writer
	n int64
}

func (p *dvrPipeWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.n += int64(n)
	if err != nil {
		err = fmt.Errorf("%w: %w", errDVRPipeClosed, err)
	}
	return n, err
}

func (m *DVRManager) fetchHLSPlaylistBytes(ctx context.Context, rawURL string) ([]byte, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := checkStreamTarget(ctx, req.URL); err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := m.svc.streamClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, fmt.Errorf("playlist HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(newCapReader(resp.Body, maxHLSPlaylistBytes))
	return b, resp.Request.URL, err
}

// fetchHLSSegmentTo writes one segment to dst, leaving out the part an earlier try already wrote.
func (m *DVRManager) fetchHLSSegmentTo(ctx context.Context, segURL *url.URL, dst *dvrPipeWriter) error {
	if err := checkScheme(segURL); err != nil {
		return err
	}
	if err := checkStreamTarget(ctx, segURL); err != nil {
		return err
	}
	segCtx, cancelStall := context.WithCancel(ctx)
	defer cancelStall()
	req, err := http.NewRequestWithContext(segCtx, http.MethodGet, segURL.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := m.svc.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("segment HTTP %d", resp.StatusCode)
	}
	sr := newStallReader(resp.Body, m.svc.stallLimit(), cancelStall)
	defer sr.stop()
	if _, err = io.CopyN(io.Discard, sr, dst.n); err != nil {
		return err
	}
	_, err = io.Copy(dst, sr)
	return err
}

func parseSimpleHLS(body []byte, base *url.URL) (variant *url.URL, segments []*url.URL, targetDur time.Duration, endList bool, err error) {
	targetDur = 2 * time.Second
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), maxHLSPlaylistBytes)
	wantVariant := false
	resolved := 0 // bytes of the completed addresses, which can far exceed the playlist itself
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "#EXT-X-STREAM-INF:"):
			wantVariant = true
		case strings.HasPrefix(up, "#EXT-X-TARGETDURATION:"):
			if sec, err := strconv.ParseFloat(strings.TrimSpace(line[len("#EXT-X-TARGETDURATION:"):]), 64); err == nil && sec > 0 {
				targetDur = time.Duration(sec * float64(time.Second))
			}
		case up == "#EXT-X-ENDLIST":
			endList = true
		case strings.HasPrefix(line, "#"):
			continue
		default:
			u, err := base.Parse(line)
			if err != nil || checkScheme(u) != nil {
				wantVariant = false
				continue
			}
			if wantVariant {
				if variant == nil {
					variant = u
				}
				wantVariant = false
				continue
			}
			if resolved += len(u.Path) + len(u.RawPath) + len(u.RawQuery); resolved > maxRewrittenHLSPlaylistBytes {
				return nil, nil, targetDur, false, errors.New("HLS playlist is too large")
			}
			segments = append(segments, u)
		}
	}
	return variant, segments, targetDur, endList, nil
}

// Get returns a single recording by ID.
func (m *DVRManager) Get(id string) (DVRRecording, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	if j, ok := m.active[id]; ok {
		cp := j.rec
		cp.BytesWritten = j.bytesWritten.Load()
		return cp, true
	}
	for _, r := range m.history {
		if r.ID == id {
			return r, true
		}
	}
	return DVRRecording{}, false
}

// List returns active recordings first (newest first), followed by recent completed/stopped recordings.
func (m *DVRManager) List() []DVRRecording {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	act := make([]DVRRecording, 0, len(m.active))
	for _, j := range m.active {
		cp := j.rec
		cp.BytesWritten = j.bytesWritten.Load()
		act = append(act, cp)
	}
	sort.Slice(act, func(i, j int) bool {
		if act[i].StartedAt != act[j].StartedAt {
			return act[i].StartedAt > act[j].StartedAt
		}
		return act[i].ID > act[j].ID
	})
	out := make([]DVRRecording, 0, len(act)+len(m.history))
	out = append(out, act...)
	out = append(out, m.history...)
	return out
}

// Stop gracefully finalizes an active recording and waits (up to ctx) for its file trailer to flush.
func (m *DVRManager) Stop(ctx context.Context, id string) (DVRRecording, error) {
	m.mu.Lock()
	m.ensureLoadedLocked()
	job, ok := m.active[id]
	if !ok {
		for _, r := range m.history {
			if r.ID == id {
				m.mu.Unlock()
				return r, ErrDVRAlreadyStopped
			}
		}
		m.mu.Unlock()
		return DVRRecording{}, ErrNotFound
	}
	m.mu.Unlock()

	job.requestStop("user_stopped")
	select {
	case <-job.doneCh:
	case <-ctx.Done():
	}
	rec, _ := m.Get(id)
	return rec, nil
}

// Shutdown stops every active recording cleanly before server exit.
func (m *DVRManager) Shutdown() {
	m.mu.Lock()
	m.closed = true
	jobs := make([]*dvrJob, 0, len(m.active))
	for _, j := range m.active {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	for _, j := range jobs {
		j.requestStop("server_shutdown")
	}
	for _, j := range jobs {
		select {
		case <-j.doneCh:
		case <-time.After(6 * time.Second):
		}
	}
}
