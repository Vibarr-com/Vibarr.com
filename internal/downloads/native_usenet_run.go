package downloads

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/fserr"
	"github.com/vibarr/vibarr/internal/nntp"
	"github.com/vibarr/vibarr/internal/unpack"
)

// runStopKind says why a download run ended before all files were finished.
type runStopKind int

const (
	stopNone            runStopKind = iota
	stopLowDisk                     // Staging is below the disk floor or full
	stopLocalFault                  // Staging cannot be written (permissions, read-only, I/O error)
	stopProviderAuth                // every provider rejected the login
	stopProviderLimit               // every provider refused another connection
	stopProviderDown                // no provider could be reached
	stopBackupDown                  // the main provider lacks an article and a backup could not be asked for it
	stopPropagationWait             // no-PAR2 release missing an article on first pass; re-check once after propagation
	stopDeadRelease                 // more is missing than the repair files could ever fix
)

// segOutcome classifies the answer for one article across all configured providers.
type segOutcome int

const (
	segOK          segOutcome = iota
	segMissing                // a provider answered and the article is gone or damaged
	segAuthFailed             // no provider let us log in
	segConnLimit              // no provider let us open another connection
	segUnreachable            // a provider could not be reached and none had the article
	segTransient              // the transfer broke while the article was coming in
)

// nativeRun is one attempt to download a job (from start or resume until it finishes, pauses or stops).
type nativeRun struct {
	e      *nativeUsenetEngine
	job    *nativeUsenetJob
	ctx    context.Context
	cancel context.CancelFunc
	pools  []*nntp.Pool
	tune   nativeTuning

	workers        int
	sessionBytes   atomic.Int64
	okSegments     atomic.Int64
	lastDelivered  atomic.Int64 // unix nanoseconds of the last article written
	lastCheckpoint atomic.Int64
	backupGivenUp  atomic.Bool // the job waited for its backup provider long enough

	cpMu   sync.Mutex // one checkpoint at a time, so an older one never overwrites a newer one
	fhMu   sync.Mutex
	opened map[*fileFetch]struct{} // files being written
	// settling holds files that are complete and renamed but not yet flushed to disk. The next
	// checkpoint flushes them and only then records them as finished.
	settling []*fileFetch

	mu         sync.Mutex
	stopKind   runStopKind
	stopReason string
	// Repair budget: bytes of PAR2 data still obtainable versus bytes of payload known missing.
	par2Files        int
	obfuscatedFiles  int
	sizesKnown       bool
	payloadBytes     int64
	par2Bytes        int64
	par2MissingBytes int64
	dataMissingBytes int64
}

func (r *nativeRun) halt(kind runStopKind, reason string) {
	r.mu.Lock()
	if r.stopKind == stopNone {
		r.stopKind = kind
		r.stopReason = reason
	}
	r.mu.Unlock()
	r.cancel()
}

func (r *nativeRun) stopped() (runStopKind, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopKind, r.stopReason
}

func isPar2Name(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".par2")
}

// isAuxiliaryName reports non-media sidecar files whose absence must not abort or fail a release.
func isAuxiliaryName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".nfo", ".sfv", ".txt", ".jpg", ".jpeg", ".png", ".srr", ".srs", ".nzb", ".url", ".diz", ".md5", ".sha1", ".sha256":
		return true
	}
	return false
}

// isObfuscatedFileName reports extensionless subjects that may hide PAR2 volumes until decoded.
func isObfuscatedFileName(name string) bool {
	return filepath.Ext(strings.TrimSpace(name)) == ""
}

func effectiveNZBFileName(job *nativeUsenetJob, nf *nntp.NZBFile) string {
	if learned := job.FileNames[nf.Filename]; learned != "" {
		return learned
	}
	return nf.Filename
}

// stagingFaultReason explains a failed write to Staging in plain English.
func stagingFaultReason(err error) (kind runStopKind, reason string) {
	switch {
	case fserr.IsDiskFull(err), errors.Is(err, syscall.EDQUOT), isDiskFullText(err.Error()):
		return stopLowDisk, diskBrakePrefix + ": the Staging drive is full. Free up space on the Staging drive; the download resumes on its own once there is room."
	case errors.Is(err, os.ErrPermission):
		return stopLocalFault, "Paused: permission denied - Vibarr is not allowed to write to your Staging folder. Fix the folder's permissions, then press Resume."
	case fserr.IsReadOnly(err):
		return stopLocalFault, "Paused: the Staging drive is mounted as a read-only file system. Make it writable, then press Resume."
	case errors.Is(err, os.ErrNotExist):
		return stopLocalFault, "Paused: the Staging folder for this download is gone (was the drive unplugged or the folder deleted?). Press Resume to try again."
	}
	return stopLocalFault, "Paused: disk write error in your Staging folder - the drive reported a problem. Check the drive, then press Resume."
}

