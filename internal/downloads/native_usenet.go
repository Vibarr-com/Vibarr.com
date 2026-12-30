package downloads

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/config"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/nntp"
	"github.com/vibarr/vibarr/internal/unpack"
)

// ClientKindVibarrUsenet identifies Vibarr's built-in pure-Go NNTP Usenet downloader.
const ClientKindVibarrUsenet = "vibarr_usenet"

const (
	maxNativeCompletedKeep = 200
	nativeUnpackTimeout    = 20 * time.Minute // an unpack tool showing no progress this long is stopped
	maxNestedUnpackDepth   = 3
	nativeStateDirName     = ".vibarr-usenet"
)

type nativeJobState string

const (
	nativeStateQueued      nativeJobState = "queued"
	nativeStateDownloading nativeJobState = "downloading"
	nativeStatePaused      nativeJobState = "paused"
	nativeStateUnpacking   nativeJobState = "unpacking"
	nativeStateCompleted   nativeJobState = "completed"
	nativeStateFailed      nativeJobState = "failed"
)

type nativeUsenetJob struct {
	mu sync.Mutex

	ExternalID  string
	ClientID    int64
	ClientName  string
	Title       string
	Category    string
	Password    string
	Priority    string // force | high | normal | low
	PriorityNum int
	AddedAt     int64
	// AddedSeq orders jobs added within the same second (nanoseconds, strictly increasing).
	AddedSeq int64
	// QueuePos is the job's place in the queue once the user has moved a job; 0 until then.
	QueuePos     int
	OutputDir    string
	NZB          *nntp.NZB
	DoneSegments map[string]bool // messageID -> already written
	// MissingSegments holds articles no provider could deliver; they are not asked for again.
	MissingSegments map[string]bool
	// FileNames maps an NZB file name to the real name found in its yEnc header.
	FileNames map[string]string
	// FileSizes maps an NZB file name to its size once the file is complete and renamed.
	FileSizes map[string]int64
	// FinalNames maps an NZB file name to the name the completed file has in Staging.
	FinalNames map[string]string
	// DamagedFiles holds completed files with missing or misplaced parts.
	DamagedFiles map[string]bool
	// SegRecords remembers where each finished segment of a not-yet-complete file was written.
	SegRecords map[string]segRecord
	// Unpacking is set once every file is downloaded and verified.
	Unpacking bool

	State           nativeJobState
	Paused          bool
	TotalBytes      int64
	DownloadedBytes int64
	// SettledBytes counts the NZB-declared size of every finished or missing segment, so
	// progress reaches 100% (DownloadedBytes counts decoded bytes, which are a few percent smaller).
	SettledBytes    int64
	TotalSegments   int
	DoneSegCount    int
	MissingSegCount int
	SpeedKBps       float64
	FailReason      string
	PauseReason     string
	// Notice is a short plain-English remark shown next to a running job.
	Notice string

	cancelRun  context.CancelFunc
	removed    bool
	localFault bool
	// purgeFiles is set when the job was removed together with its files.
	purgeFiles bool
	// autoResumeAt is set when Vibarr paused the job for a provider problem it will retry on its own.
	autoResumeAt       time.Time
	autoRetries        int
	propagationRetried bool
}

func priorityToNum(p string) (string, int) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "force":
		return "force", 4
	case "high":
		return "high", 3
	case "low":
		return "low", 1
	default:
		return "normal", 2
	}
}

// nativeUsenetEngine runs Vibarr's built-in pure-Go NNTP Usenet download queue.
type nativeUsenetEngine struct {
	svc *Service

	mu           sync.Mutex
	globalPaused bool
	limitBps     atomic.Int64
	stagingDir   string // optional override for tests
	allowLocal   bool   // allows loopback NNTP servers in tests
	freeBytesFn  func(string) (uint64, error)
	lastAddedSeq int64
	// diskBrakeCheckedAt is when brake-paused jobs were last checked for room.
	diskBrakeCheckedAt time.Time
	// diskBrakeStrikes counts automatic resumes after a full drive that have not written an
	// article yet; each one doubles the wait before the next.
	diskBrakeStrikes atomic.Int32

	queue     []*nativeUsenetJob // ordered active/queued/paused/unpacking jobs
	completed []*CompletedDownload
	// newerJobs holds jobs saved by a newer build: never loaded, and never swept.
	newerJobs map[string]bool
	// reloaded holds saved jobs the queue was read again for.
	reloaded map[string]bool
	// onFinished, when set, is called after a job finishes or fails.
	onFinished     func()
	running        bool
	restored       bool
	restoring      bool
	wakeCh         chan struct{}
	stopCh         chan struct{}
	stopped        bool
	activeHooks    int
	hookWG         sync.WaitGroup
	persistJobHook func(ctx context.Context, job *nativeUsenetJob, nzbBytes []byte) error

	// Simple token bucket for speed limiting.
	rateMu     sync.Mutex
	rateTokens float64
	rateLast   time.Time

	tuning    nativeTuning
	lastSweep time.Time
	persistMu sync.Mutex // serializes every write below the state folder
	// lastStateDir is the state folder in use; guarded by persistMu.
	lastStateDir string
	loopDone     chan struct{}

	// Engine-wide backoff shared across all queued jobs during a provider outage.
	providerBackoffUntil time.Time
	providerBackoffStep  int
	providerOutageActive atomic.Bool

	providerStats providerStats
}

func (e *nativeUsenetEngine) resetProviderBackoff() {
	e.mu.Lock()
	e.providerBackoffUntil = time.Time{}
	e.providerBackoffStep = 0
	e.mu.Unlock()
	e.providerOutageActive.Store(false)
}

func newNativeUsenetEngine(svc *Service) *nativeUsenetEngine {
	return &nativeUsenetEngine{
		svc:      svc,
		wakeCh:   make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		rateLast: time.Now(),
		tuning:   defaultNativeTuning(),
	}
}

func (e *nativeUsenetEngine) SetStagingDir(dir string) {
	e.mu.Lock()
	e.stagingDir = strings.TrimSpace(dir)
	e.restored = false
	e.mu.Unlock()
}

// stateDir returns the folder that holds the saved queue. When the Staging folder was changed in
// Settings the saved files move along, so a restart still finds every job. The caller must not
// hold persistMu.
func (e *nativeUsenetEngine) stateDir(ctx context.Context) string {
	staging, known := e.lookupStagingDir(ctx)
	dir := filepath.Join(staging, nativeStateDirName)
	e.persistMu.Lock()
	defer e.persistMu.Unlock()
	prev := e.lastStateDir
	if !known {
		if prev != "" {
			return prev
		}
		return dir
	}
	if prev != "" && prev != dir {
		if err := moveStateFiles(prev, dir); err != nil {
			slog.Warn("the saved usenet queue could not follow the new staging folder and stays in the old one",
				"from", prev, "to", dir, "err", err)
			return prev
		}
	}
	e.lastStateDir = dir
	return dir
}

