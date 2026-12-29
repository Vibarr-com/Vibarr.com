package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
)

func (e *Engine) hasQueuedTranscodes(ctx context.Context) bool {
	if e.transcoder == nil || e.dbm == nil || e.dbm.Main == nil {
		return false
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	var one int
	err := e.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT 1 FROM jobs WHERE kind = 'media.transcode' AND state = 'queued' AND run_after <= ? LIMIT 1",
		now,
	).Scan(&one)
	return err == nil && one == 1
}

func (e *Engine) runTranscodeLane(ctx context.Context) {
	safely("transcode", func() { e.ReconcileTranscodesOnBoot(ctx) })
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if e.IsPaused() || !e.readSettingBool(ctx, "module_converter", true) || !e.hasQueuedTranscodes(ctx) {
				continue
			}
			// Multi-GPU parallel dispatch: spawn up to enabled GPU worker pool capacity.
			inv := media.LoadGPUInventory(ctx, e.dbm)
			maxParallel := inv.TotalWorkers
			if maxParallel < 1 {
				maxParallel = 1
			}
			if maxParallel > 8 {
				maxParallel = 8
			}
			e.tcParallel.Store(int32(maxParallel))
			free := maxParallel - int(e.tcInflight.Load())
			for i := 0; i < free; i++ {
				e.tcInflight.Add(1)
				e.lanes.Add(1)
				go func() {
					defer e.lanes.Done()
					defer e.tcInflight.Add(-1)
					safely("transcode", func() { e.drainTranscodes(ctx) })
				}()
			}
		}
	}
}

// drainTranscodes keeps one worker converting until the queue has nothing ready, so a batch of short
// jobs is not held up waiting for the next lane wakeup between every two files. The worker steps down
// early when the allowed number of workers was lowered underneath it.
func (e *Engine) drainTranscodes(ctx context.Context) {
	for ctx.Err() == nil && e.ProcessOneTranscode(ctx) {
		if limit := e.tcParallel.Load(); limit > 0 && e.tcInflight.Load() > limit {
			return
		}
	}
}

// pickGPUSlotFromInventory finds an enabled, available GPU/CPU worker slot supporting hwRequest and videoCodec.
// Returns (selectedDevice, gotFreeSlot, hasAnyEligibleDevice) so callers know whether to defer (all eligible busy)
// vs fall back cleanly when no enabled GPU supports that codec (e.g. AV1 on a non-AV1 GPU).
func pickGPUSlotFromInventory(inv media.GPUInventoryResponse, busy map[string]int, hwRequest media.HWFamily, videoCodec string) (media.GPUDevice, bool, bool) {
	// Stream-copy presets (e.g. audio remux, track stripping) never use a GPU encoder,
	// so they must not reserve or wait behind hardware GPU slots.
	if strings.EqualFold(strings.TrimSpace(videoCodec), "copy") {
		return media.GPUDevice{}, false, false
	}
	polMap := map[string]media.GPUWorkerPolicy{}
	for _, p := range inv.Policies {
		polMap[p.DeviceID] = p
	}
	hasEligible := false
	for _, g := range inv.GPUs {
		if !g.Available {
			continue
		}
		pol, ok := polMap[g.ID]
		if !ok || !pol.Enabled {
			continue
		}
		if hwRequest != "" && hwRequest != media.HWAuto && g.Backend != hwRequest {
			continue
		}
		if !g.SupportsCodec(videoCodec) {
			continue
		}
		hasEligible = true
		limit := pol.MaxWorkers
		if limit < 1 {
			limit = 1
		}
		if g.Backend == media.HWVideoToolbox && limit > 2 {
			limit = 2
		}
		if busy[g.ID] < limit {
			return g, true, true
		}
	}
	return media.GPUDevice{}, false, hasEligible
}

// acquireGPUSlot reserves one available enabled GPU worker slot from LoadGPUInventory matching hwRequest and videoCodec.
func (e *Engine) acquireGPUSlot(ctx context.Context, hwRequest media.HWFamily, videoCodec string) (media.GPUDevice, bool, bool) {
	inv := media.LoadGPUInventory(ctx, e.dbm)
	e.tcMu.Lock()
	defer e.tcMu.Unlock()
	if e.tcSlotBusy == nil {
		e.tcSlotBusy = map[string]int{}
	}
	g, ok, hasEligible := pickGPUSlotFromInventory(inv, e.tcSlotBusy, hwRequest, videoCodec)
	if ok {
		e.tcSlotBusy[g.ID]++
	}
	return g, ok, hasEligible
}

func (e *Engine) releaseGPUSlot(deviceID string) {
	if deviceID == "" {
		return
	}
	e.tcMu.Lock()
	defer e.tcMu.Unlock()
	if e.tcSlotBusy[deviceID] > 1 {
		e.tcSlotBusy[deviceID]--
	} else {
		delete(e.tcSlotBusy, deviceID)
	}
}