func isDiskFullText(msg string) bool {
	low := strings.ToLower(msg)
	for _, tok := range []string{"no space left", "disk full", "not enough space", "not enough disk space", "disk quota"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func (e *nativeUsenetEngine) publish(eventType, extID string, data map[string]any) {
	if e.svc == nil {
		return
	}
	e.svc.gateMu.RLock()
	ev := e.svc.events
	e.svc.gateMu.RUnlock()
	if ev != nil {
		_, _ = ev.Publish(context.Background(), eventType, data, "download", extID)
	}
}

// pauseJob parks a job with a reason the user can read in Activity. retryAfter > 0 makes the
// engine resume it on its own (used for provider outages); 0 waits for the user.
func (e *nativeUsenetEngine) pauseJob(job *nativeUsenetJob, reason string, retryAfter time.Duration, eventType string) {
	job.mu.Lock()
	if job.removed || job.State == nativeStateCompleted || job.State == nativeStateFailed {
		job.mu.Unlock()
		return
	}
	// Never let an automatic provider-outage pause overwrite an explicit manual Pause,
	// otherwise the user's paused job would resume on its own.
	if retryAfter > 0 && job.Paused && job.autoResumeAt.IsZero() {
		job.mu.Unlock()
		return
	}
	job.Paused = true
	job.State = nativeStatePaused
	job.SpeedKBps = 0
	job.PauseReason = reason
	if retryAfter > 0 {
		job.autoResumeAt = time.Now().Add(retryAfter)
		job.autoRetries++
	} else {
		job.autoResumeAt = time.Time{}
	}
	title, extID := job.Title, job.ExternalID
	job.mu.Unlock()
	e.persistJob(context.Background(), job, nil)
	slog.Warn("usenet download paused", "id", extID, "title", title, "event", eventType, "reason", reason)
	e.publish(eventType, extID, map[string]any{
		"source":      "vibarr_usenet",
		"external_id": extID,
		"title":       title,
		"reason":      reason,
	})
}

func (e *nativeUsenetEngine) runJob(job *nativeUsenetJob, stopCh <-chan struct{}) {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tune := e.tuningSnapshot()

	job.mu.Lock()
	if job.Paused || job.removed {
		job.mu.Unlock()
		return
	}
	job.State = nativeStateDownloading
	job.PauseReason = ""
	job.Notice = ""
	job.autoResumeAt = time.Time{}
	job.cancelRun = cancel
	// Counters are rebuilt from the durable sets so a resumed job never counts a segment twice.
	job.MissingSegCount = len(job.MissingSegments)
	job.DoneSegCount = len(job.DoneSegments) + len(job.MissingSegments)
	job.SettledBytes = settledBytes(job.NZB, job.DoneSegments, job.MissingSegments)
	unpackOnly := job.Unpacking
	startTitle, startExtID, startBytes := job.Title, job.ExternalID, job.TotalBytes
	job.mu.Unlock()
	slog.Info("usenet download started",
		"id", startExtID, "title", startTitle,
		"size_mb", fmt.Sprintf("%.1f", float64(startBytes)/(1<<20)),
		"unpack_only", unpackOnly)
	defer func() {
		job.mu.Lock()
		job.cancelRun = nil
		job.SpeedKBps = 0
		purge := job.removed && job.purgeFiles
		job.mu.Unlock()
		if purge {
			// The job was removed while it ran: take away what the run wrote after the removal.
			e.removeJobFolder(context.Background(), job.OutputDir)
		}
	}()

	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-runCtx.Done():
		}
	}()

	if blocked, reason := e.checkDiskBrake(runCtx, job.OutputDir, "download"); blocked {
		e.pauseJob(job, reason, 0, "system.low_disk_brake")
		return
	}

	if !unpackOnly {
		if !e.downloadJob(runCtx, cancel, job, tune) {
			return
		}
	}
	if runCtx.Err() != nil {
		e.persistJob(context.Background(), job, nil)
		return
	}

	if blocked, reason := e.checkDiskBrake(runCtx, job.OutputDir, "unpack"); blocked {
		e.pauseJob(job, reason, 0, "system.low_disk_brake")
		return
	}

	// Post-download health check, PAR2 verify/repair, recursive archive extraction, and malware scan.
	job.mu.Lock()
	job.State = nativeStateUnpacking
	job.Unpacking = true
	job.SpeedKBps = 0
	job.Notice = ""
	payloadMissing := 0
	payloadDamaged := 0
	var damaged []string // names in Staging
	for fi := range job.NZB.Files {
		nf := &job.NZB.Files[fi]
		eff := effectiveNZBFileName(job, nf)
		if isPar2Name(eff) || isAuxiliaryName(eff) {
			continue
		}
		if job.DamagedFiles[nf.Filename] {
			payloadDamaged++
			if final := job.FinalNames[nf.Filename]; final != "" {
				eff = final
			}
			damaged = append(damaged, eff)
		}
		for _, seg := range nf.Segments {
			if job.MissingSegments[seg.MessageID] {
				payloadMissing++
			}
		}
	}
	if payloadDamaged == 1 {
		job.Notice = "needs repair: 1 damaged file"
	} else if payloadDamaged > 1 {
		job.Notice = fmt.Sprintf("needs repair: %d damaged files", payloadDamaged)
	}
	missing := payloadMissing
	if missing == 0 && payloadDamaged > 0 {
		missing = payloadDamaged
	}
	totalSegs := job.TotalSegments
	archivePW := job.Password
	unpackTitle, unpackExtID := job.Title, job.ExternalID
	job.mu.Unlock()
	e.persistJob(context.Background(), job, nil)
	slog.Info("usenet unpack started", "id", unpackExtID, "title", unpackTitle, "missing_segments", missing)

	setUnpackNotice := func(msg string) {
		job.mu.Lock()
		if job.State == nativeStateUnpacking {
			job.Notice = msg
		}
		job.mu.Unlock()
	}
	err := finalizeNativeJobWithPolicy(runCtx, job.OutputDir, missing, totalSegs, archivePW, e.unpackReserveBytes(runCtx), damaged, setUnpackNotice, e.svc.MalwareChecker(runCtx))
	if err == nil {
		e.finishJob(job, false, "")
		return
	}
	if runCtx.Err() != nil {
		// Paused, removed or shutting down while unpacking: keep the job and unpack again next run.
		job.mu.Lock()
		if job.State == nativeStateUnpacking {
			job.State = nativeStateQueued
			if job.Paused {
				job.State = nativeStatePaused
			}
		}
		job.mu.Unlock()
		e.persistJob(context.Background(), job, nil)
		return
	}
	if reason, local := localUnpackFault(err); local {
		e.pauseJob(job, reason, 0, "download.paused_local")
		return
	}
	e.finishJob(job, true, RedactString(err.Error(), archivePW))
}

// localUnpackFault recognises unpack failures caused by this computer (full disk, folder that
// cannot be written, no engine for the archive format) rather than by the release, so the job is
// paused instead of failed and blocklisted.
func localUnpackFault(err error) (string, bool) {
	msg := err.Error()
	switch {
	case fserr.IsDiskFull(err), unpack.IsKind(err, unpack.KindDiskFull), isDiskFullText(msg):
		return "Paused by Low-Disk Safety Brake: the Staging drive filled up while unpacking. Free up space, then press Resume.", true
	case errors.Is(err, os.ErrPermission), fserr.IsReadOnly(err):
		return "Paused: permission denied - Vibarr is not allowed to write to your Staging folder while unpacking. Fix the folder's permissions, then press Resume.", true
	case isLocalFault(err):
		return "Paused: " + msg + ". Fix this, then press Resume.", true
	}
	return "", false
}

// unpackReserveBytes is the free space unpacking must leave on the Staging drive: the Low-Disk
// Safety Brake floor.
func (e *nativeUsenetEngine) unpackReserveBytes(ctx context.Context) int64 {
	return int64(e.diskFloorGB(ctx) * 1024 * 1024 * 1024)
}