// moveStateFiles moves the saved queue to another folder, which may be on another drive. The old
// files are removed only after every one of them has been copied. What cannot be read is left
// behind, so a dead old drive never keeps the downloader from using the new folder.
func moveStateFiles(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("the saved usenet queue in the old staging folder cannot be read", "from", from, "err", err)
		}
		return nil
	}
	// Both paths can lead to the same folder, for example through a link. Its files stay as they are.
	if a, aerr := os.Stat(from); aerr == nil {
		if b, berr := os.Stat(to); berr == nil && os.SameFile(a, b) {
			return nil
		}
	}
	var copied []string
	for _, ent := range entries {
		if !ent.Type().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(from, ent.Name()))
		if err != nil {
			slog.Warn("a saved usenet queue file in the old staging folder cannot be read", "file", ent.Name(), "err", err)
			continue
		}
		if err = os.MkdirAll(to, 0o700); err == nil {
			err = writeFileAtomic(filepath.Join(to, ent.Name()), raw)
		}
		if err != nil {
			for _, name := range copied {
				_ = os.Remove(filepath.Join(to, name))
			}
			return err
		}
		copied = append(copied, ent.Name())
	}
	for _, name := range copied {
		_ = os.Remove(filepath.Join(from, name))
	}
	_ = os.Remove(from) // only succeeds when empty
	return nil
}

func (e *nativeUsenetEngine) deletePersistedJob(ctx context.Context, extID string) {
	sdir := e.stateDir(ctx)
	e.persistMu.Lock()
	defer e.persistMu.Unlock()
	_ = os.Remove(filepath.Join(sdir, extID+".json"))
	_ = os.Remove(filepath.Join(sdir, extID+".nzb"))
}

// Restore loads any unfinished persisted native Usenet jobs from Staging/.vibarr-usenet once. When
// that folder cannot be read, for example because its drive is not mounted yet, the next call tries again.
func (e *nativeUsenetEngine) Restore(ctx context.Context) {
	e.mu.Lock()
	if e.restored || e.restoring || e.stopped {
		e.mu.Unlock()
		return
	}
	e.restoring = true
	existing := e.knownJobIDsLocked()
	e.mu.Unlock()

	sdir := e.stateDir(ctx)
	entries, err := os.ReadDir(sdir)
	if err != nil {
		e.mu.Lock()
		e.restoring = false
		e.mu.Unlock()
		return
	}
	e.restoreEngineSettings(ctx)
	finished := e.restoreOutcomes(sdir, entries)
	var loaded []*nativeUsenetJob
	newer := map[string]bool{}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasSuffix(ent.Name(), nativeOutcomeSuffix) {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(sdir, ent.Name()))
		if rerr != nil {
			continue
		}
		var snap persistedNativeJob
		if json.Unmarshal(raw, &snap) != nil || !reVibarrNzbID.MatchString(snap.ExternalID) || finished[snap.ExternalID] {
			continue
		}
		if snap.Version > nativeJobStateVersion {
			slog.Warn("usenet download was saved by a newer Vibarr and is left untouched; update Vibarr to resume it",
				"id", snap.ExternalID, "saved_version", snap.Version, "supported_version", nativeJobStateVersion)
			newer[snap.ExternalID] = true
			continue
		}
		nzbRaw, nerr := os.ReadFile(filepath.Join(sdir, snap.ExternalID+".nzb"))
		if nerr != nil {
			continue
		}
		parsed, perr := nntp.ParseNZB(nzbRaw)
		if perr != nil {
			continue
		}
		prio, prioNum := priorityToNum(snap.Priority)
		doneMap := make(map[string]bool, parsed.TotalSegments)
		for _, mid := range snap.DoneSegments {
			doneMap[mid] = true
		}
		applySegmentBits(parsed, snap.DoneBits, doneMap)
		missingMap := map[string]bool{}
		applySegmentBits(parsed, snap.MissingBits, missingMap)
		// A job Vibarr paused for a provider problem is simply tried again after a restart.
		paused := snap.Paused && !snap.AutoResume
		state := nativeStateQueued
		pauseReason := ""
		if paused {
			state = nativeStatePaused
			pauseReason = snap.PauseReason
		}
		pw := snap.Password
		if pw != "" && e.svc != nil && e.svc.db != nil {
			pw = e.svc.db.MustDecryptSecret("usenet.archive_password", pw)
		}
		if pw == "" {
			pw = parsed.Password
		}
		loaded = append(loaded, &nativeUsenetJob{
			ExternalID:         snap.ExternalID,
			ClientID:           snap.ClientID,
			ClientName:         snap.ClientName,
			Title:              snap.Title,
			Category:           snap.Category,
			Password:           pw,
			Priority:           prio,
			PriorityNum:        prioNum,
			AddedAt:            snap.AddedAt,
			AddedSeq:           snap.AddedSeq,
			QueuePos:           snap.QueuePos,
			OutputDir:          snap.OutputDir,
			NZB:                parsed,
			DoneSegments:       doneMap,
			MissingSegments:    missingMap,
			FileNames:          nonNilMap(snap.FileNames),
			FinalNames:         nonNilMap(snap.FinalNames),
			FileSizes:          nonNilMap(snap.FileSizes),
			DamagedFiles:       stringSet(snap.DamagedFiles),
			SegRecords:         decodeSegTable(parsed, snap.SegTable),
			Unpacking:          snap.Unpacking,
			State:              state,
			Paused:             paused,
			PauseReason:        pauseReason,
			TotalBytes:         parsed.TotalBytes,
			DownloadedBytes:    snap.DownloadedBytes,
			SettledBytes:       settledBytes(parsed, doneMap, missingMap),
			TotalSegments:      parsed.TotalSegments,
			DoneSegCount:       len(doneMap) + len(missingMap),
			MissingSegCount:    len(missingMap),
			propagationRetried: snap.PropagationRetried,
		})
	}
	if len(loaded) == 0 {
		e.mu.Lock()
		e.newerJobs = newer
		e.restored = true
		e.restoring = false
		e.mu.Unlock()
		e.sweep(ctx)
		return
	}
	sort.SliceStable(loaded, func(i, j int) bool {
		a, b := loaded[i], loaded[j]
		if (a.QueuePos > 0) != (b.QueuePos > 0) {
			return a.QueuePos > 0
		}
		if a.QueuePos != b.QueuePos {
			return a.QueuePos < b.QueuePos
		}
		if a.AddedAt != b.AddedAt {
			return a.AddedAt < b.AddedAt
		}
		return a.AddedSeq < b.AddedSeq
	})

	e.mu.Lock()
	e.newerJobs = newer
	for id := range e.knownJobIDsLocked() {
		existing[id] = true
	}
	added := false
	for _, j := range loaded {
		if existing[j.ExternalID] {
			continue
		}
		if e.globalPaused {
			j.Paused = true
			j.State = nativeStatePaused
		}
		e.queue = append(e.queue, j)
		added = true
	}
	e.restored = true
	e.restoring = false
	if added {
		e.ensureLoopStartedLocked()
	}
	e.mu.Unlock()
	if added {
		e.signalWake()
	}
	e.sweep(ctx)
}