// ReconcileTranscodesOnBoot marks interrupted running transcode_jobs failed (no surprise multi-hour reruns),
// stops encoders a hard-killed server left behind, removes their temp files and settles half-finished replaces.
func (e *Engine) ReconcileTranscodesOnBoot(ctx context.Context) {
	if e.transcoder == nil {
		return
	}
	if e.dbm != nil && e.dbm.Main != nil {
		var hasAny int
		if e.dbm.ReadMain().QueryRowContext(ctx, "SELECT 1 FROM transcode_jobs LIMIT 1").Scan(&hasAny) != nil {
			return
		}
	}
	mediaDir := e.readSettingString(ctx, "media_dir", config.DefaultMediaDir())
	e.restoreStrandedBackups(ctx, mediaDir)
	stale, err := e.transcoder.FailStaleRunningOnBoot(ctx)
	if err != nil || len(stale) == 0 {
		return
	}
	type interrupted struct {
		row    media.TranscodeJob
		srcAbs string
		temps  []string
	}
	found := make([]interrupted, 0, len(stale))
	allTemps := []string{}
	for _, tj := range stale {
		if tj.JobID > 0 {
			_ = e.queue.FailStaleBootJob(ctx, tj.JobID, "interrupted by restart, re-queue from UI")
		}
		if mediaDir == "" {
			continue
		}
		srcAbs, err := player.SafeResolve(mediaDir, tj.RelPath)
		if err != nil {
			continue
		}
		it := interrupted{row: tj, srcAbs: srcAbs}
		dir := filepath.Dir(srcAbs)
		stem := strings.TrimSuffix(filepath.Base(srcAbs), filepath.Ext(srcAbs))
		privDir := filepath.Join(dir, fmt.Sprintf(".vibarr-tc-%d", tj.ID))
		for _, ext := range []string{".mp4", ".mkv"} {
			it.temps = append(it.temps,
				filepath.Join(dir, fmt.Sprintf(".%s.vibarr.tmp.%d%s", stem, tj.ID, ext)),
				filepath.Join(privDir, fmt.Sprintf(".%s.vibarr.tmp.%d%s", stem, tj.ID, ext)),
			)
		}
		allTemps = append(allTemps, it.temps...)
		found = append(found, it)
	}
	// An encoder that outlived the server must be gone before its temp file is removed, or it keeps
	// burning CPU and disk on a file that no longer has a name.
	if n := media.KillOrphanedEncoders(ctx, allTemps); n > 0 {
		slog.Warn("stopped encoders left running by an interrupted server", "count", n)
	}
	for _, it := range found {
		tempLeft := false
		for _, tmp := range it.temps {
			if _, err := os.Lstat(tmp); err == nil {
				tempLeft = true
			}
			_ = os.Remove(tmp)
		}
		_ = os.Remove(filepath.Join(filepath.Dir(it.srcAbs), fmt.Sprintf(".vibarr-tc-%d", it.row.ID)))
		bakAbs := it.srcAbs + media.BackupSuffix
		if _, bakErr := os.Lstat(bakAbs); bakErr != nil {
			continue
		}
		srcInfo, srcErr := os.Stat(it.srcAbs)
		switch {
		case os.IsNotExist(srcErr):
			if outInfo, ok := renamedOutputInPlace(mediaDir, it.row, tempLeft); ok {
				// Both renames of a replace that changed the file name finished; only the backup removal was missed.
				_ = os.Remove(bakAbs)
				_ = e.transcoder.MarkRecoveredCompleted(ctx, it.row.ID, it.row.OutputRelPath, it.row.EncoderUsed, outInfo.Size())
				_ = e.transcoder.UpdateLibraryPaths(ctx, it.row.RelPath, it.row.OutputRelPath, outInfo.Size())
				continue
			}
			// The crash hit after the original was set aside: put it back.
			_ = os.Rename(bakAbs, it.srcAbs)
		case srcErr == nil && !tempLeft && it.row.ReplaceOriginal && sameRelPath(it.row.OutputRelPath, it.row.RelPath):
			// Both renames of an in-place replace finished and only the backup removal was missed: the file
			// at the source path is the verified conversion, so the job is done and the backup is spare.
			_ = os.Remove(bakAbs)
			_ = e.transcoder.MarkRecoveredCompleted(ctx, it.row.ID, it.row.OutputRelPath, it.row.EncoderUsed, srcInfo.Size())
			_ = e.transcoder.UpdateLibraryPaths(ctx, it.row.RelPath, it.row.OutputRelPath, srcInfo.Size())
		}
	}
}