// downloadJob fetches every file of the job. It returns false when the run ended early; the job
// has then already been paused, failed or persisted as appropriate.
func (e *nativeUsenetEngine) downloadJob(runCtx context.Context, cancel context.CancelFunc, job *nativeUsenetJob, tune nativeTuning) bool {
	if err := os.MkdirAll(job.OutputDir, 0o755); err != nil {
		_, reason := stagingFaultReason(err)
		e.pauseJob(job, reason, 0, "download.paused_local")
		return false
	}
	pools, maxWorkers, err := e.loadUsenetPools(runCtx, job.ClientID)
	if err != nil {
		if runCtx.Err() != nil {
			e.persistJob(context.Background(), job, nil)
			return false
		}
		e.pauseJob(job, "Paused: no working Usenet provider is set up ("+RedactError(err)+"). Add or switch one on under Settings → Downloaders, then press Resume.", 0, "download.provider_paused")
		return false
	}
	closePools := func() {
		for _, p := range pools {
			p.Close()
		}
	}
	defer closePools()

	r := &nativeRun{e: e, job: job, ctx: runCtx, cancel: cancel, pools: pools, tune: tune, workers: maxWorkers, opened: map[*fileFetch]struct{}{}}
	r.lastCheckpoint.Store(time.Now().UnixNano())
	r.loadRepairBudget()

	houseDone := make(chan struct{})
	var houseWG sync.WaitGroup
	houseWG.Add(2)
	go func() {
		defer houseWG.Done()
		r.speedSampler(houseDone)
	}()
	go func() {
		defer houseWG.Done()
		r.checkpointLoop(houseDone)
	}()
	stopHouse := func() {
		close(houseDone)
		houseWG.Wait()
	}

	ok := true
	// Two passes at most: the second only runs when the completion check had to throw a file away.
	for pass := 0; pass < 2 && ok; pass++ {
		ok = r.downloadFiles()
		if ok && len(r.verifyOutputs()) == 0 {
			break
		}
		if ok && pass == 1 {
			ok = false
			r.halt(stopLocalFault, "Paused: files of this download keep disappearing from your Staging folder or do not have the expected size. Check the drive and that nothing else cleans this folder, then press Resume.")
		}
	}
	stopHouse()
	if kind, _ := r.stopped(); ok && kind == stopNone && runCtx.Err() == nil && r.settleFinalNames() {
		// The new names are written down at once and flushed, so a restart never checks a file
		// against the name it had before.
		e.persistJob(context.Background(), job, nil)
	}

	kind, reason := r.stopped()
	switch kind {
	case stopLowDisk:
		e.pauseJob(job, reason, 0, "system.low_disk_brake")
	case stopLocalFault:
		e.pauseJob(job, reason, 0, "download.paused_local")
	case stopProviderAuth:
		e.pauseJob(job, reason, 0, "download.provider_paused")
	case stopProviderLimit, stopProviderDown:
		e.handleProviderOutage(job, reason, tune)
	case stopBackupDown:
		// The main provider works, so only this job waits; the rest of the queue goes on.
		job.mu.Lock()
		retry := job.autoRetries + 1
		job.mu.Unlock()
		e.pauseJob(job, reason, autoResumeDelay(tune, retry), "download.provider_paused")
	case stopPropagationWait:
		// Forget any file already finalized with damage, then clear missing markers so the single
		// propagation retry re-requests only the missing articles while keeping completed work.
		for fi := range job.NZB.Files {
			nf := &job.NZB.Files[fi]
			job.mu.Lock()
			damaged := job.DamagedFiles[nf.Filename]
			job.mu.Unlock()
			if damaged {
				r.forgetFile(nf)
			}
		}
		job.mu.Lock()
		job.MissingSegments = map[string]bool{}
		job.MissingSegCount = 0
		job.DoneSegCount = len(job.DoneSegments)
		job.SettledBytes = settledBytes(job.NZB, job.DoneSegments, nil)
		job.propagationRetried = true
		job.mu.Unlock()
		e.pauseJob(job, reason, tune.propagationRetry, "download.propagation_wait")
	case stopDeadRelease:
		e.failDeadRelease(job, reason)
	default:
		if !ok || runCtx.Err() != nil {
			// Paused, removed or shutting down: keep what is on disk and remember it.
			e.persistJob(context.Background(), job, nil)
			return false
		}
		return true
	}
	return false
}

// loadRepairBudget sizes up how much damage the release's own PAR2 files could repair.
func (r *nativeRun) loadRepairBudget() {
	job := r.job
	job.mu.Lock()
	defer job.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.par2Files, r.obfuscatedFiles = 0, 0
	r.payloadBytes, r.par2Bytes, r.par2MissingBytes, r.dataMissingBytes = 0, 0, 0, 0
	r.sizesKnown = true
	for fi := range job.NZB.Files {
		nf := &job.NZB.Files[fi]
		eff := effectiveNZBFileName(job, nf)
		par2 := isPar2Name(eff)
		aux := isAuxiliaryName(eff)
		switch {
		case par2:
			r.par2Files++
			r.par2Bytes += nf.TotalBytes
		case !aux:
			r.payloadBytes += nf.TotalBytes
			if isObfuscatedFileName(eff) {
				r.obfuscatedFiles++
			}
		}
		for _, seg := range nf.Segments {
			if seg.Bytes <= 0 {
				r.sizesKnown = false
			}
			if job.MissingSegments[seg.MessageID] {
				if par2 {
					r.par2MissingBytes += seg.Bytes
				} else if !aux {
					r.dataMissingBytes += seg.Bytes
				}
			}
		}
	}
}

// recordMissing notes an article no provider has. It stops the run as soon as the payload is
// missing more bytes than all obtainable PAR2 data could possibly repair.
func (r *nativeRun) recordMissing(seg nntp.NZBSegment, par2, auxiliary bool) {
	job := r.job
	// Lock job.mu then r.mu (matching loadRepairBudget) so a concurrent budget reload
	// cannot double-count the same missing segment's bytes.
	job.mu.Lock()
	newlyMissing := !job.MissingSegments[seg.MessageID]
	if newlyMissing {
		job.MissingSegments[seg.MessageID] = true
		job.MissingSegCount++
		job.DoneSegCount++
		job.SettledBytes += seg.Bytes
	}
	missing, total := job.MissingSegCount, job.TotalSegments
	alreadyRetried := job.propagationRetried

	r.mu.Lock()
	if newlyMissing {
		if par2 {
			r.par2MissingBytes += seg.Bytes
		} else if !auxiliary {
			r.dataMissingBytes += seg.Bytes
		}
	}
	dead := false
	waitProp := false
	noPar2 := false
	switch {
	case par2, auxiliary:
	case r.par2Files > 0:
		if r.sizesKnown {
			dead = r.dataMissingBytes > r.par2Bytes-r.par2MissingBytes
		}
	case r.obfuscatedFiles > 0:
		if r.sizesKnown && r.payloadBytes > 0 {
			dead = r.dataMissingBytes*100 > r.payloadBytes*15
		} else if total > 0 && missing >= 20 {
			dead = missing*100 > total*15
		}
	default:
		if !alreadyRetried && r.tune.propagationRetry > 0 {
			waitProp = true
		} else {
			dead = true
			noPar2 = true
		}
	}
	r.mu.Unlock()
	job.mu.Unlock()
	if waitProp {
		r.halt(stopPropagationWait, "Paused briefly: an article is not on your Usenet provider yet (new posts can take a few minutes to propagate). Vibarr will re-check once automatically.")
		return
	}
	if dead {
		if noPar2 {
			r.halt(stopDeadRelease, fmt.Sprintf(
				"Too many parts of this release are missing on your Usenet provider (%d of %d checked so far), and this release has no repair (PAR2) files. It was probably taken down or is older than your provider keeps posts. Vibarr stopped early instead of downloading the rest.",
				missing, total))
			return
		}
		r.halt(stopDeadRelease, fmt.Sprintf(
			"Too many parts of this release are missing on your Usenet provider (%d of %d checked so far), more than its repair files could ever fix. It was probably taken down or is older than your provider keeps posts. Vibarr stopped early instead of downloading the rest.",
			missing, total))
	}
}