func (e *nativeUsenetEngine) SetAllowLoopbackForTest(allow bool) {
	e.mu.Lock()
	e.allowLocal = allow
	e.mu.Unlock()
}

func (e *nativeUsenetEngine) SetFreeBytesForTest(fn func(string) (uint64, error)) {
	e.mu.Lock()
	e.freeBytesFn = fn
	e.mu.Unlock()
}

func (e *nativeUsenetEngine) diskFloorGB(ctx context.Context) float64 {
	if e.svc != nil && e.svc.db != nil && e.svc.db.Main != nil {
		var raw string
		if e.svc.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'",
		).Scan(&raw) == nil {
			var gb float64
			if json.Unmarshal([]byte(raw), &gb) == nil && gb >= 0 {
				return gb
			}
		}
	}
	return 10
}

// diskBrakeRecheckEvery is how often jobs paused by the Low-Disk Safety Brake are checked for room.
var diskBrakeRecheckEvery = 30 * time.Second

// maxDiskBrakeBackoffSteps caps how often that wait doubles while resumed jobs keep running
// into a drive that reports room but refuses writes (16 minutes at the default pace).
const maxDiskBrakeBackoffSteps = 5

// checkDiskBrake enforces Vibarr's Low-Disk Safety Brake (disk_floor_gb) on Staging before
// downloading or unpacking.
func (e *nativeUsenetEngine) checkDiskBrake(ctx context.Context, targetDir string, phase string) (blocked bool, reason string) {
	floorGB := e.diskFloorGB(ctx)
	if floorGB <= 0 {
		return false, ""
	}
	e.mu.Lock()
	fn := e.freeBytesFn
	e.mu.Unlock()
	if fn == nil {
		fn = diagnostics.FreeBytes
	}
	freeB, err := fn(targetDir)
	if err != nil {
		return false, ""
	}
	floorBytes := uint64(floorGB * 1024 * 1024 * 1024)
	if freeB < floorBytes {
		freeGB := float64(freeB) / (1024 * 1024 * 1024)
		return true, fmt.Sprintf("Paused by Low-Disk Safety Brake before %s (%.1f GB free < %.0f GB floor). Free up space on the Staging drive or lower the Low-Disk Safety Brake in Settings > General; the download resumes on its own once there is room.", phase, freeGB, floorGB)
	}
	return false, ""
}

const diskBrakePrefix = "Paused by Low-Disk Safety Brake"

// resumeAfterDiskBrake puts jobs the Low-Disk Safety Brake paused back in the queue once the
// Staging drive has room again. It looks at most every diskBrakeRecheckEvery.
func (e *nativeUsenetEngine) resumeAfterDiskBrake(ctx context.Context) {
	e.mu.Lock()
	if e.globalPaused || e.stopped || time.Since(e.diskBrakeCheckedAt) < diskBrakeRecheckEvery<<min(e.diskBrakeStrikes.Load(), maxDiskBrakeBackoffSteps) {
		e.mu.Unlock()
		return
	}
	e.diskBrakeCheckedAt = time.Now()
	var waiting []*nativeUsenetJob
	for _, j := range e.queue {
		j.mu.Lock()
		if j.Paused && !j.removed && j.State == nativeStatePaused && strings.HasPrefix(j.PauseReason, diskBrakePrefix) {
			waiting = append(waiting, j)
		}
		j.mu.Unlock()
	}
	e.mu.Unlock()
	if len(waiting) == 0 {
		return
	}
	if blocked, _ := e.checkDiskBrake(ctx, waiting[0].OutputDir, "download"); blocked {
		return
	}
	e.mu.Lock()
	fn := e.freeBytesFn
	e.mu.Unlock()
	if fn == nil {
		fn = diagnostics.FreeBytes
	}
	// With the brake switched off a full drive still needs some room before trying again.
	if free, err := fn(waiting[0].OutputDir); err == nil && free < 1<<30 {
		return
	}
	for _, j := range waiting {
		j.mu.Lock()
		resume := j.Paused && !j.removed && j.State == nativeStatePaused && strings.HasPrefix(j.PauseReason, diskBrakePrefix)
		if resume {
			j.Paused = false
			j.State = nativeStateQueued
			j.PauseReason = ""
		}
		j.mu.Unlock()
		if resume {
			e.persistJob(ctx, j, nil)
		}
	}
	e.diskBrakeStrikes.Add(1)
	slog.Info("usenet downloads resumed after the Low-Disk Safety Brake", "jobs", len(waiting))
	e.signalWake()
}

func (e *nativeUsenetEngine) dialControl() func(network, address string, c syscall.RawConn) error {
	e.mu.Lock()
	allowLocal := e.allowLocal
	e.mu.Unlock()
	if allowLocal {
		return nil
	}
	return func(network, address string, c syscall.RawConn) error {
		return checkReleaseDialAddress(address)
	}
}

func (e *nativeUsenetEngine) resolveStagingDir(ctx context.Context) string {
	dir, _ := e.lookupStagingDir(ctx)
	return dir
}

// lookupStagingDir returns the Staging folder; known is false when the setting could not be read
// and the default folder is only a guess.
func (e *nativeUsenetEngine) lookupStagingDir(ctx context.Context) (dir string, known bool) {
	e.mu.Lock()
	override := e.stagingDir
	e.mu.Unlock()
	if override != "" {
		return override, true
	}
	if e.svc != nil && e.svc.db != nil && e.svc.db.Main != nil {
		var raw string
		err := e.svc.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'staging_dir'",
		).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return config.DefaultStagingDir(), false
		}
		if err == nil && json.Unmarshal([]byte(raw), &dir) == nil && strings.TrimSpace(dir) != "" {
			return strings.TrimSpace(dir), true
		}
	}
	return config.DefaultStagingDir(), true
}

func (e *nativeUsenetEngine) signalWake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *nativeUsenetEngine) ensureLoopStartedLocked() {
	if e.running || e.stopped {
		return
	}
	e.running = true
	stopCh := e.stopCh
	done := make(chan struct{})
	e.loopDone = done
	go func() {
		defer close(done)
		e.loop(stopCh)
	}()
}