// renamedOutputInPlace returns the placed output of an interrupted replace whose output has a different name
// than its source. No temp left means the verified temp was already renamed to the output name; a pre-existing
// file at that name fails the job before encoding starts.
func renamedOutputInPlace(mediaDir string, row media.TranscodeJob, tempLeft bool) (os.FileInfo, bool) {
	if tempLeft || !row.ReplaceOriginal || row.OutputRelPath == "" || sameRelPath(row.OutputRelPath, row.RelPath) {
		return nil, false
	}
	outAbs, err := player.SafeResolve(mediaDir, row.OutputRelPath)
	if err != nil {
		return nil, false
	}
	info, err := os.Lstat(outAbs)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, false
	}
	return info, true
}

func sameRelPath(a, b string) bool {
	return a != "" && filepath.ToSlash(filepath.Clean(a)) == filepath.ToSlash(filepath.Clean(b))
}

// restoreStrandedBackups puts an original back when an earlier replace failed after setting it aside and
// could not undo that. Only files named by this install's own failed jobs are touched.
func (e *Engine) restoreStrandedBackups(ctx context.Context, mediaDir string) {
	if mediaDir == "" {
		return
	}
	rels, err := e.transcoder.StrandedBackupPaths(ctx)
	if err != nil {
		return
	}
	for _, rel := range rels {
		srcAbs, err := player.SafeResolve(mediaDir, rel)
		if err != nil {
			continue
		}
		bakAbs := srcAbs + media.BackupSuffix
		if _, err := os.Lstat(bakAbs); err != nil {
			continue
		}
		if _, err := os.Lstat(srcAbs); os.IsNotExist(err) {
			if os.Rename(bakAbs, srcAbs) == nil {
				slog.Warn("restored an original that a failed conversion had left as a backup", "rel_path", rel)
			}
		}
	}
}