// speedSampler updates smoothed download speed every second without ever blocking on disk I/O.
func (r *nativeRun) speedSampler(done <-chan struct{}) {
	tick := time.Second
	if r.tune.checkpointEvery > 0 && r.tune.checkpointEvery < tick {
		tick = r.tune.checkpointEvery
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	lastBytes := int64(0)
	lastAt := time.Now()
	smoothed := -1.0
	for {
		select {
		case <-done:
			return
		case <-r.ctx.Done():
			return
		case now := <-t.C:
			got := r.sessionBytes.Load()
			if dt := now.Sub(lastAt).Seconds(); dt > 0 {
				kbps := float64(got-lastBytes) / 1024 / dt
				if smoothed < 0 {
					smoothed = kbps
				} else {
					smoothed = 0.6*smoothed + 0.4*kbps
				}
				lastBytes, lastAt = got, now
				r.job.mu.Lock()
				if r.job.State == nativeStateDownloading {
					r.job.SpeedKBps = smoothed
				}
				r.job.mu.Unlock()
			}
			r.noteConnectionLimit()
		}
	}
}

// checkpointLoop persists progress at a bounded interval and re-checks the disk floor.
func (r *nativeRun) checkpointLoop(done <-chan struct{}) {
	every := r.tune.checkpointEvery
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-r.ctx.Done():
			return
		case now := <-t.C:
			if now.Sub(time.Unix(0, r.lastCheckpoint.Load())) < every {
				continue
			}
			r.checkpoint()
			if blocked, reason := r.e.checkDiskBrake(r.ctx, r.job.OutputDir, "download"); blocked {
				r.halt(stopLowDisk, reason)
				return
			}
		}
	}
}

// checkpoint writes progress atomically without issuing drive-wide F_FULLFSYNC barriers mid-download.
func (r *nativeRun) checkpoint() {
	r.cpMu.Lock()
	defer r.cpMu.Unlock()
	r.settle()
	snap := r.e.snapshotJob(r.job)
	r.e.writeJobStateWithSync(context.Background(), r.job, snap, nil, false)
	r.lastCheckpoint.Store(time.Now().UnixNano())
}

// forgetFile drops everything recorded about one file so it is downloaded again from scratch.
// Articles reported missing are asked for again too: nothing about the file is trusted any more.
func (r *nativeRun) forgetFile(nf *nntp.NZBFile) {
	job := r.job
	job.mu.Lock()
	for _, seg := range nf.Segments {
		if job.DoneSegments[seg.MessageID] {
			delete(job.DoneSegments, seg.MessageID)
			job.DoneSegCount--
			job.SettledBytes -= seg.Bytes
			if rec, ok := job.SegRecords[seg.MessageID]; ok {
				job.DownloadedBytes -= int64(rec.Length)
			}
		}
		if job.MissingSegments[seg.MessageID] {
			delete(job.MissingSegments, seg.MessageID)
			job.MissingSegCount--
			job.DoneSegCount--
			job.SettledBytes -= seg.Bytes
		}
		delete(job.SegRecords, seg.MessageID)
	}
	if job.DownloadedBytes < 0 {
		job.DownloadedBytes = 0
	}
	delete(job.FileSizes, nf.Filename)
	delete(job.FinalNames, nf.Filename)
	delete(job.DamagedFiles, nf.Filename)
	job.mu.Unlock()
	r.loadRepairBudget()
}

// chooseFinalName picks the name a finished file gets in Staging: the name its own articles
// carry, unless that is unsafe, in use, or rightly belongs to another file of the job; then the
// name the NZB lists it under. Two files of one job never get the same name.
func chooseFinalName(job *nativeUsenetJob, nf *nntp.NZBFile) string {
	if name := job.FinalNames[nf.Filename]; name != "" {
		return name
	}
	heldByOther := func(name string) bool {
		for other, final := range job.FinalNames {
			if other != nf.Filename && strings.EqualFold(final, name) {
				return true
			}
		}
		return false
	}
	// The name the NZB lists the file under, made unique if another file already holds it.
	listed := func() string {
		name := nf.Filename
		ext := filepath.Ext(nf.Filename)
		for n := 2; heldByOther(name) || unpack.IsUnpackedMarkerName(name); n++ {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(nf.Filename, ext), n, ext)
		}
		return name
	}
	cand := job.FileNames[nf.Filename]
	if cand == "" || IsMalwareFilename(cand) || strings.EqualFold(cand, nativeJobMarkerName) || unpack.IsUnpackedMarkerName(cand) || heldByOther(cand) {
		return listed()
	}
	for fi := range job.NZB.Files {
		other := job.NZB.Files[fi].Filename
		if other == nf.Filename {
			continue
		}
		otherOwn := job.FileNames[other]
		switch {
		case strings.EqualFold(cand, other+".part"):
			return listed()
		case strings.EqualFold(cand, other) && (otherOwn == "" || strings.EqualFold(otherOwn, other)):
			// The other file is listed under this name and its own articles do not say otherwise.
			return listed()
		}
	}
	return cand
}

// settleFinalNames runs once every file is finished and every name is known. A file that was
// completed before the file listed under its real name had told its own gets that real name now,
// so names shifted around the NZB in a circle end up right. It reports whether a file was renamed.
func (r *nativeRun) settleFinalNames() bool {
	job := r.job
	type move struct{ key, from, to, tmp string }
	job.mu.Lock()
	holder := map[string]string{} // lower(final name) -> NZB file name
	for fi := range job.NZB.Files {
		key := job.NZB.Files[fi].Filename
		if final := job.FinalNames[key]; final != "" {
			holder[strings.ToLower(final)] = key
		}
	}
	moving := map[string]*move{}
	for fi := range job.NZB.Files {
		key := job.NZB.Files[fi].Filename
		from, own := job.FinalNames[key], job.FileNames[key]
		if from == "" || own == "" || strings.EqualFold(from, own) || IsMalwareFilename(own) ||
			strings.EqualFold(own, nativeJobMarkerName) || unpack.IsUnpackedMarkerName(own) ||
			strings.HasSuffix(strings.ToLower(own), ".part") {
			continue
		}
		moving[key] = &move{key: key, from: from, to: own}
	}
	job.mu.Unlock()

	// A move stays only when its target is free or held by a file that moves away itself, and no
	// other file wants the same name. Dropping one move can block another, so repeat until stable.
	for changed := true; changed; {
		changed = false
		wanted := map[string]int{}
		for _, m := range moving {
			wanted[strings.ToLower(m.to)]++
		}
		for key, m := range moving {
			target := strings.ToLower(m.to)
			blocked := wanted[target] > 1
			if other, held := holder[target]; held && moving[other] == nil {
				blocked = true
			} else if !held && pathExists(filepath.Join(job.OutputDir, m.to)) {
				blocked = true
			}
			if blocked {
				delete(moving, key)
				changed = true
			}
		}
	}
	if len(moving) == 0 {
		return false
	}

	// Two steps through temporary names, so names can be passed around a circle.
	moves := make([]*move, 0, len(moving))
	for _, m := range moving {
		moves = append(moves, m)
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].key < moves[j].key })
	for i, m := range moves {
		tmp := filepath.Join(job.OutputDir, fmt.Sprintf(".vibarr-rename-%d", i))
		if !pathExists(tmp) && os.Rename(filepath.Join(job.OutputDir, m.from), tmp) == nil {
			m.tmp = tmp
		}
	}
	renamed := false
	for _, m := range moves {
		if m.tmp == "" {
			continue
		}
		dst := filepath.Join(job.OutputDir, m.to)
		if renameNoReplace(m.tmp, dst) != nil {
			_ = renameNoReplace(m.tmp, filepath.Join(job.OutputDir, m.from))
			continue
		}
		job.mu.Lock()
		job.FinalNames[m.key] = m.to
		job.mu.Unlock()
		renamed = true
	}
	return renamed
}