// Submit queues an NZB payload for immediate native NNTP downloading directly into Staging.
func (e *nativeUsenetEngine) Submit(ctx context.Context, cred clientCreds, title string, nzbBytes []byte) (string, error) {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return "", errors.New("Vibarr Built-In Usenet is shutting down")
	}
	e.mu.Unlock()
	e.Restore(ctx)
	parsed, err := nntp.ParseNZB(nzbBytes)
	if err != nil {
		return "", fmt.Errorf("Vibarr Built-In Usenet rejected NZB: %w", err)
	}
	for _, f := range parsed.Files {
		if IsMalwareFilename(f.Filename) {
			return "", fmt.Errorf("Vibarr Built-In Usenet blocked dangerous file %q inside NZB", f.Filename)
		}
	}

	displayTitle, titlePW := nntp.ExtractTitlePassword(title)
	archivePassword := parsed.Password
	if archivePassword == "" {
		archivePassword = titlePW
	}

	staging := e.resolveStagingDir(ctx)
	extID := "vibarr_nzb_" + randomShortHex()
	folderName := fmt.Sprintf("%s-%s", cleanTitle(displayTitle), extID[len(extID)-6:])
	outDir := filepath.Join(staging, folderName)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("unable to create Staging folder %s: %w", outDir, err)
	}
	writeJobMarker(outDir, extID)

	cat := strings.TrimSpace(cred.Category)
	if cat == "" {
		cat = "vibarr"
	}
	job := &nativeUsenetJob{
		ExternalID:      extID,
		ClientID:        cred.ID,
		ClientName:      cred.Name,
		Title:           firstNonEmpty(displayTitle, cleanTitle(parsed.Files[0].Filename)),
		Category:        cat,
		Password:        archivePassword,
		Priority:        "normal",
		PriorityNum:     2,
		AddedAt:         time.Now().UTC().Unix(),
		OutputDir:       outDir,
		NZB:             parsed,
		DoneSegments:    map[string]bool{},
		MissingSegments: map[string]bool{},
		FileNames:       map[string]string{},
		FileSizes:       map[string]int64{},
		FinalNames:      map[string]string{},
		DamagedFiles:    map[string]bool{},
		SegRecords:      map[string]segRecord{},
		State:           nativeStateQueued,
		TotalBytes:      parsed.TotalBytes,
		TotalSegments:   parsed.TotalSegments,
	}

	e.mu.Lock()
	if e.globalPaused {
		job.Paused = true
		job.State = nativeStatePaused
	}
	job.AddedSeq = max(time.Now().UnixNano(), e.lastAddedSeq+1)
	e.lastAddedSeq = job.AddedSeq
	queued := append([]*nativeUsenetJob{}, e.queue...)
	e.mu.Unlock()
	for _, q := range queued {
		q.mu.Lock()
		if q.QueuePos > 0 && q.QueuePos >= job.QueuePos {
			job.QueuePos = q.QueuePos + 1
		}
		q.mu.Unlock()
	}
	if err := e.persistJob(ctx, job, nzbBytes); err != nil {
		e.deletePersistedJob(ctx, extID)
		e.removeJobFolder(ctx, outDir)
		return "", fmt.Errorf("persist download checkpoint: %w", err)
	}

	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		e.deletePersistedJob(ctx, extID)
		e.removeJobFolder(ctx, outDir)
		return "", errors.New("Vibarr Built-In Usenet is shutting down")
	}
	// Restore may have read the saved file of this job already.
	if !e.knownJobIDsLocked()[extID] {
		e.queue = append(e.queue, job)
	}
	e.ensureLoopStartedLocked()
	e.mu.Unlock()
	e.signalWake()
	return extID, nil
}

// PollQueue returns live queue items for a specific native Usenet client ID.
func (e *nativeUsenetEngine) PollQueue(clientID int64) []LiveQueueItem {
	e.Restore(context.Background())
	e.mu.Lock()
	jobs := make([]*nativeUsenetJob, 0, len(e.queue))
	for _, j := range e.queue {
		if clientID == 0 || j.ClientID == clientID {
			jobs = append(jobs, j)
		}
	}
	e.mu.Unlock()

	out := make([]LiveQueueItem, 0, len(jobs))
	for pos, j := range jobs {
		j.mu.Lock()
		state := string(j.State)
		if j.Paused && j.State != nativeStateUnpacking {
			state = "paused"
		}
		totalMB := float64(j.TotalBytes) / (1024 * 1024)
		doneMB := float64(j.SettledBytes) / (1024 * 1024)
		remMB := math.Max(0, totalMB-doneMB)
		pct := 0.0
		if j.TotalBytes > 0 {
			pct = math.Min(100, (float64(j.SettledBytes)/float64(j.TotalBytes))*100)
		} else if j.TotalSegments > 0 {
			pct = math.Min(100, (float64(j.DoneSegCount)/float64(j.TotalSegments))*100)
		}
		if j.State == nativeStateDownloading && j.TotalSegments > 0 && j.DoneSegCount < j.TotalSegments && pct > 99.9 {
			pct = 99.9
		}
		health := 100.0
		if j.TotalSegments > 0 && j.MissingSegCount > 0 {
			health = math.Max(0, (float64(j.TotalSegments-j.MissingSegCount)/float64(j.TotalSegments))*100)
		}
		var eta int64
		if j.SpeedKBps > 1 && remMB > 0 {
			eta = int64((remMB * 1024) / j.SpeedKBps)
		}
		statusTxt := strings.ToUpper(state[:1]) + state[1:]
		if j.Paused && j.PauseReason != "" {
			statusTxt = j.PauseReason
		} else if !j.Paused && j.Notice != "" {
			statusTxt += " - " + j.Notice
		}
		out = append(out, LiveQueueItem{
			ClientID:      j.ClientID,
			ClientName:    j.ClientName,
			Kind:          ClientKindVibarrUsenet,
			Protocol:      "usenet",
			ExternalID:    j.ExternalID,
			Title:         j.Title,
			Category:      j.Category,
			Status:        statusTxt,
			State:         state,
			Paused:        j.Paused,
			Priority:      j.Priority,
			PriorityNum:   j.PriorityNum,
			QueuePosition: pos,
			ProgressPct:   math.Round(pct*10) / 10,
			SizeMB:        math.Round(totalMB*10) / 10,
			RemainingMB:   math.Round(remMB*10) / 10,
			SpeedKBps:     math.Round(j.SpeedKBps*10) / 10,
			ETASeconds:    eta,
			HealthPct:     math.Round(health*10) / 10,
			AddedAt:       j.AddedAt,
			StallReason:   j.PauseReason,
			Caps: ItemCaps{
				Pause:      true,
				Reorder:    true,
				Priorities: []string{"force", "high", "normal", "low"},
			},
		})
		j.mu.Unlock()
	}
	return out
}