// ProcessOneTranscode claims and executes one hardware-accelerated ffmpeg transcode on a dedicated single-concurrency lane.
func (e *Engine) ProcessOneTranscode(ctx context.Context) bool {
	if e.transcoder == nil || e.IsPaused() {
		return false
	}
	job, err := e.queue.ClaimNextKinds(ctx, 900, "media.transcode")
	if err != nil || job == nil {
		return false
	}

	requeueDeferred := func(delay time.Duration, reason string) {
		reqCtx, reqCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer reqCancel()
		_ = e.queue.RequeueAfterWithLease(reqCtx, job.ID, job.LeaseToken, delay, reason)
	}

	if e.Snapshot().LowDiskBrakeOn {
		requeueDeferred(30*time.Minute, "deferred: low disk safety brake active")
		return true
	}

	origin, _ := job.Payload["origin"].(string)
	if origin != "api.transcodes" {
		_ = e.queue.FailTerminalWithLease(ctx, job.ID, job.LeaseToken, "rejected transcode job without trusted api.transcodes origin")
		e.bumpFailed()
		return true
	}

	tcID := payloadInt64(job.Payload, "transcode_id")
	row, err := e.transcoder.Load(ctx, tcID)
	if err != nil || row.State != "queued" {
		_ = e.queue.CompleteWithLease(ctx, job.ID, job.LeaseToken)
		return true
	}

	failBoth := func(msg string) {
		termCtx, termCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer termCancel()
		_ = e.transcoder.MarkFailed(termCtx, row.ID, msg)
		_ = e.queue.FailTerminalWithLease(termCtx, job.ID, job.LeaseToken, msg)
		e.bumpFailed()
		slog.Warn("transcode failed", "id", row.ID, "preset", row.PresetID, "file", row.RelPath, "error", msg)
		if e.bus != nil {
			_, _ = e.bus.Publish(termCtx, "media.transcode_failed", map[string]any{"id": row.ID, "rel_path": row.RelPath, "error": msg}, "transcode", strconv.FormatInt(row.ID, 10))
		}
	}

	mediaDir := e.readSettingString(ctx, "media_dir", config.DefaultMediaDir())
	if mediaDir == "" {
		failBoth("media_dir is not configured")
		return true
	}
	srcAbs, err := player.SafeResolve(mediaDir, row.RelPath)
	if err != nil {
		failBoth("source path rejected: " + err.Error())
		return true
	}
	srcInfo, err := os.Stat(srcAbs)
	if err != nil || !srcInfo.Mode().IsRegular() || !player.IsVideoExt(filepath.Ext(srcAbs)) {
		failBoth("source file missing or not a regular video file")
		return true
	}
	// Track numbers picked for one file mean other tracks in the file that replaced it.
	if named := len(row.AudioStreams) + len(row.SubtitleStreams); named > 0 && row.SizeBeforeBytes > 0 && srcInfo.Size() != row.SizeBeforeBytes {
		failBoth("the file changed since it was queued; inspect it again and pick the tracks to keep")
		return true
	}

	preset, ok := media.ResolvePreset(ctx, e.dbm, row.PresetID)
	if !ok {
		failBoth("unknown preset: " + row.PresetID)
		return true
	}
	srcInspect, err := media.InspectFileWithBin(ctx, e.runner.FFprobe, srcAbs, row.RelPath, "")
	if err != nil {
		failBoth("source inspect failed: " + err.Error())
		return true
	}

	// Guard against two parallel GPU workers touching the same source or target file simultaneously.
	srcKey := strings.ToLower(row.RelPath)
	e.tcMu.Lock()
	if e.tcActivePaths == nil {
		e.tcActivePaths = map[string]struct{}{}
	}
	if _, busy := e.tcActivePaths[srcKey]; busy {
		e.tcMu.Unlock()
		requeueDeferred(30*time.Second, "deferred: another worker is already transcoding this file")
		return true
	}
	e.tcActivePaths[srcKey] = struct{}{}
	e.tcMu.Unlock()
	defer func() {
		e.tcMu.Lock()
		delete(e.tcActivePaths, srcKey)
		e.tcMu.Unlock()
	}()

	caps := media.DetectHardware(ctx)
	hwReq := media.HWFamily(row.HWRequest)
	gpuSlot, gotSlot, hasEligibleSlot := e.acquireGPUSlot(ctx, hwReq, preset.VideoCodec)
	if gotSlot {
		defer e.releaseGPUSlot(gpuSlot.ID)
	} else if hasEligibleSlot && hwReq != media.HWSoftware {
		requeueDeferred(20*time.Second, "deferred: all GPU worker slots busy")
		return true
	}
	selectFamily := hwReq
	if gotSlot && (hwReq == "" || hwReq == media.HWAuto) {
		selectFamily = gpuSlot.Backend
	}
	hwSel, err := media.SelectEncoder(caps, selectFamily, preset.VideoCodec)
	if err != nil {
		failBoth(err.Error())
		return true
	}
	if gotSlot {
		hwSel.DeviceID = gpuSlot.ID
		hwSel.DeviceIndex = gpuSlot.Index
		if gpuSlot.Backend == media.HWVAAPI || gpuSlot.Backend == media.HWQSV {
			hwSel.VAAPIDevice = gpuSlot.DevicePath
		}
	}

	srcDir := filepath.Dir(srcAbs)
	stem := strings.TrimSuffix(filepath.Base(srcAbs), filepath.Ext(srcAbs))
	outExt := ".mp4"
	if preset.Container == "mkv" || (preset.Container == "same" && (strings.EqualFold(filepath.Ext(srcAbs), ".mkv") || strings.EqualFold(filepath.Ext(srcAbs), ".webm"))) {
		outExt = ".mkv"
	}

	// Stage encode inside a private 0700 directory on the same filesystem so another user with
	// write access to srcDir cannot unlink/symlink-swap the temp file before ffmpeg opens it.
	tmpDir := filepath.Join(srcDir, fmt.Sprintf(".vibarr-tc-%d", row.ID))
	_ = os.RemoveAll(tmpDir)
	if err := os.Mkdir(tmpDir, 0o700); err != nil {
		failBoth("cannot create private temp dir: " + err.Error())
		return true
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tmpAbs := filepath.Join(tmpDir, fmt.Sprintf(".%s.vibarr.tmp.%d%s", stem, row.ID, outExt))
	// Pre-create temp file with O_EXCL to refuse existing files or symlinks. It becomes the library
	// file, so it gets the normal mode for new files; the 0700 folder keeps it private until then.
	tf, err := os.OpenFile(tmpAbs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		failBoth("cannot create exclusive temp file: " + err.Error())
		return true
	}
	tfInfo, statErr := tf.Stat()
	_ = tf.Close()
	if statErr != nil {
		failBoth("cannot stat exclusive temp file: " + statErr.Error())
		return true
	}
	defer func() { _ = os.Remove(tmpAbs) }()

	verifyTmpUnchanged := func() error {
		cur, lerr := os.Lstat(tmpAbs)
		if lerr != nil {
			return fmt.Errorf("temp output disappeared: %w", lerr)
		}
		if !cur.Mode().IsRegular() || !os.SameFile(tfInfo, cur) {
			return errors.New("temp output was replaced unexpectedly; refusing to continue")
		}
		return nil
	}

	isSample := row.SampleDurationSec > 0
	replaceOrig := row.ReplaceOriginal && !isSample
	opts := media.TranscodeOptions{
		Source:            srcInspect,
		AudioIndexes:      row.AudioStreams,
		SubtitleIndexes:   row.SubtitleStreams,
		SampleStartSec:    row.SampleStartSec,
		SampleDurationSec: row.SampleDurationSec,
	}
	args, plan, err := media.BuildFFmpegArgs(preset, hwSel, srcAbs, tmpAbs, opts)
	if err != nil {
		failBoth("plan build failed: " + err.Error())
		return true
	}

	finalAbs, finalRel, err := chooseFinalPath(mediaDir, srcDir, stem, plan.OutExt, replaceOrig, isSample)
	if err != nil {
		failBoth(err.Error())
		return true
	}

	outKey := strings.ToLower(finalRel)
	if outKey != srcKey {
		e.tcMu.Lock()
		if _, busy := e.tcActivePaths[outKey]; busy {
			e.tcMu.Unlock()
			requeueDeferred(30*time.Second, "deferred: another worker is already targeting this output file")
			return true
		}
		e.tcActivePaths[outKey] = struct{}{}
		e.tcMu.Unlock()
		defer func() {
			e.tcMu.Lock()
			delete(e.tcActivePaths, outKey)
			e.tcMu.Unlock()
		}()
	}

	if replaceOrig {
		if err := media.ReplaceConflict(srcAbs, plan.OutExt); err != nil {
			failBoth(err.Error())
			return true
		}
	}

	runCtx, cancelCause := context.WithCancelCause(ctx)
	e.tcMu.Lock()
	if e.IsPaused() {
		e.tcMu.Unlock()
		cancelCause(ErrMaintenancePause)
		requeueDeferred(0, "paused for server maintenance; it will resume automatically")
		return true
	}
	e.tcRunning[row.ID] = cancelCause
	e.tcMu.Unlock()
	defer func() {
		cancelCause(nil)
		e.tcMu.Lock()
		delete(e.tcRunning, row.ID)
		e.tcMu.Unlock()
	}()

	if err := e.transcoder.MarkRunning(runCtx, row.ID, plan.Encoder, finalRel); err != nil {
		if errors.Is(err, media.ErrNotQueued) {
			termCtx, termCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer termCancel()
			_ = e.queue.CompleteWithLease(termCtx, job.ID, job.LeaseToken)
			return true
		}
		cause := context.Cause(runCtx)
		if errors.Is(cause, ErrUserCancelled) {
			termCtx, termCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer termCancel()
			_, _ = e.transcoder.MarkCancelled(termCtx, row.ID)
			_ = e.queue.Cancel(termCtx, job.ID)
			return true
		}
		if ctx.Err() != nil || errors.Is(cause, ErrMaintenancePause) {
			note := "stopped because Vibarr was shutting down; it starts again from the beginning on the next start"
			if errors.Is(cause, ErrMaintenancePause) {
				note = "paused for server maintenance; it will resume automatically"
			}
			requeueDeferred(0, note)
			return true
		}
		failBoth(err.Error())
		return true
	}
	defer func() {
		if rec := recover(); rec != nil {
			failBoth(fmt.Sprintf("internal error: %v", rec))
			panic(rec)
		}
	}()
	slog.Info("transcode started",
		"id", row.ID, "preset", row.PresetID, "encoder", plan.Encoder, "gpu", hwSel.DeviceID, "file", row.RelPath)
	if e.bus != nil {
		_, _ = e.bus.Publish(ctx, "media.transcode_started", map[string]any{
			"id": row.ID, "rel_path": row.RelPath, "encoder_used": plan.Encoder, "preset_id": row.PresetID,
		}, "transcode", strconv.FormatInt(row.ID, 10))
	}

	var lastSSE, lastDB time.Time
	var maxOutUS atomic.Int64

	// 30-second watchdog: checks LowDiskSafetyBrake every 30s, refreshes job lease every 5m,
	// and cancels stalled ffmpeg runs if output timestamp does not advance for 10 minutes.
	hbDone := make(chan struct{})
	go safely("transcode-watchdog", func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		ticks := 0
		lastProgUS := int64(-1)
		lastMovedAt := time.Now()
		for {
			select {
			case <-hbDone:
				return
			case <-runCtx.Done():
				return
			case <-t.C:
				ticks++
				if ticks%10 == 0 {
					_ = e.queue.HeartbeatWithLease(ctx, job.ID, job.LeaseToken, 900)
				}
				if e.Snapshot().LowDiskBrakeOn {
					cancelCause(ErrLowDisk)
					return
				}
				curUS := maxOutUS.Load()
				if curUS != lastProgUS {
					lastProgUS = curUS
					lastMovedAt = time.Now()
				} else if time.Since(lastMovedAt) >= 10*time.Minute {
					cancelCause(ErrStalled)
					return
				}
			}
		}
	})

	onProg := func(p media.Progress) {
		for {
			cur := maxOutUS.Load()
			if p.OutTimeUS <= cur || maxOutUS.CompareAndSwap(cur, p.OutTimeUS) {
				break
			}
		}
		now := time.Now()
		if e.bus != nil && (now.Sub(lastSSE) >= 1500*time.Millisecond || p.Done) {
			lastSSE = now
			e.bus.PublishEphemeral("media.transcode_progress", map[string]any{
				"id":           row.ID,
				"state":        "running",
				"progress_pct": p.Pct,
				"fps":          p.FPS,
				"speed":        p.Speed,
				"eta_s":        p.ETAS,
				"encoder_used": plan.Encoder,
			}, "transcode", strconv.FormatInt(row.ID, 10))
		}
		if now.Sub(lastDB) >= 5*time.Second || p.Done {
			lastDB = now
			_ = e.transcoder.UpdateProgress(ctx, row.ID, p)
		}
	}

	effectiveDur := srcInspect.DurationSeconds
	if plan.SampleDurationSec > 0 {
		effectiveDur = plan.SampleDurationSec
	}
	runRes, runErr := e.runner.Run(runCtx, args, effectiveDur, onProg)

	// Automatic runtime software fallback when hw_request="auto" fails at init (out_time_us == 0)
	if runErr != nil && context.Cause(runCtx) == nil && row.HWRequest == string(media.HWAuto) && hwSel.Family != media.HWSoftware && maxOutUS.Load() == 0 {
		if verr := verifyTmpUnchanged(); verr != nil {
			close(hbDone)
			failBoth(verr.Error())
			return true
		}
		_ = os.Truncate(tmpAbs, 0)
		swArgs, swPlan, swErr := media.BuildFFmpegArgs(preset, media.HWSelection{Family: media.HWSoftware}, srcAbs, tmpAbs, opts)
		if swErr == nil {
			plan = swPlan
			runRes, runErr = e.runner.Run(runCtx, swArgs, effectiveDur, onProg)
		}
	}
	close(hbDone)

	if runErr != nil {
		cause := context.Cause(runCtx)
		termCtx, termCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer termCancel()
		if errors.Is(cause, ErrUserCancelled) {
			_, _ = e.transcoder.MarkCancelled(termCtx, row.ID)
			_ = e.queue.Cancel(termCtx, job.ID)
			if e.bus != nil {
				_, _ = e.bus.Publish(termCtx, "media.transcode_cancelled", map[string]any{"id": row.ID, "rel_path": row.RelPath}, "transcode", strconv.FormatInt(row.ID, 10))
			}
			return true
		}
		if errors.Is(cause, ErrLowDisk) {
			_ = e.transcoder.MarkQueued(termCtx, row.ID, "deferred: low disk safety brake active")
			_ = e.queue.RequeueAfterWithLease(termCtx, job.ID, job.LeaseToken, 30*time.Minute, "deferred: low disk safety brake active")
			return true
		}
		if ctx.Err() != nil || errors.Is(cause, ErrMaintenancePause) {
			// The server is shutting down or pausing for maintenance: nothing is wrong with the job, so requeue it.
			note := "stopped because Vibarr was shutting down; it starts again from the beginning on the next start"
			if errors.Is(cause, ErrMaintenancePause) {
				note = "paused for server maintenance; it will resume automatically"
			}
			_ = e.transcoder.MarkQueued(termCtx, row.ID, note)
			_ = e.queue.RequeueAfterWithLease(termCtx, job.ID, job.LeaseToken, 0, note)
			return true
		}
		msg := runErr.Error()
		if cause != nil {
			msg = cause.Error()
		}
		if runRes.Stderr != "" {
			msg += ": " + runRes.Stderr
		}
		failBoth(msg)
		return true
	}

	// ffmpeg exits 0 when its input ends early or cannot be decoded in places; neither result may replace a file.
	if runRes.ReadFailed {
		failBoth("the source file could not be read to its end, so nothing was changed (it may be damaged, cut off, or on a disk that dropped out): " + runRes.Stderr)
		return true
	}
	if runRes.SourceDamaged && replaceOrig {
		failBoth("parts of the source file are damaged and could not be decoded, so the original was not replaced (convert without replacing the original to get a best-effort copy): " + runRes.Stderr)
		return true
	}

	if ctx.Err() != nil {
		termCtx, cancelTerm := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelTerm()
		note := "stopped because Vibarr was shutting down; it starts again from the beginning on the next start"
		_ = e.transcoder.MarkQueued(termCtx, row.ID, note)
		_ = e.queue.RequeueAfterWithLease(termCtx, job.ID, job.LeaseToken, 0, note)
		return true
	}

	// Commit phase: once ffmpeg has succeeded and we begin verifying and placing the finished
	// output, detach from server shutdown cancellation so library paths and job status stay consistent.
	commitCtx, cancelCommit := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancelCommit()

	if verr := verifyTmpUnchanged(); verr != nil {
		failBoth(verr.Error())
		return true
	}

	var sizeAfter int64
	if isSample {
		sizeAfter, err = e.runner.VerifyOutputDuration(commitCtx, tmpAbs, effectiveDur, 0.25, plan.Container, plan.Expect.Audio)
	} else {
		sizeAfter, err = e.runner.VerifyOutput(commitCtx, tmpAbs, plan.Expect, plan.Container)
	}
	if err != nil {
		failBoth("output verification failed: " + err.Error())
		return true
	}

	if replaceOrig {
		if err := sourceUnchanged(srcAbs, srcInfo); err != nil {
			failBoth(err.Error())
			return true
		}
		if preset.SizeGuard == media.SizeGuardKeepSmaller && sizeAfter >= srcInfo.Size() {
			note := fmt.Sprintf("the converted file is not smaller than the original (%s vs %s), so the original was kept and the conversion was discarded", humanSize(sizeAfter), humanSize(srcInfo.Size()))
			slog.Info("transcode kept original",
				"id", row.ID, "preset", row.PresetID, "encoder", plan.Encoder, "file", row.RelPath,
				"before_mb", fmt.Sprintf("%.1f", float64(srcInfo.Size())/(1<<20)),
				"after_mb", fmt.Sprintf("%.1f", float64(sizeAfter)/(1<<20)))
			_ = e.transcoder.MarkOriginalKept(commitCtx, row.ID, note)
			_ = e.queue.CompleteWithLease(commitCtx, job.ID, job.LeaseToken)
			e.mu.Lock()
			e.status.JobsProcessed++
			e.mu.Unlock()
			return true
		}
		if err := replaceOriginalSafely(srcAbs, tmpAbs, finalAbs); err != nil {
			failBoth("replace original failed: " + err.Error())
			return true
		}
		if uerr := e.transcoder.UpdateLibraryPaths(commitCtx, row.RelPath, finalRel, sizeAfter); uerr != nil {
			slog.Error("transcode replaced original but failed to update library paths", "id", row.ID, "old", row.RelPath, "new", finalRel, "err", uerr)
			failBoth(fmt.Sprintf("the original was replaced, but the library could not be updated to the new name: the file is now %q (the library still lists %q), rescan the library to fix it: %v", finalRel, row.RelPath, uerr))
			return true
		}
	} else {
		if err := placeNoClobber(tmpAbs, finalAbs); err != nil {
			failBoth("place output failed: " + err.Error())
			return true
		}
	}

	_ = e.transcoder.MarkCompleted(commitCtx, row.ID, finalRel, plan.Encoder, sizeAfter)
	if isSample {
		slog.Info("transcode sample completed",
			"id", row.ID, "preset", row.PresetID, "encoder", plan.Encoder, "gpu", hwSel.DeviceID, "output", finalRel,
			"after_mb", fmt.Sprintf("%.1f", float64(sizeAfter)/(1<<20)))
	} else {
		savedPct := 0.0
		if row.SizeBeforeBytes > 0 {
			savedPct = float64(row.SizeBeforeBytes-sizeAfter) * 100 / float64(row.SizeBeforeBytes)
		}
		slog.Info("transcode completed",
			"id", row.ID, "preset", row.PresetID, "encoder", plan.Encoder, "gpu", hwSel.DeviceID, "output", finalRel,
			"before_mb", fmt.Sprintf("%.1f", float64(row.SizeBeforeBytes)/(1<<20)),
			"after_mb", fmt.Sprintf("%.1f", float64(sizeAfter)/(1<<20)),
			"saved_pct", fmt.Sprintf("%.1f", savedPct))
	}
	_ = e.queue.CompleteWithLease(commitCtx, job.ID, job.LeaseToken)
	e.mu.Lock()
	e.status.JobsProcessed++
	e.mu.Unlock()
	if e.bus != nil {
		_, _ = e.bus.Publish(commitCtx, "media.transcode_completed", map[string]any{
			"id":                row.ID,
			"rel_path":          row.RelPath,
			"output_rel_path":   finalRel,
			"encoder_used":      plan.Encoder,
			"size_before_bytes": row.SizeBeforeBytes,
			"size_after_bytes":  sizeAfter,
		}, "transcode", strconv.FormatInt(row.ID, 10))
	}
	return true
}