// segmentsCoverFile reports whether the recorded segments tile [0, size) with no gap and no overlap.
func segmentsCoverFile(recs []segRecord, size int64) bool {
	sort.Slice(recs, func(i, j int) bool { return recs[i].Offset < recs[j].Offset })
	var pos int64
	for _, rec := range recs {
		if rec.Offset != pos {
			return false
		}
		pos += int64(rec.Length)
	}
	return pos == size
}

// verifyOutputs checks that every file of the job sits in Staging under its final name with the
// size it had when it was completed. Files that fail are forgotten (so the next pass fetches them
// again) and returned.
func (r *nativeRun) verifyOutputs() []string {
	job := r.job
	var bad []string
	for fi := range job.NZB.Files {
		nf := &job.NZB.Files[fi]
		job.mu.Lock()
		want, known := job.FileSizes[nf.Filename]
		name := job.FinalNames[nf.Filename]
		job.mu.Unlock()
		if known && name != "" {
			st, err := os.Lstat(filepath.Join(job.OutputDir, name))
			if err == nil && st.Mode().IsRegular() && st.Size() == want {
				continue
			}
		}
		bad = append(bad, nf.Filename)
		r.forgetFile(nf)
	}
	return bad
}

// verifyPartial re-reads the already-downloaded segments of a partial file and keeps only those
// whose bytes on disk still match the checksum taken when they were written.
func (r *nativeRun) verifyPartial(nf *nntp.NZBFile, fh *os.File) {
	job := r.job
	type check struct {
		mid string
		seg nntp.NZBSegment
		rec segRecord
		ok  bool
	}
	var checks []check
	job.mu.Lock()
	for _, seg := range nf.Segments {
		if job.DoneSegments[seg.MessageID] {
			rec, ok := job.SegRecords[seg.MessageID]
			checks = append(checks, check{mid: seg.MessageID, seg: seg, rec: rec, ok: ok})
		}
	}
	job.mu.Unlock()
	var buf []byte
	for i := range checks {
		c := &checks[i]
		if !c.ok {
			continue
		}
		if int(c.rec.Length) > cap(buf) {
			buf = make([]byte, c.rec.Length)
		}
		b := buf[:c.rec.Length]
		if n, err := fh.ReadAt(b, c.rec.Offset); n != len(b) || (err != nil && n != len(b)) || crc32.ChecksumIEEE(b) != c.rec.CRC {
			c.ok = false
		}
	}
	job.mu.Lock()
	for _, c := range checks {
		if c.ok {
			continue
		}
		delete(job.DoneSegments, c.mid)
		delete(job.SegRecords, c.mid)
		job.DoneSegCount--
		job.SettledBytes -= c.seg.Bytes
		job.DownloadedBytes -= int64(c.rec.Length)
	}
	if job.DownloadedBytes < 0 {
		job.DownloadedBytes = 0
	}
	job.mu.Unlock()
}

// fileFetch is one NZB file being downloaded into "<name>.part".
type fileFetch struct {
	r            *nativeRun
	nf           *nntp.NZBFile
	fh           *os.File
	tmpPath      string
	finalPath    string // set once the file is complete and renamed
	finalSize    int64
	maxFileBytes int64             // no article may place data beyond what the file's segments could hold
	pending      []nntp.NZBSegment // segments to fetch in this run
	left         atomic.Int32      // of those, how many are not settled yet

	// The first article of a file names it. Articles that arrive earlier wait for it, so an
	// unrelated article arriving first among many cannot decide what the file is called.
	nameFrom  string // Message-ID of the naming article ("" when the name is already known)
	nameReady chan struct{}
	nameOnce  sync.Once

	mu        sync.Mutex
	name      string // file name from the yEnc header, once known
	size      int64  // file size from the yEnc header, once known
	par2      bool
	auxiliary bool
}

func (f *fileFetch) classify() (par2, auxiliary bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.par2, f.auxiliary
}

// segItem is one segment of one file waiting to be fetched.
type segItem struct {
	f   *fileFetch
	seg nntp.NZBSegment
}

func (f *fileFetch) releaseName() { f.nameOnce.Do(func() { close(f.nameReady) }) }