// PollCompleted returns finished/failed native Usenet transfers for the given client ID.
func (e *nativeUsenetEngine) PollCompleted(clientID int64) []CompletedDownload {
	e.Restore(context.Background())
	e.stateDir(context.Background()) // lets the saved queue follow a changed Staging folder soon
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]CompletedDownload, 0, len(e.completed))
	for _, c := range e.completed {
		if clientID == 0 || c.ClientID == clientID {
			out = append(out, *c)
		}
	}
	return out
}

// PauseJob pauses or resumes a single native Usenet queue job.
func (e *nativeUsenetEngine) PauseJob(extID string, pause bool) error {
	e.mu.Lock()
	var target *nativeUsenetJob
	for _, j := range e.queue {
		if j.ExternalID == extID {
			target = j
			break
		}
	}
	e.mu.Unlock()
	if target == nil {
		return fmt.Errorf("download %s not found in Vibarr Built-In Usenet queue", extID)
	}
	target.mu.Lock()
	target.Paused = pause
	target.autoResumeAt = time.Time{}
	target.PauseReason = ""
	if pause {
		if target.State != nativeStateUnpacking {
			target.State = nativeStatePaused
			target.SpeedKBps = 0
		}
		if target.cancelRun != nil {
			target.cancelRun()
		}
	} else {
		target.autoRetries = 0
		if target.State == nativeStatePaused {
			target.State = nativeStateQueued
		}
	}
	target.mu.Unlock()
	e.persistJob(context.Background(), target, nil)
	if !pause {
		e.resetProviderBackoff()
		e.signalWake()
	}
	return nil
}

// PauseAll pauses or resumes the entire built-in Usenet queue.
func (e *nativeUsenetEngine) PauseAll(pause bool) {
	e.mu.Lock()
	e.globalPaused = pause
	jobs := append([]*nativeUsenetJob{}, e.queue...)
	e.mu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		j.Paused = pause
		j.autoResumeAt = time.Time{}
		if pause {
			if j.State != nativeStateUnpacking {
				j.State = nativeStatePaused
				j.SpeedKBps = 0
			}
			if j.cancelRun != nil {
				j.cancelRun()
			}
		} else {
			j.PauseReason = ""
			j.autoRetries = 0
			if j.State == nativeStatePaused {
				j.State = nativeStateQueued
			}
		}
		j.mu.Unlock()
		e.persistJob(context.Background(), j, nil)
	}
	if !pause {
		e.resetProviderBackoff()
		e.signalWake()
	}
}

// Reorder moves a queued native Usenet job (top | up | down | bottom).
func (e *nativeUsenetEngine) Reorder(extID, action string) error {
	e.mu.Lock()
	idx := -1
	for i, j := range e.queue {
		if j.ExternalID == extID {
			idx = i
			break
		}
	}
	if idx < 0 {
		e.mu.Unlock()
		return fmt.Errorf("download %s not found in Vibarr Built-In Usenet queue", extID)
	}
	target := idx
	switch action {
	case "top":
		target = 0
	case "up":
		if idx > 0 {
			target = idx - 1
		}
	case "down":
		if idx+1 < len(e.queue) {
			target = idx + 1
		}
	case "bottom":
		target = len(e.queue) - 1
	}
	if target == idx {
		e.mu.Unlock()
		return nil
	}
	item := e.queue[idx]
	e.queue = append(e.queue[:idx], e.queue[idx+1:]...)
	if target >= len(e.queue) {
		e.queue = append(e.queue, item)
	} else {
		e.queue = append(e.queue[:target], append([]*nativeUsenetJob{item}, e.queue[target:]...)...)
	}
	jobs := append([]*nativeUsenetJob{}, e.queue...)
	e.mu.Unlock()
	for i, j := range jobs {
		j.mu.Lock()
		j.QueuePos = i + 1
		j.mu.Unlock()
		e.persistJob(context.Background(), j, nil)
	}
	e.signalWake()
	return nil
}

// SetPriority updates a queued native Usenet job's priority.
func (e *nativeUsenetEngine) SetPriority(extID, prio string) error {
	norm, num := priorityToNum(prio)
	e.mu.Lock()
	var target *nativeUsenetJob
	for _, j := range e.queue {
		if j.ExternalID == extID {
			target = j
			break
		}
	}
	e.mu.Unlock()
	if target == nil {
		return fmt.Errorf("download %s not found in Vibarr Built-In Usenet queue", extID)
	}
	target.mu.Lock()
	target.Priority = norm
	target.PriorityNum = num
	target.mu.Unlock()
	e.persistJob(context.Background(), target, nil)
	e.signalWake()
	return nil
}

// waitStopped waits until a cancelled job has stopped writing, for at most limit.
func (j *nativeUsenetJob) waitStopped(limit time.Duration) {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		j.mu.Lock()
		stopped := j.cancelRun == nil
		j.mu.Unlock()
		if stopped {
			return
		}
	}
}

// Remove cancels and removes a job from active queue or completed history, optionally deleting its staging folder.
var errNativeUsenetNotFound = errors.New("not found in Vibarr Built-In Usenet queue or history")

// Remove removes a queued or completed job from the built-in Usenet engine.
func (e *nativeUsenetEngine) Remove(extID string, deleteFiles bool) error {
	e.Restore(context.Background())
	var outDir string
	var found bool
	var running *nativeUsenetJob

	e.mu.Lock()
	for i, j := range e.queue {
		if j.ExternalID == extID {
			j.mu.Lock()
			j.removed = true
			j.purgeFiles = deleteFiles
			outDir = j.OutputDir
			if j.cancelRun != nil {
				j.cancelRun()
				running = j
			}
			j.mu.Unlock()
			e.queue = append(e.queue[:i], e.queue[i+1:]...)
			found = true
			break
		}
	}
	for i, c := range e.completed {
		if c.ExternalID == extID {
			if outDir == "" {
				outDir = c.OutputPath
			}
			e.completed = append(e.completed[:i], e.completed[i+1:]...)
			found = true
			break
		}
	}
	e.mu.Unlock()

	if !found {
		return fmt.Errorf("download %s %w", extID, errNativeUsenetNotFound)
	}
	e.deletePersistedJob(context.Background(), extID)
	e.deleteOutcome(context.Background(), extID)
	if deleteFiles && outDir != "" {
		cleanOut := filepath.Clean(outDir)
		st, err := os.Lstat(cleanOut)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		staging := filepath.Clean(e.resolveStagingDir(context.Background()))
		inStaging := cleanOut != staging && strings.HasPrefix(cleanOut, staging+string(filepath.Separator))
		// Safety guard: outside Staging, only a real folder tagged with this very job is deleted.
		// That is where a job lives when the Staging folder was changed after it was added.
		if !inStaging && (err != nil || !st.IsDir() || jobFolderOwner(cleanOut) != extID) {
			return fmt.Errorf("the download was removed, but its files were kept: %s is outside the Staging folder and not marked as this download's", cleanOut)
		}
		// A running job deletes what is left of its folder when it stops, but only inside Staging.
		if running != nil && !inStaging {
			running.waitStopped(10 * time.Second)
			running = nil
		}
		if err := os.RemoveAll(cleanOut); err != nil && running == nil {
			return fmt.Errorf("the download was removed, but its files could not be deleted: %w", err)
		}
	}
	if !deleteFiles && outDir != "" {
		// The user keeps the files: they stop being Vibarr's to clean up.
		removeJobMarker(outDir)
	}
	return nil
}