func (e *Engine) bumpFailed() {
	e.mu.Lock()
	e.status.JobsFailed++
	e.mu.Unlock()
}

func chooseFinalPath(mediaDir, srcDir, stem, outExt string, replaceOriginal, isSample bool) (finalAbs, finalRel string, err error) {
	realRoot, err := filepath.EvalSymlinks(mediaDir)
	if err != nil {
		realRoot, _ = filepath.Abs(mediaDir)
	}
	if replaceOriginal && !isSample {
		cand := filepath.Join(srcDir, stem+outExt)
		rel, rerr := filepath.Rel(realRoot, cand)
		if rerr != nil || !player.IsContained(realRoot, cand) {
			return "", "", errors.New("output path escapes media_dir")
		}
		return cand, filepath.ToSlash(rel), nil
	}
	tag := "Optimized"
	if isSample {
		tag = "Test Sample"
	}
	for i := 1; i <= 9; i++ {
		suffix := " [" + tag + "]"
		if i > 1 {
			suffix = fmt.Sprintf(" [%s %d]", tag, i)
		}
		cand := filepath.Join(srcDir, stem+suffix+outExt)
		if _, serr := os.Lstat(cand); os.IsNotExist(serr) {
			rel, rerr := filepath.Rel(realRoot, cand)
			if rerr != nil || !player.IsContained(realRoot, cand) {
				return "", "", errors.New("output path escapes media_dir")
			}
			return cand, filepath.ToSlash(rel), nil
		}
	}
	return "", "", fmt.Errorf("all [%s] output slots (1-9) already exist", tag)
}