// expectFor returns what the yEnc header of seg must say, waiting for the naming article first.
func (f *fileFetch) expectFor(seg nntp.NZBSegment) func() (string, int64) {
	return func() (string, int64) {
		if seg.MessageID != f.nameFrom {
			select {
			case <-f.nameReady:
			case <-f.r.ctx.Done():
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.name, f.size
	}
}

// belongsToAnotherFile reports whether name is the name of a different file of the job.
func (f *fileFetch) belongsToAnotherFile(name string) bool {
	if name == "" {
		return false
	}
	job := f.r.job
	job.mu.Lock()
	defer job.mu.Unlock()
	for i := range job.NZB.Files {
		other := job.NZB.Files[i].Filename
		if other == f.nf.Filename {
			continue
		}
		if strings.EqualFold(name, other) || strings.EqualFold(name, job.FileNames[other]) {
			return true
		}
	}
	return false
}

func (f *fileFetch) learn(part *nntp.YEncPart) {
	f.mu.Lock()
	newName := f.name == "" && part.Name != ""
	rebudget := false
	if newName {
		f.name = part.Name
		wasPar2, wasAux := f.par2, f.auxiliary
		f.par2 = isPar2Name(part.Name)
		f.auxiliary = isAuxiliaryName(part.Name)
		rebudget = f.par2 != wasPar2 || f.auxiliary != wasAux || isObfuscatedFileName(f.nf.Filename)
	}
	if f.size == 0 && part.FileSize > 0 {
		f.size = part.FileSize
	}
	f.mu.Unlock()
	if newName {
		f.r.job.mu.Lock()
		f.r.job.FileNames[f.nf.Filename] = part.Name
		f.r.job.mu.Unlock()
		if rebudget {
			f.r.loadRepairBudget()
		}
	}
}

// pendingSegments lists the segments of a file that are neither written nor known missing, and
// counts the written ones.
func (r *nativeRun) pendingSegments(nf *nntp.NZBFile) (pending []nntp.NZBSegment, done int) {
	job := r.job
	job.mu.Lock()
	defer job.mu.Unlock()
	for _, seg := range nf.Segments {
		switch {
		case job.DoneSegments[seg.MessageID]:
			done++
		case !job.MissingSegments[seg.MessageID]:
			pending = append(pending, seg)
		}
	}
	return pending, done
}

// openFile gets one NZB file ready for downloading. It returns nil when the file needs no more
// articles (it is then already complete under its final name); ok is false when the run must stop.
func (r *nativeRun) openFile(nf *nntp.NZBFile) (f *fileFetch, ok bool) {
	job := r.job
	tmpPath := filepath.Join(job.OutputDir, nf.Filename+".part")
	st, statErr := os.Lstat(tmpPath)
	partExists := statErr == nil && st.Mode().IsRegular()
	pending, done := r.pendingSegments(nf)
	job.mu.Lock()
	_, finalized := job.FileSizes[nf.Filename]
	name := job.FileNames[nf.Filename]
	job.mu.Unlock()

	if finalized && !partExists {
		// Completed and renamed by an earlier run; the completion check confirms it is still there.
		return nil, true
	}
	if done > 0 && !partExists && !finalized {
		// The file may have been completed and renamed just before a crash, after the last
		// checkpoint. Take it back as a partial file; its recorded segments are verified below.
		job.mu.Lock()
		finalPath := filepath.Join(job.OutputDir, chooseFinalName(job, nf))
		job.mu.Unlock()
		if fst, ferr := os.Lstat(finalPath); ferr == nil && fst.Mode().IsRegular() && os.Rename(finalPath, tmpPath) == nil {
			partExists = true
		}
	}
	if done > 0 && !partExists {
		// Progress was recorded but the partial file is gone: none of it can be trusted.
		r.forgetFile(nf)
		pending, _ = r.pendingSegments(nf)
	}
	fh, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		r.halt(stagingFaultReason(err))
		return nil, false
	}
	if done > 0 && partExists {
		r.verifyPartial(nf, fh)
		pending, _ = r.pendingSegments(nf)
	}
	effName := nf.Filename
	if name != "" {
		effName = name
	}
	f = &fileFetch{
		r: r, nf: nf, fh: fh, tmpPath: tmpPath,
		par2:         isPar2Name(effName),
		auxiliary:    isAuxiliaryName(effName),
		maxFileBytes: int64(len(nf.Segments)) * nntp.MaxArticleBytes,
		name:         name,
		nameReady:    make(chan struct{}),
	}
	if name != "" || len(pending) < 2 {
		f.releaseName()
	} else {
		f.nameFrom = pending[0].MessageID
	}
	f.pending = pending
	f.left.Store(int32(len(pending)))
	r.fhMu.Lock()
	r.opened[f] = struct{}{}
	r.fhMu.Unlock()
	if len(pending) == 0 {
		// Nothing left to fetch (or nothing that can be fetched): complete the file now.
		return nil, r.completeFile(f)
	}
	return f, true
}

func (r *nativeRun) closeFile(f *fileFetch) error {
	r.fhMu.Lock()
	_, open := r.opened[f]
	delete(r.opened, f)
	r.fhMu.Unlock()
	if !open {
		return nil
	}
	return f.fh.Close()
}

// maxSettlingFiles bounds how many completed files wait for the next checkpoint.
const maxSettlingFiles = 64

// completeFile is called once every segment of a file is settled: the file gets its final name
// and waits for the next checkpoint to be flushed and recorded as finished. After a crash in
// between, openFile takes the file back and checks it segment by segment.
func (r *nativeRun) completeFile(f *fileFetch) bool {
	job, nf := r.job, f.nf
	st, statErr := f.fh.Stat()
	if err := errors.Join(statErr, r.closeFile(f)); err != nil {
		r.halt(stagingFaultReason(err))
		return false
	}
	written := st.Size()
	size := written
	f.mu.Lock()
	declared := f.size
	f.mu.Unlock()
	// The articles name the file's real size; an NZB that lists too few of them leaves it short.
	short := declared > 0 && written != declared
	if par2, aux := f.classify(); short && written < declared && declared <= f.maxFileBytes && !par2 && !aux {
		// Bring it to its real length so the recovery set sees the missing tail as damage.
		if err := os.Truncate(f.tmpPath, declared); err != nil {
			r.halt(stagingFaultReason(err))
			return false
		}
		size = declared
	}
	job.mu.Lock()
	finalName := chooseFinalName(job, nf)
	var recs []segRecord
	whole := true
	for _, seg := range nf.Segments {
		if rec, ok := job.SegRecords[seg.MessageID]; ok && job.DoneSegments[seg.MessageID] {
			recs = append(recs, rec)
		} else {
			whole = false
		}
	}
	par2, aux := f.classify()
	if (whole && !short && segmentsCoverFile(recs, written)) || par2 || aux {
		delete(job.DamagedFiles, nf.Filename)
	} else {
		job.DamagedFiles[nf.Filename] = true
	}
	job.FinalNames[nf.Filename] = finalName
	job.mu.Unlock()

	finalPath := filepath.Join(job.OutputDir, finalName)
	if finalPath != f.tmpPath {
		_ = os.Remove(finalPath)
		if err := os.Rename(f.tmpPath, finalPath); err != nil {
			r.halt(stagingFaultReason(err))
			return false
		}
	}
	f.finalPath, f.finalSize = finalPath, size
	r.fhMu.Lock()
	r.settling = append(r.settling, f)
	crowded := len(r.settling) >= maxSettlingFiles
	r.fhMu.Unlock()
	if crowded {
		r.checkpoint()
	}
	return true
}

// settle records completed files whose final renamed paths are present with the expected size.
// Avoiding per-volume fsync/F_FULLFSYNC prevents drive-wide write-cache stalls while workers stream;
// verifyOutputs, PAR2, and archive CRCs catch any truncated or corrupt payload after a power cut.
func (r *nativeRun) settle() {
	r.fhMu.Lock()
	files := r.settling
	r.settling = nil
	r.fhMu.Unlock()
	for _, f := range files {
		st, err := os.Lstat(f.finalPath)
		if err != nil || !st.Mode().IsRegular() || st.Size() != f.finalSize {
			continue
		}
		r.job.mu.Lock()
		r.job.FileSizes[f.nf.Filename] = f.finalSize
		for _, seg := range f.nf.Segments {
			delete(r.job.SegRecords, seg.MessageID)
		}
		r.job.mu.Unlock()
	}
}

// downloadFiles fetches every unfinished file of the job. Workers take segments in NZB order and
// move on to the next file without waiting for the current one to be completed, so connections
// never sit idle between files. It returns false when the run must stop.
func (r *nativeRun) downloadFiles() bool {
	defer func() {
		// Whatever is still open was interrupted: keep the partial files for the next run.
		r.fhMu.Lock()
		left := make([]*fileFetch, 0, len(r.opened))
		for f := range r.opened {
			left = append(left, f)
		}
		r.fhMu.Unlock()
		for _, f := range left {
			_ = r.closeFile(f)
		}
		r.checkpoint()
	}()

	work := make(chan segItem, r.workers)
	var handedBack []segItem
	var backMu sync.Mutex
	handBack := func(it segItem) {
		backMu.Lock()
		handedBack = append(handedBack, it)
		backMu.Unlock()
	}

	feederOK := true
	feed := func() {
		defer close(work)
		for fi := range r.job.NZB.Files {
			if r.ctx.Err() != nil {
				return
			}
			f, ok := r.openFile(&r.job.NZB.Files[fi])
			if !ok {
				feederOK = false
				return
			}
			if f == nil {
				continue
			}
			for _, seg := range f.pending {
				select {
				case work <- segItem{f: f, seg: seg}:
				case <-r.ctx.Done():
					return
				}
			}
		}
	}
	runWorkers := func(n int, src <-chan segItem) {
		var wg sync.WaitGroup
		for w := 0; w < n; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for it := range src {
					if r.ctx.Err() != nil {
						continue // drain so the feeder is never left blocked
					}
					settled, carryOn := it.f.fetchOne(it.seg)
					if settled {
						if it.f.left.Add(-1) == 0 {
							r.completeFile(it.f)
						}
						continue
					}
					if carryOn {
						handBack(it)
						return
					}
				}
			}()
		}
		wg.Wait()
	}

	go feed()
	runWorkers(r.workers, work)
	for it := range work {
		handBack(it) // every worker left early; keep what the feeder still had to offer
	}
	// Segments handed back by workers that could not get a connection are fetched by the
	// connections that do work.
	for {
		if kind, _ := r.stopped(); kind != stopNone || r.ctx.Err() != nil || !feederOK {
			return false
		}
		backMu.Lock()
		retry := handedBack
		handedBack = nil
		backMu.Unlock()
		if len(retry) == 0 {
			break
		}
		again := make(chan segItem, len(retry))
		for _, it := range retry {
			again <- it
		}
		close(again)
		n := r.workers
		if len(retry) < n {
			n = len(retry)
		}
		runWorkers(n, again)
		for it := range again {
			handBack(it)
		}
	}
	// A file is only left open here when some of its segments were never offered to a worker.
	r.fhMu.Lock()
	unfinished := len(r.opened)
	r.fhMu.Unlock()
	return unfinished == 0
}