func (e *nativeUsenetEngine) SetSpeedLimitBps(bps int64) {
	if bps < 0 {
		bps = 0
	}
	e.limitBps.Store(bps)
	e.persistEngineSettings(context.Background())
}

func (e *nativeUsenetEngine) SpeedLimitBps() int64 {
	return e.limitBps.Load()
}

func (e *nativeUsenetEngine) effectiveSpeedLimitBps() int64 {
	user := e.limitBps.Load()
	var rt int64
	if e.svc != nil {
		rt, _ = e.svc.RuntimeThrottleBps()
	}
	return effectiveLimitBps(user, rt)
}

func (e *nativeUsenetEngine) throttle(ctx context.Context, bytesRead int) {
	limit := e.effectiveSpeedLimitBps()
	if limit <= 0 || bytesRead <= 0 {
		return
	}
	e.rateMu.Lock()
	now := time.Now()
	elapsed := now.Sub(e.rateLast).Seconds()
	e.rateLast = now
	e.rateTokens += elapsed * float64(limit)
	maxBurst := float64(limit)
	if maxBurst < 256*1024 {
		maxBurst = 256 * 1024
	}
	if e.rateTokens > maxBurst {
		e.rateTokens = maxBurst
	}
	e.rateTokens -= float64(bytesRead)
	var wait time.Duration
	if e.rateTokens < 0 {
		wait = time.Duration((-e.rateTokens / float64(limit)) * float64(time.Second))
	}
	e.rateMu.Unlock()

	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
}

func (e *nativeUsenetEngine) Close() {
	_ = e.CloseWithTimeout(20 * time.Second)
}

func (e *nativeUsenetEngine) CloseWithTimeout(d time.Duration) bool {
	if d <= 0 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return e.closeWithContext(ctx)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return e.closeWithContext(ctx)
}

// closeWithContext stops the native Usenet worker loop, cancels active jobs, and waits for
// loopDone until either the loop exits or ctx expires. It returns true only when the worker
// loop has actually exited (or was never started).
func (e *nativeUsenetEngine) closeWithContext(ctx context.Context) bool {
	e.mu.Lock()
	if !e.stopped {
		e.stopped = true
		close(e.stopCh)
	}
	jobs := append([]*nativeUsenetJob{}, e.queue...)
	loopDone := e.loopDone
	e.mu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		if j.cancelRun != nil {
			j.cancelRun()
		}
		j.mu.Unlock()
	}
	// Let the running job put its last writes down before its state is saved.
	if loopDone != nil {
		select {
		case <-loopDone:
		default:
			select {
			case <-loopDone:
			case <-ctx.Done():
				return false
			}
		}
	}
	// Also wait for any in-flight completion hooks so no notification survives a drain.
	e.mu.Lock()
	hasHooks := e.activeHooks > 0
	e.mu.Unlock()
	if hasHooks {
		hooksDone := make(chan struct{})
		go func() {
			e.hookWG.Wait()
			close(hooksDone)
		}()
		select {
		case <-hooksDone:
		case <-ctx.Done():
			return false
		}
	}
	e.stateDir(ctx) // finished jobs must follow a changed Staging folder too
	if len(jobs) > 0 {
		if ctx.Err() != nil {
			return false
		}
		persistErrCh := make(chan error, 1)
		go func() {
			var firstErr error
			for _, j := range jobs {
				if ctx.Err() != nil {
					if firstErr == nil {
						firstErr = ctx.Err()
					}
					break
				}
				if err := e.persistJob(ctx, j, nil); err != nil && firstErr == nil {
					firstErr = err
				}
			}
			persistErrCh <- firstErr
		}()
		select {
		case err := <-persistErrCh:
			if err != nil {
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
	return true
}

func (e *nativeUsenetEngine) pickNextJob() *nativeUsenetJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.globalPaused || e.stopped {
		return nil
	}
	now := time.Now()
	if !e.providerBackoffUntil.IsZero() {
		if now.Before(e.providerBackoffUntil) {
			return nil
		}
		e.providerBackoffUntil = time.Time{}
	}
	var best *nativeUsenetJob
	bestPrio := -1
	for _, j := range e.queue {
		j.mu.Lock()
		if j.Paused && !j.removed && !j.autoResumeAt.IsZero() && !now.Before(j.autoResumeAt) {
			// A provider problem paused this job; its retry time has come.
			j.Paused = false
			j.State = nativeStateQueued
			j.autoResumeAt = time.Time{}
		}
		eligible := !j.Paused && !j.removed && j.State == nativeStateQueued
		prio := j.PriorityNum
		j.mu.Unlock()
		if eligible && prio > bestPrio {
			best = j
			bestPrio = prio
		}
	}
	return best
}

func (e *nativeUsenetEngine) nextWakeWait() time.Duration {
	const defaultWait = 2 * time.Second
	const minWait = 10 * time.Millisecond
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.globalPaused || e.stopped {
		return defaultWait
	}
	now := time.Now()
	wait := defaultWait
	consider := func(at time.Time) {
		if at.IsZero() {
			return
		}
		d := time.Until(at)
		if d < minWait {
			d = minWait
		}
		if d < wait {
			wait = d
		}
	}
	if !e.providerBackoffUntil.IsZero() && e.providerBackoffUntil.After(now) {
		consider(e.providerBackoffUntil)
		return wait
	}
	for _, j := range e.queue {
		j.mu.Lock()
		if j.Paused && !j.removed && !j.autoResumeAt.IsZero() {
			consider(j.autoResumeAt)
		}
		j.mu.Unlock()
	}
	return wait
}

func (e *nativeUsenetEngine) loop(stopCh <-chan struct{}) {
	for {
		e.sweepIfDue(context.Background())
		e.resumeAfterDiskBrake(context.Background())
		job := e.pickNextJob()
		if job == nil {
			timer := time.NewTimer(e.nextWakeWait())
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-e.wakeCh:
				timer.Stop()
				continue
			case <-timer.C:
				continue
			}
		}
		e.runJob(job, stopCh)
	}
}