// syncPath flushes a file or directory to stable storage. It is a variable so tests can observe and fail it.
var syncPath = func(path string, dir bool) error {
	flag := os.O_RDWR
	if dir {
		flag = os.O_RDONLY
	}
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		if dir {
			return nil // directories cannot be opened for syncing on every platform
		}
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil && (dir || errors.Is(err, errors.ErrUnsupported)) {
		return nil // filesystems that cannot sync a directory still rename atomically
	}
	return err
}

func placeNoClobber(tmpAbs, finalAbs string) error {
	if err := syncPath(tmpAbs, false); err != nil {
		return fmt.Errorf("could not flush the converted file to disk: %w", err)
	}
	if err := os.Link(tmpAbs, finalAbs); err == nil {
		_ = os.Remove(tmpAbs)
		_ = syncPath(filepath.Dir(finalAbs), true)
		return nil
	}
	// Fallback for filesystems without hardlinks (e.g. SMB/FUSE): verify absent then rename
	if _, err := os.Lstat(finalAbs); !os.IsNotExist(err) {
		return errors.New("destination file already exists")
	}
	if err := os.Rename(tmpAbs, finalAbs); err != nil {
		return err
	}
	_ = syncPath(filepath.Dir(finalAbs), true)
	return nil
}

// sourceUnchanged reports an error when the source is no longer the file that was inspected before the
// encode started (deleted, rewritten, or swapped for another release), so a stale conversion never replaces it.
func sourceUnchanged(srcAbs string, before os.FileInfo) error {
	now, err := os.Stat(srcAbs)
	if err != nil {
		return errors.New("source file disappeared during conversion; nothing was replaced")
	}
	if !os.SameFile(before, now) || now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return errors.New("source file changed during conversion; it was left untouched (convert it again if still needed)")
	}
	return nil
}