func (f *fileFetch) backoff(try int) bool {
	t := time.NewTimer(f.r.tune.retryBackoff * time.Duration(try))
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-f.r.ctx.Done():
		return false
	}
}

// fetchOne tries to settle one segment (written, or recorded as missing). carryOn is false when
// the run was halted or cancelled. settled false with carryOn true means this worker could not
// get a connection while others deliver: the segment is handed back and the worker leaves.
func (f *fileFetch) fetchOne(seg nntp.NZBSegment) (settled, carryOn bool) {
	r := f.r
	naming := seg.MessageID == f.nameFrom
	if naming {
		// Whatever happens to the naming article, the articles waiting for it must go on.
		defer f.releaseName()
	}
	expect := f.expectFor(seg)
	for try := 1; ; try++ {
		okBefore := r.okSegments.Load()
		part, outcome, gone, mainGone, ferr := r.fetchArticle(seg, expect, f.belongsToAnotherFile, f.maxFileBytes)
		if r.ctx.Err() != nil {
			return false, false
		}
		switch outcome {
		case segOK:
			f.learn(part)
			if !r.writeSegment(f.fh, seg, part) {
				return false, false
			}
			return true, true
		case segMissing:
			par2, aux := f.classify()
			r.recordMissing(seg, par2, aux)
			return true, r.ctx.Err() == nil
		case segAuthFailed:
			if r.okSegments.Load() == okBefore && !r.deliveredRecently() {
				r.halt(stopProviderAuth, "Paused: "+nntp.FriendlyError(ferr)+" Press Resume once it is fixed.")
				return false, false
			}
			// The same account is delivering articles, so the refusal is about its connections.
		}
		// The provider could not be asked properly. Ask again a few times before deciding.
		if try < r.tune.providerTries {
			if !f.backoff(try) {
				return false, false
			}
			continue
		}
		// A provider that answered "gone" while another could not be asked is an outage, not a
		// missing article: only every provider answering settles that, or a backup staying away
		// through all retries.
		othersWork := r.okSegments.Load() > okBefore
		switch outcome {
		case segAuthFailed:
			if othersWork || r.deliveredRecently() {
				return false, true
			}
			r.halt(stopProviderAuth, "Paused: "+nntp.FriendlyError(ferr)+" Press Resume once it is fixed.")
		case segConnLimit:
			if othersWork {
				return false, true
			}
			if mainGone {
				return f.waitForBackup(seg, ferr)
			}
			r.halt(stopProviderLimit, "Paused: "+nntp.FriendlyError(ferr)+" Your progress is saved and Vibarr will try again automatically.")
		case segUnreachable:
			if othersWork {
				return false, true
			}
			if mainGone {
				return f.waitForBackup(seg, ferr)
			}
			r.halt(stopProviderDown, "Paused: "+nntp.FriendlyError(ferr)+" Your progress is saved and Vibarr will try again automatically.")
		default: // segTransient
			if othersWork && !gone || r.providerDelivers(gone) {
				// Other articles arrive fine, so this one is the problem.
				par2, aux := f.classify()
				r.recordMissing(seg, par2, aux)
				return true, r.ctx.Err() == nil
			}
			if mainGone {
				if othersWork {
					return false, true
				}
				return f.waitForBackup(seg, ferr)
			}
			r.halt(stopProviderDown, "Paused: "+nntp.FriendlyError(ferr)+" Your progress is saved and Vibarr will try again automatically.")
		}
		return false, false
	}
}

// waitForBackup handles an article the main provider does not have while a backup cannot be asked.
// The backup gets every automatic retry of the job to come back; then the article is missing.
func (f *fileFetch) waitForBackup(seg nntp.NZBSegment, ferr error) (settled, carryOn bool) {
	r := f.r
	if r.ctx.Err() != nil {
		return false, false
	}
	r.job.mu.Lock()
	waitOver := r.backupGivenUp.Load() || r.job.autoRetries >= maxOutageRetries(r.tune)
	if waitOver {
		// Articles that still arrive reset the count, so the rest of this run remembers it.
		r.backupGivenUp.Store(true)
		// These waits also gave a new post time to spread, so that is not waited for again.
		r.job.propagationRetried = true
	}
	r.job.mu.Unlock()
	if !waitOver {
		r.halt(stopBackupDown, "Paused: "+nntp.FriendlyError(ferr)+" Your progress is saved and Vibarr will try again automatically.")
		return false, false
	}
	par2, aux := f.classify()
	r.recordMissing(seg, par2, aux)
	return true, r.ctx.Err() == nil
}

// recentDeliveryWindow is how long after the last written article a sign-in refusal is still
// read as the account running out of connections rather than as wrong credentials.
const recentDeliveryWindow = 30 * time.Second

func (r *nativeRun) deliveredRecently() bool {
	last := r.lastDelivered.Load()
	window := r.tune.recentDelivery
	if window <= 0 {
		window = recentDeliveryWindow
	}
	return last > 0 && time.Since(time.Unix(0, last)) < window
}

// providerDelivers asks for an article this job already downloaded, to tell a provider that is
// down from a single article that cannot be transferred. With every set, each provider must deliver.
func (r *nativeRun) providerDelivers(every bool) bool {
	known := ""
	r.job.mu.Lock()
	for mid := range r.job.DoneSegments {
		known = mid
		break
	}
	r.job.mu.Unlock()
	if known == "" {
		return false
	}
	for _, pool := range r.pools {
		_, err := pool.FetchBody(r.ctx, known)
		if err == nil && !every {
			return true
		}
		if err != nil && every {
			return false
		}
	}
	return every
}

// noteConnectionLimit tells the user when the provider allows fewer connections than configured.
func (r *nativeRun) noteConnectionLimit() {
	for _, pool := range r.pools {
		configured, allowed := pool.Limits()
		if allowed == 0 || allowed >= configured {
			continue
		}
		notice := fmt.Sprintf("your provider only allows %d of the %d connections set, so Vibarr is using %d (lower Max Simultaneous Connections to %d under Settings → Downloaders to match)",
			allowed, configured, allowed, allowed)
		r.job.mu.Lock()
		r.job.Notice = notice
		r.job.mu.Unlock()
		return
	}
}