func (e *nativeUsenetEngine) loadUsenetPools(ctx context.Context, primaryID int64) ([]*nntp.Pool, int, error) {
	if e.svc == nil {
		return nil, 0, errors.New("download service unavailable")
	}
	creds, err := e.svc.listCreds(ctx)
	if err != nil {
		return nil, 0, err
	}
	ordered := orderUsenetProviders(creds, primaryID)
	if len(ordered) == 0 {
		return nil, 0, errors.New("no enabled Vibarr Built-In Usenet provider configured")
	}
	configured := map[int64]bool{}
	for _, c := range creds {
		if c.Kind == ClientKindVibarrUsenet {
			configured[c.ID] = true
		}
	}
	e.providerStats.keepOnly(configured)
	ctrl := e.dialControl()
	pools := make([]*nntp.Pool, 0, len(ordered))
	maxWorkers := 0
	for _, c := range ordered {
		cfg, perr := nntp.ParseServerURL(c.BaseURL)
		if perr != nil {
			continue
		}
		cfg.Username = c.Username
		cfg.Password = c.Secret
		cfg.DialControl = ctrl
		pool := nntp.NewPool(cfg)
		pool.SetStats(e.providerStats.forServer(c.ID))
		pools = append(pools, pool)
		if cfg.MaxConns > maxWorkers {
			maxWorkers = cfg.MaxConns
		}
	}
	if len(pools) == 0 {
		return nil, 0, errors.New("configured Vibarr Built-In Usenet provider has an invalid NNTP URL")
	}
	if maxWorkers <= 0 {
		maxWorkers = nntp.DefaultMaxConns
	}
	return pools, maxWorkers, nil
}

func (e *nativeUsenetEngine) finishJob(job *nativeUsenetJob, failed bool, failReason string) {
	e.finishJobThen(job, failed, failReason, nil)
}

// finishJobThen is finishJob with a step that runs once the outcome is stored and before the
// job is listed as finished.
func (e *nativeUsenetEngine) finishJobThen(job *nativeUsenetJob, failed bool, failReason string, beforeListed func()) {
	job.mu.Lock()
	if job.removed {
		job.mu.Unlock()
		return
	}
	if failed {
		job.State = nativeStateFailed
		job.FailReason = failReason
	} else {
		job.State = nativeStateCompleted
	}
	comp := &CompletedDownload{
		ClientID:   job.ClientID,
		ClientName: job.ClientName,
		Kind:       ClientKindVibarrUsenet,
		ExternalID: job.ExternalID,
		Name:       job.Title,
		Category:   job.Category,
		OutputPath: job.OutputDir,
		SizeBytes:  job.DownloadedBytes,
		Failed:     failed,
		FailReason: failReason,
		LocalFault: failed && job.localFault,
	}
	job.mu.Unlock()

	// The outcome is stored before the job file is removed, so a crash in between can never
	// leave a finished job without a record or queue it for download a second time.
	e.persistOutcome(context.Background(), *comp)
	if failed {
		slog.Warn("usenet download failed", "id", comp.ExternalID, "title", comp.Name, "local_fault", comp.LocalFault, "reason", comp.FailReason)
	} else {
		slog.Info("usenet download completed",
			"id", comp.ExternalID, "title", comp.Name,
			"size_mb", fmt.Sprintf("%.1f", float64(comp.SizeBytes)/(1<<20)))
	}
	if beforeListed != nil {
		beforeListed()
	}

	e.mu.Lock()
	job.mu.Lock()
	removedDuringFinish := job.removed
	job.mu.Unlock()
	if removedDuringFinish {
		e.mu.Unlock()
		e.deleteOutcome(context.Background(), comp.ExternalID)
		return
	}
	for i, q := range e.queue {
		if q.ExternalID == job.ExternalID {
			e.queue = append(e.queue[:i], e.queue[i+1:]...)
			break
		}
	}
	e.completed = append([]*CompletedDownload{comp}, e.completed...)
	var over []*CompletedDownload
	if len(e.completed) > maxNativeCompletedKeep {
		over = append(over, e.completed[maxNativeCompletedKeep:]...)
	}
	hook := e.onFinished
	launchHook := hook != nil && !e.stopped
	if launchHook {
		e.activeHooks++
		e.hookWG.Add(1)
	}
	e.mu.Unlock()
	e.deletePersistedJob(context.Background(), comp.ExternalID)
	e.trimCompleted(context.Background(), over)
	if launchHook {
		go func() {
			defer func() {
				e.mu.Lock()
				e.activeHooks--
				e.mu.Unlock()
				e.hookWG.Done()
			}()
			hook()
		}()
	}
}

// finalizeNativeJob verifies and repairs the download against its recovery set, unpacks its
// archives (nested ones up to maxNestedUnpackDepth), removes the unpacked archive volumes and
// recovery files, detects encrypted archives, and screens for malware.
func finalizeNativeJob(ctx context.Context, dir string, missingSegs, totalSegs int, password string) error {
	return finalizeNativeJobReserving(ctx, dir, missingSegs, totalSegs, password, 0)
}

// finalizeNativeJobReserving is finalizeNativeJob with an amount of free space that unpacking
// must leave on the drive.
func finalizeNativeJobReserving(ctx context.Context, dir string, missingSegs, totalSegs int, password string, reserveBytes int64) error {
	return finalizeNativeJobWithProgress(ctx, dir, missingSegs, totalSegs, password, reserveBytes, nil)
}

func finalizeNativeJobWithProgress(ctx context.Context, dir string, missingSegs, totalSegs int, password string, reserveBytes int64, onNotice func(string)) error {
	return finalizeNativeJobWithPolicy(ctx, dir, missingSegs, totalSegs, password, reserveBytes, nil, onNotice, IsMalwareFilename)
}