// replaceOriginalSafely swaps the verified conversion into the original's place. The new file is flushed to
// disk before the original is touched and the folder is flushed before the backup is deleted, so a power cut
// at any point leaves either the original or the complete conversion, never a partial file on its own.
func replaceOriginalSafely(srcAbs, tmpAbs, finalAbs string) error {
	bakAbs := srcAbs + media.BackupSuffix
	// Never delete a pre-existing .vibarr.bak — after a mid-replace crash it may be the only surviving original!
	if _, err := os.Lstat(bakAbs); err == nil {
		return errors.New("stale .vibarr.bak exists; refusing to overwrite (check folder manually)")
	}
	// When container extension changes (e.g. .mkv -> .mp4), refuse to clobber an unrelated existing file.
	// On case-insensitive filesystems Movie.MKV and Movie.mkv are the source itself, which is fine to replace.
	sameTargetAsSource := finalAbs == srcAbs
	if !sameTargetAsSource {
		if finalInfo, err := os.Lstat(finalAbs); err == nil {
			srcInfo, serr := os.Lstat(srcAbs)
			if serr != nil || !os.SameFile(srcInfo, finalInfo) {
				return errors.New("destination file already exists with target extension")
			}
			sameTargetAsSource = true
		}
	}
	if err := syncPath(tmpAbs, false); err != nil {
		return fmt.Errorf("could not flush the converted file to disk, the original was left untouched: %w", err)
	}
	if err := os.Rename(srcAbs, bakAbs); err != nil {
		return err
	}
	var placeErr error
	if sameTargetAsSource {
		placeErr = os.Rename(tmpAbs, finalAbs)
	} else {
		// Use atomic no-clobber placement so a file created at finalAbs after our pre-check is never overwritten.
		placeErr = placeNoClobber(tmpAbs, finalAbs)
	}
	if placeErr != nil {
		if rerr := os.Rename(bakAbs, srcAbs); rerr != nil {
			return fmt.Errorf("%w; the original could not be moved back and is still in the folder as %q (it is restored automatically on the next start)", placeErr, filepath.Base(bakAbs))
		}
		return placeErr
	}
	_ = syncPath(filepath.Dir(finalAbs), true)
	_ = os.Remove(bakAbs)
	return nil
}

func humanSize(n int64) string {
	const mb = 1024 * 1024
	if n >= 1024*mb {
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*mb))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/mb)
}