// fetchArticle asks each provider in turn for one article and classifies the combined answer.
// gone reports that at least one provider answered that it does not have a usable copy, mainGone
// that the first (preferred) provider did.
func (r *nativeRun) fetchArticle(seg nntp.NZBSegment, expect func() (string, int64), elsewhere func(string) bool, maxFileBytes int64) (part *nntp.YEncPart, outcome segOutcome, gone, mainGone bool, err error) {
	var definitive, auth, limit, unreach int
	var authErr, limitErr, unreachErr, lastErr error
	for i, pool := range r.pools {
		if i == 1 {
			mainGone = definitive > 0
		}
		body, ferr := pool.FetchBody(r.ctx, seg.MessageID)
		if ferr != nil {
			if r.ctx.Err() != nil {
				return nil, segTransient, false, false, ferr
			}
			lastErr = ferr
			switch {
			case errors.Is(ferr, nntp.ErrArticleNotFound), errors.Is(ferr, nntp.ErrTooLarge):
				definitive++
			case errors.Is(ferr, nntp.ErrAuthFailed):
				auth++
				authErr = ferr
			case errors.Is(ferr, nntp.ErrTooManyConns):
				limit++
				limitErr = ferr
			case errors.Is(ferr, nntp.ErrServerUnreachable):
				unreach++
				unreachErr = ferr
			}
			continue
		}
		decoded, derr := nntp.DecodeYEnc(body)
		if derr != nil {
			definitive++ // damaged article: try the next provider
			continue
		}
		name, size := expect()
		if nntp.ValidateYEncSegment(decoded, seg.Number, name, size) != nil {
			definitive++ // an unrelated article answered under this Message-ID
			continue
		}
		if name != "" && !strings.EqualFold(decoded.Name, name) && elsewhere != nil && elsewhere(decoded.Name) {
			definitive++ // an article of another file of this job
			continue
		}
		if segmentOffset(decoded)+int64(len(decoded.Data)) > maxFileBytes {
			definitive++ // claims a position no file of this size could have
			continue
		}
		return decoded, segOK, false, false, nil
	}
	gone = definitive > 0
	switch {
	case definitive == len(r.pools):
		return nil, segMissing, true, true, nil
	case auth > 0 && auth+definitive == len(r.pools):
		return nil, segAuthFailed, gone, mainGone, authErr
	case limit > 0 && auth+limit+definitive == len(r.pools):
		return nil, segConnLimit, gone, mainGone, limitErr
	case unreach > 0 && auth+limit+unreach+definitive == len(r.pools):
		return nil, segUnreachable, gone, mainGone, unreachErr
	}
	return nil, segTransient, gone, mainGone, lastErr
}

func segmentOffset(part *nntp.YEncPart) int64 {
	if part.Part > 0 && part.Begin > 0 {
		return part.Begin - 1
	}
	return 0
}

// writeSegmentAt writes article bytes to Staging. Tests replace it to make the drive fail.
var writeSegmentAt = func(fh *os.File, p []byte, off int64) (int, error) { return fh.WriteAt(p, off) }

// writeSegment stores one decoded article at its position and records it as done.
func (r *nativeRun) writeSegment(fh *os.File, seg nntp.NZBSegment, part *nntp.YEncPart) bool {
	r.e.throttle(r.ctx, len(part.Data))
	if r.ctx.Err() != nil {
		return false
	}
	offset := segmentOffset(part)
	if _, err := writeSegmentAt(fh, part.Data, offset); err != nil {
		r.halt(stagingFaultReason(err))
		return false
	}
	r.sessionBytes.Add(int64(len(part.Data)))
	r.okSegments.Add(1)
	r.lastDelivered.Store(time.Now().UnixNano())

	job := r.job
	job.mu.Lock()
	if !job.DoneSegments[seg.MessageID] {
		job.DoneSegments[seg.MessageID] = true
		job.DoneSegCount++
		job.DownloadedBytes += int64(len(part.Data))
		job.SettledBytes += seg.Bytes
	}
	job.SegRecords[seg.MessageID] = segRecord{Offset: offset, Length: uint32(len(part.Data)), CRC: part.CRC32}
	job.autoRetries = 0
	job.mu.Unlock()
	if r.e.providerOutageActive.Load() {
		r.e.resetProviderBackoff()
	}
	if r.e.diskBrakeStrikes.Load() != 0 {
		r.e.diskBrakeStrikes.Store(0)
	}
	return true
}

// maxOutageRetries is how many automatic retries in a row follow a provider problem.
func maxOutageRetries(tune nativeTuning) int {
	if tune.maxProviderRetries > 0 {
		return tune.maxProviderRetries
	}
	return len(tune.autoResume)
}

// autoResumeDelay is the wait before the given automatic retry (1 is the first); 0 means none.
func autoResumeDelay(tune nativeTuning, retry int) time.Duration {
	if len(tune.autoResume) == 0 {
		return 0
	}
	return tune.autoResume[min(retry, len(tune.autoResume))-1]
}

// handleProviderOutage backs off the whole engine on a provider outage so other queued jobs do not
// hammer the dead provider, and parks the queue after maxProviderRetries so outages cannot retry forever.
func (e *nativeUsenetEngine) handleProviderOutage(job *nativeUsenetJob, reason string, tune nativeTuning) {
	maxRetries := maxOutageRetries(tune)
	e.mu.Lock()
	e.providerBackoffStep++
	step := e.providerBackoffStep
	var delay time.Duration
	if step <= maxRetries && len(tune.autoResume) > 0 {
		delay = autoResumeDelay(tune, step)
		e.providerBackoffUntil = time.Now().Add(delay)
		e.providerOutageActive.Store(true)
		e.mu.Unlock()
		e.pauseJob(job, reason, delay, "download.provider_paused")
		// The main provider was out as well, so this try does not count as waiting for a backup.
		job.mu.Lock()
		job.autoRetries = 0
		job.mu.Unlock()
		return
	}
	// Automatic retries exhausted: clear the retry window and park every remaining queued job for manual Resume.
	e.providerBackoffUntil = time.Time{}
	e.providerOutageActive.Store(false)
	others := make([]*nativeUsenetJob, 0, len(e.queue))
	for _, j := range e.queue {
		if j != job {
			others = append(others, j)
		}
	}
	e.mu.Unlock()

	finalReason := "Paused: your Usenet provider stayed unreachable after repeated automatic retries. Check your provider settings or connection, then press Resume."
	e.pauseJob(job, finalReason, 0, "download.provider_paused")
	for _, other := range others {
		other.mu.Lock()
		park := !other.removed && (other.State == nativeStateQueued || (other.Paused && !other.autoResumeAt.IsZero()))
		if park {
			other.Paused = true
			other.State = nativeStatePaused
			other.SpeedKBps = 0
			other.PauseReason = finalReason
			other.autoResumeAt = time.Time{}
		}
		other.mu.Unlock()
		if park {
			e.persistJob(context.Background(), other, nil)
		}
	}
}

// failDeadRelease fails a job whose release cannot be completed and deletes its partial files at
// once: nothing in them is of use to a retry.
func (e *nativeUsenetEngine) failDeadRelease(job *nativeUsenetJob, reason string) {
	job.mu.Lock()
	dir, id := job.OutputDir, job.ExternalID
	job.mu.Unlock()
	// The files go before the failure is listed, so a failed job never shows with a folder.
	e.finishJobThen(job, true, reason, func() {
		if jobFolderOwner(dir) == id {
			e.removeJobFolder(context.Background(), dir)
		}
	})
}