func finalizeNativeJobWithPolicy(ctx context.Context, dir string, missingSegs, totalSegs int, password string, reserveBytes int64, damaged []string, onNotice func(string), isMalware func(string) bool) error {
	if isMalware == nil {
		isMalware = IsMalwareFilename
	}
	if err := verifyAndRepairDownload(ctx, dir, missingSegs, totalSegs, password, reserveBytes, damaged, onNotice); err != nil {
		return err
	}

	// Nested unpack passes, bounded to maxNestedUnpackDepth to prevent loops. Before each pass,
	// files without a usable extension are identified by their first bytes so scrambled
	// ZIP/RAR/7z archives unpack without a recovery set to rename them.
	processed := map[string]bool{}
	for depth := 0; depth < maxNestedUnpackDepth; depth++ {
		if err := rejectUnsafeEntries(dir); err != nil {
			return err
		}
		deobfuscateByMagic(dir, "archives")
		var zipFiles, rarFiles, sevenZFiles []string
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			if processed[p] {
				return nil
			}
			low := strings.ToLower(d.Name())
			switch {
			case strings.HasSuffix(low, ".zip"):
				zipFiles = append(zipFiles, p)
			case strings.HasSuffix(low, ".rar"):
				rarFiles = append(rarFiles, p)
			case strings.HasSuffix(low, ".7z") || strings.HasSuffix(low, ".7z.001"):
				sevenZFiles = append(sevenZFiles, p)
			}
			return nil
		})
		if len(zipFiles) == 0 && len(rarFiles) == 0 && len(sevenZFiles) == 0 {
			break
		}
		for _, zf := range zipFiles {
			processed[zf] = true
			if err := unpackArchiveWithFilter(ctx, filepath.Dir(zf), zf, password, reserveBytes, onNotice, isMalware); err != nil {
				return err
			}
		}
		for _, rf := range rarFiles {
			processed[rf] = true
			if err := unpackArchiveWithFilter(ctx, filepath.Dir(rf), rf, password, reserveBytes, onNotice, isMalware); err != nil {
				return err
			}
			if err := rejectUnsafeEntries(dir); err != nil {
				return err
			}
		}
		for _, sf := range sevenZFiles {
			processed[sf] = true
			if err := unpackArchiveWithFilter(ctx, filepath.Dir(sf), sf, password, reserveBytes, onNotice, isMalware); err != nil {
				return err
			}
			if err := rejectUnsafeEntries(dir); err != nil {
				return err
			}
		}
	}

	// External unpack tools may have created links or device nodes; none may reach the importer.
	if err := rejectUnsafeEntries(dir); err != nil {
		return err
	}

	// Deobfuscate extensionless / .bin / numeric obfuscated video payloads (MKV/MP4/AVI/TS)
	// via magic-byte sniffing so Vibarr's Importer immediately recognizes and imports them.
	deobfuscateByMagic(dir, "videos")

	// Remove leftover PAR2/SFV repair sets once download & unpack succeed (direct-post or archived) so Staging stays clean.
	unpack.RemoveUnpackedMarkers(dir)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		low := strings.ToLower(d.Name())
		if strings.HasSuffix(low, ".par2") || strings.HasSuffix(low, ".sfv") {
			_ = os.Remove(p)
		}
		return nil
	})

	// Screen extracted files for built-in and custom Queue Guard blocked malware extensions.
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if isMalware(d.Name()) {
			return fmt.Errorf("blocked dangerous payload %q inside Usenet release", d.Name())
		}
		return nil
	})
}

func isObfuscatedCandidateExt(name string) (bool, bool) {
	low := strings.ToLower(name)
	// Never touch split archive volumes (.7z.001, .r00, .s01, .part01.rar) or known media/repair/text/executable extensions.
	if strings.Contains(low, ".7z.") || strings.Contains(low, ".part") {
		return false, false
	}
	ext := filepath.Ext(low)
	if ext == "" {
		return true, false
	}
	switch ext {
	case ".bin", ".dat", ".obf", ".tmp", ".raw":
		return true, true
	}
	// Numeric-only extensions like ".0", ".1", ".2" (not ".001" split volumes unless handled above; allow 1-2 digits).
	if len(ext) == 2 && ext[1] >= '0' && ext[1] <= '9' {
		return true, true
	}
	if len(ext) == 3 && ext[1] >= '0' && ext[1] <= '9' && ext[2] >= '0' && ext[2] <= '9' {
		return true, true
	}
	return false, false
}

func sniffMagicExt(path, mode string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	var hdr [512]byte
	n, _ := io.ReadFull(f, hdr[:])
	_ = f.Close()
	if n < 8 {
		return ""
	}
	b := hdr[:n]
	if mode == "archives" {
		if bytes.HasPrefix(b, []byte{'P', 'K', 0x03, 0x04}) {
			return ".zip"
		}
		if bytes.HasPrefix(b, []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00}) ||
			bytes.HasPrefix(b, []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}) {
			return ".rar"
		}
		if bytes.HasPrefix(b, []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}) {
			return ".7z"
		}
		return ""
	}
	if mode == "videos" {
		// Matroska / WebM EBML header
		if bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
			return ".mkv"
		}
		// ISO BMFF / MP4 / MOV ("ftyp" at offset 4)
		if n >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
			return ".mp4"
		}
		// AVI ("RIFF....AVI ")
		if n >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("AVI ")) {
			return ".avi"
		}
		// MPEG-TS sync byte 0x47 every 188 bytes
		if n >= 377 && b[0] == 0x47 && b[188] == 0x47 && b[376] == 0x47 {
			return ".ts"
		}
	}
	return ""
}

func deobfuscateByMagic(dir, mode string) {
	type renameOp struct {
		oldPath string
		newPath string
	}
	var ops []renameOp
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		ok, stripOldExt := isObfuscatedCandidateExt(d.Name())
		if !ok {
			return nil
		}
		detExt := sniffMagicExt(p, mode)
		if detExt == "" {
			return nil
		}
		base := d.Name()
		if stripOldExt {
			base = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if base == "" {
			base = "payload"
		}
		target := filepath.Join(filepath.Dir(p), base+detExt)
		if target == p {
			return nil
		}
		ops = append(ops, renameOp{oldPath: p, newPath: target})
		return nil
	})
	// Files that would share a name (abc.01 and abc.02 both becoming abc.rar) keep their whole
	// old name in front of the new extension, so no file can replace another.
	wanted := map[string]int{}
	for _, op := range ops {
		wanted[strings.ToLower(op.newPath)]++
	}
	claimed := map[string]bool{}
	for _, op := range ops {
		target := op.newPath
		if wanted[strings.ToLower(target)] > 1 || claimed[strings.ToLower(target)] || pathExists(target) {
			target = op.oldPath + filepath.Ext(op.newPath)
		}
		if claimed[strings.ToLower(target)] || pathExists(target) {
			continue
		}
		if renameNoReplace(op.oldPath, target) == nil {
			claimed[strings.ToLower(target)] = true
		}
	}
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// renameNoReplace moves oldPath to newPath and fails instead of replacing a file already there.
func renameNoReplace(oldPath, newPath string) error {
	err := os.Link(oldPath, newPath)
	if err == nil {
		return os.Remove(oldPath)
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	// File systems without hard links.
	if pathExists(newPath) {
		return fs.ErrExist
	}
	return os.Rename(oldPath, newPath)
}
