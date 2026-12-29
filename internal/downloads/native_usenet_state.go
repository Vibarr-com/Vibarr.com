package downloads

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/nntp"
)

const (
	nativeJobMarkerName   = ".vibarr-usenet-job"
	nativeEngineStateFile = "engine.json"
)

// nativeTuning holds the timings of the built-in downloader. Tests shorten them.
type nativeTuning struct {
	checkpointEvery    time.Duration   // how often progress is written to disk while downloading
	retryBackoff       time.Duration   // base wait before asking the provider for the same article again
	providerTries      int             // attempts per article before the provider is treated as down
	autoResume         []time.Duration // waits between automatic retries of a provider-paused job
	maxProviderRetries int             // consecutive engine-wide outage retries before waiting for manual Resume
	propagationRetry   time.Duration   // wait before re-checking missing articles on a no-PAR2 release once
	recentDelivery     time.Duration   // a sign-in refusal this soon after a written article is read as a connection limit
	orphanAfter        time.Duration   // minimum age before unowned state files or job folders are swept
	sweepEvery         time.Duration
}

func defaultNativeTuning() nativeTuning {
	return nativeTuning{
		checkpointEvery:    5 * time.Second,
		retryBackoff:       time.Second,
		providerTries:      3,
		autoResume:         []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute},
		maxProviderRetries: 12,
		propagationRetry:   5 * time.Minute,
		recentDelivery:     recentDeliveryWindow,
		orphanAfter:        time.Hour,
		sweepEvery:         10 * time.Minute,
	}
}

func (e *nativeUsenetEngine) tuningSnapshot() nativeTuning {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tuning
}

// SetTuningForTest adjusts the engine timings before any job runs.
func (e *nativeUsenetEngine) SetTuningForTest(adjust func(*nativeTuning)) {
	e.mu.Lock()
	adjust(&e.tuning)
	e.mu.Unlock()
}

const nativeJobStateVersion = 1

// persistedNativeJob is the on-disk state of one queued job (<id>.json next to <id>.nzb).
type persistedNativeJob struct {
	Version            int    `json:"version"`
	ExternalID         string `json:"external_id"`
	ClientID           int64  `json:"client_id"`
	ClientName         string `json:"client_name"`
	Title              string `json:"title"`
	Category           string `json:"category"`
	Password           string `json:"password,omitempty"`
	Priority           string `json:"priority"`
	AddedAt            int64  `json:"added_at"`
	AddedSeq           int64  `json:"added_seq,omitempty"`
	QueuePos           int    `json:"queue_pos,omitempty"`
	OutputDir          string `json:"output_dir"`
	Paused             bool   `json:"paused"`
	PauseReason        string `json:"pause_reason,omitempty"`
	AutoResume         bool   `json:"auto_resume,omitempty"`
	PropagationRetried bool   `json:"propagation_retried,omitempty"`
	DownloadedBytes    int64  `json:"downloaded_bytes"`
	DoneSegCount       int    `json:"done_seg_count"`
	MissingSegCount    int    `json:"missing_seg_count"`
	// DoneBits / MissingBits hold one base64 bitmap per NZB file (bit n = segment n in NZB order),
	// which keeps a checkpoint of a 100 GB job at a few kilobytes.
	DoneBits    []string          `json:"done_bits,omitempty"`
	MissingBits []string          `json:"missing_bits,omitempty"`
	FileNames   map[string]string `json:"file_names,omitempty"`
	// FileSizes records the size of every file that was completed and renamed to its final name.
	FileSizes map[string]int64 `json:"file_sizes,omitempty"`
	// FinalNames records the name each completed file was given in Staging.
	FinalNames map[string]string `json:"final_names,omitempty"`
	// DamagedFiles lists completed files that have missing or misplaced parts and need repair.
	DamagedFiles []string `json:"damaged_files,omitempty"`
	// SegTable holds, per unfinished NZB file, one 16-byte record per segment (offset, length,
	// CRC32 of the decoded bytes) so a resumed file can be checked against what is really on disk.
	SegTable map[string]string `json:"seg_table,omitempty"`
	// Unpacking is set once every file was downloaded and verified; later runs go straight to unpack.
	Unpacking bool `json:"unpacking,omitempty"`
	// DoneSegments is the message-ID list written by earlier versions; it is still read.
	DoneSegments []string `json:"done_segments,omitempty"`
}

// segRecord describes where one decoded article was written and what its bytes hash to.
type segRecord struct {
	Offset int64
	Length uint32
	CRC    uint32
}

const segRecordSize = 16

func encodeSegTable(nzb *nntp.NZB, recs map[string]segRecord) map[string]string {
	if len(recs) == 0 {
		return nil
	}
	out := map[string]string{}
	for fi := range nzb.Files {
		segs := nzb.Files[fi].Segments
		var buf []byte
		for si := range segs {
			rec, ok := recs[segs[si].MessageID]
			if !ok {
				continue
			}
			if buf == nil {
				buf = make([]byte, len(segs)*segRecordSize)
			}
			b := buf[si*segRecordSize:]
			binary.LittleEndian.PutUint64(b[0:8], uint64(rec.Offset))
			binary.LittleEndian.PutUint32(b[8:12], rec.Length)
			binary.LittleEndian.PutUint32(b[12:16], rec.CRC)
		}
		if buf != nil {
			out[nzb.Files[fi].Filename] = base64.StdEncoding.EncodeToString(buf)
		}
	}
	return out
}

func decodeSegTable(nzb *nntp.NZB, encoded map[string]string) map[string]segRecord {
	recs := map[string]segRecord{}
	for fi := range nzb.Files {
		raw, err := base64.StdEncoding.DecodeString(encoded[nzb.Files[fi].Filename])
		if err != nil || len(raw) == 0 {
			continue
		}
		segs := nzb.Files[fi].Segments
		for si := range segs {
			if (si+1)*segRecordSize > len(raw) {
				break
			}
			b := raw[si*segRecordSize:]
			rec := segRecord{
				Offset: int64(binary.LittleEndian.Uint64(b[0:8])),
				Length: binary.LittleEndian.Uint32(b[8:12]),
				CRC:    binary.LittleEndian.Uint32(b[12:16]),
			}
			if rec.Length > 0 && rec.Offset >= 0 {
				recs[segs[si].MessageID] = rec
			}
		}
	}
	return recs
}

type persistedEngineSettings struct {
	SpeedLimitBps int64 `json:"speed_limit_bps"`
}

func segmentBits(nzb *nntp.NZB, set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, len(nzb.Files))
	for fi := range nzb.Files {
		segs := nzb.Files[fi].Segments
		bits := make([]byte, (len(segs)+7)/8)
		any := false
		for si := range segs {
			if set[segs[si].MessageID] {
				bits[si/8] |= 1 << uint(si%8)
				any = true
			}
		}
		if any {
			out[fi] = base64.StdEncoding.EncodeToString(bits)
		}
	}
	return out
}

func applySegmentBits(nzb *nntp.NZB, encoded []string, into map[string]bool) {
	for fi := range nzb.Files {
		if fi >= len(encoded) || encoded[fi] == "" {
			continue
		}
		bits, err := base64.StdEncoding.DecodeString(encoded[fi])
		if err != nil {
			continue
		}
		segs := nzb.Files[fi].Segments
		for si := range segs {
			if si/8 < len(bits) && bits[si/8]&(1<<uint(si%8)) != 0 {
				into[segs[si].MessageID] = true
			}
		}
	}
}

// settledBytes sums the NZB-declared size of every segment that is finished or known missing.
func settledBytes(nzb *nntp.NZB, done, missing map[string]bool) int64 {
	var total int64
	for fi := range nzb.Files {
		for _, seg := range nzb.Files[fi].Segments {
			if done[seg.MessageID] || missing[seg.MessageID] {
				total += seg.Bytes
			}
		}
	}
	return total
}

// writeFileAtomic writes data to a temp file, flushes it, and renames it over path, so a crash
// leaves either the old or the new content and never a torn file.
func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicWithSync(path, data, true)
}

func writeFileAtomicWithSync(path string, data []byte, syncDisk bool) error {
	tmp := path + ".tmp"
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := fh.Write(data)
	var serr error
	if syncDisk {
		serr = fh.Sync()
	}
	cerr := fh.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	return os.Rename(tmp, path)
}

func (e *nativeUsenetEngine) snapshotJob(job *nativeUsenetJob) persistedNativeJob {
	job.mu.Lock()
	defer job.mu.Unlock()
	encPw := job.Password
	if encPw != "" && e.svc != nil && e.svc.db != nil {
		encPw = e.svc.db.EncryptSecret("usenet.archive_password", encPw)
	}
	names := make(map[string]string, len(job.FileNames))
	for k, v := range job.FileNames {
		names[k] = v
	}
	sizes := make(map[string]int64, len(job.FileSizes))
	for k, v := range job.FileSizes {
		sizes[k] = v
	}
	finals := make(map[string]string, len(job.FinalNames))
	for k, v := range job.FinalNames {
		finals[k] = v
	}
	damaged := make([]string, 0, len(job.DamagedFiles))
	for k := range job.DamagedFiles {
		damaged = append(damaged, k)
	}
	sort.Strings(damaged)
	return persistedNativeJob{
		Version:            nativeJobStateVersion,
		ExternalID:         job.ExternalID,
		ClientID:           job.ClientID,
		ClientName:         job.ClientName,
		Title:              job.Title,
		Category:           job.Category,
		Password:           encPw,
		Priority:           job.Priority,
		AddedAt:            job.AddedAt,
		AddedSeq:           job.AddedSeq,
		QueuePos:           job.QueuePos,
		OutputDir:          job.OutputDir,
		Paused:             job.Paused,
		PauseReason:        job.PauseReason,
		AutoResume:         job.Paused && !job.autoResumeAt.IsZero(),
		PropagationRetried: job.propagationRetried,
		DownloadedBytes:    job.DownloadedBytes,
		DoneSegCount:       job.DoneSegCount,
		MissingSegCount:    job.MissingSegCount,
		DoneBits:           segmentBits(job.NZB, job.DoneSegments),
		MissingBits:        segmentBits(job.NZB, job.MissingSegments),
		FileNames:          names,
		FileSizes:          sizes,
		FinalNames:         finals,
		DamagedFiles:       damaged,
		SegTable:           encodeSegTable(job.NZB, job.SegRecords),
		Unpacking:          job.Unpacking,
	}
}

// writeJobState stores a snapshot unless the job has left the queue in the meantime, so a late
// writer can never bring back the state file of a removed or finished job.
func (e *nativeUsenetEngine) writeJobState(ctx context.Context, job *nativeUsenetJob, snap persistedNativeJob, nzbBytes []byte) error {
	return e.writeJobStateWithSync(ctx, job, snap, nzbBytes, true)
}

func (e *nativeUsenetEngine) writeJobStateWithSync(ctx context.Context, job *nativeUsenetJob, snap persistedNativeJob, nzbBytes []byte, syncDisk bool) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	sdir := e.stateDir(ctx)
	e.persistMu.Lock()
	defer e.persistMu.Unlock()
	job.mu.Lock()
	gone := job.removed || job.State == nativeStateCompleted || job.State == nativeStateFailed
	job.mu.Unlock()
	if gone {
		return nil
	}
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		return err
	}
	if len(nzbBytes) > 0 {
		if err := writeFileAtomicWithSync(filepath.Join(sdir, job.ExternalID+".nzb"), nzbBytes, true); err != nil {
			return err
		}
	}
	return writeFileAtomicWithSync(filepath.Join(sdir, job.ExternalID+".json"), raw, syncDisk)
}

func (e *nativeUsenetEngine) persistJob(ctx context.Context, job *nativeUsenetJob, nzbBytes []byte) error {
	if e.persistJobHook != nil {
		return e.persistJobHook(ctx, job, nzbBytes)
	}
	return e.writeJobState(ctx, job, e.snapshotJob(job), nzbBytes)
}

func (e *nativeUsenetEngine) persistEngineSettings(ctx context.Context) {
	raw, err := json.Marshal(persistedEngineSettings{SpeedLimitBps: e.limitBps.Load()})
	if err != nil {
		return
	}
	sdir := e.stateDir(ctx)
	e.persistMu.Lock()
	defer e.persistMu.Unlock()
	if _, err := os.Stat(filepath.Dir(sdir)); err != nil {
		return // Staging does not exist yet; nothing to remember the limit for
	}
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		return
	}
	_ = writeFileAtomic(filepath.Join(sdir, nativeEngineStateFile), raw)
}

// restoreEngineSettings loads the speed limit that was in force before the restart.
func (e *nativeUsenetEngine) restoreEngineSettings(ctx context.Context) {
	raw, err := os.ReadFile(filepath.Join(e.stateDir(ctx), nativeEngineStateFile))
	if err != nil {
		return
	}
	var es persistedEngineSettings
	if json.Unmarshal(raw, &es) == nil && es.SpeedLimitBps > 0 {
		e.limitBps.Store(es.SpeedLimitBps)
	}
}

func nonNilMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

func stringSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, it := range items {
		set[it] = true
	}
	return set
}

// writeJobMarker tags a Staging folder as created by the built-in downloader. Only tagged
// folders are ever deleted by the downloader's own cleanup.
func writeJobMarker(outDir, extID string) {
	_ = os.WriteFile(filepath.Join(outDir, nativeJobMarkerName), []byte(extID+"\n"), 0o600)
}

func removeJobMarker(outDir string) {
	_ = os.Remove(filepath.Join(outDir, nativeJobMarkerName))
}

// jobFolderOwner returns the job ID recorded in a folder's marker ("" when the folder is not ours).
func jobFolderOwner(dir string) string {
	p := filepath.Join(dir, nativeJobMarkerName)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256 {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(raw))
	if !reVibarrNzbID.MatchString(id) {
		return ""
	}
	return id
}

// removeJobFolder deletes one job folder. It refuses anything that is not a real directory
// directly inside Staging, so a symlink or a crafted path can never lead the delete elsewhere.
func (e *nativeUsenetEngine) removeJobFolder(ctx context.Context, outDir string) bool {
	staging := filepath.Clean(e.resolveStagingDir(ctx))
	clean := filepath.Clean(outDir)
	if clean == staging || filepath.Dir(clean) != staging || filepath.Base(clean) == nativeStateDirName {
		return false
	}
	st, err := os.Lstat(clean)
	if err != nil || !st.IsDir() {
		return false
	}
	return os.RemoveAll(clean) == nil
}

// downloadRowState looks up the newest downloads row for a job ("" when there is none).
func (e *nativeUsenetEngine) downloadRowState(ctx context.Context, extID string) string {
	if e.svc == nil || e.svc.db == nil || e.svc.db.Main == nil {
		return ""
	}
	var state string
	if e.svc.db.ReadMain().QueryRowContext(ctx,
		"SELECT state FROM downloads WHERE lower(external_id) = lower(?) ORDER BY id DESC LIMIT 1", extID,
	).Scan(&state) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(state))
}

// importPending reports whether the importer still has work to do with a job's files.
func importPending(rowState string) bool {
	switch rowState {
	case "", "imported", "failed", "blocked":
		return false
	}
	return true
}

func (e *nativeUsenetEngine) sweepIfDue(ctx context.Context) {
	e.mu.Lock()
	due := e.restored && !e.stopped && time.Since(e.lastSweep) >= e.tuning.sweepEvery
	e.mu.Unlock()
	if due {
		e.sweep(ctx)
	}
}

// sweep removes what crashes and interrupted writes can leave behind: state files and tagged job
// folders that belong to no queued or finished job. It only ever deletes inside
// Staging/.vibarr-usenet and tagged folders directly inside Staging.
func (e *nativeUsenetEngine) sweep(ctx context.Context) {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.lastSweep = time.Now()
	minAge := e.tuning.orphanAfter
	known := e.knownJobIDsLocked()
	e.mu.Unlock()
	e.sweepOrphans(ctx, known, minAge)
}

func (e *nativeUsenetEngine) knownJobIDsLocked() map[string]bool {
	known := make(map[string]bool, len(e.queue)+len(e.completed)+len(e.newerJobs))
	for id := range e.newerJobs {
		known[id] = true
	}
	for _, j := range e.queue {
		known[j.ExternalID] = true
	}
	for _, h := range e.completed {
		known[h.ExternalID] = true
	}
	return known
}

// sweepOrphans removes old state files and tagged job folders whose job no longer exists.
func (e *nativeUsenetEngine) sweepOrphans(ctx context.Context, known map[string]bool, minAge time.Duration) {
	now := time.Now()
	old := func(st os.FileInfo) bool { return now.Sub(st.ModTime()) >= minAge }

	sdir := e.stateDir(ctx)
	if entries, err := os.ReadDir(sdir); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if name == nativeEngineStateFile {
				continue
			}
			st, serr := os.Lstat(filepath.Join(sdir, name))
			if serr != nil || !st.Mode().IsRegular() {
				continue
			}
			id, _, _ := strings.Cut(name, ".")
			if !reVibarrNzbID.MatchString(id) || known[id] || e.reloadExpected(ctx, id) || !old(st) {
				continue
			}
			e.persistMu.Lock()
			e.mu.Lock()
			live := e.knownJobIDsLocked()[id]
			e.mu.Unlock()
			if !live {
				_ = os.Remove(filepath.Join(sdir, name))
			}
			e.persistMu.Unlock()
		}
	}

	staging := filepath.Clean(e.resolveStagingDir(ctx))
	entries, err := os.ReadDir(staging)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.Name() == nativeStateDirName || !ent.IsDir() {
			continue
		}
		dir := filepath.Join(staging, ent.Name())
		id := jobFolderOwner(dir)
		if id == "" || known[id] {
			continue
		}
		if st, serr := os.Lstat(dir); serr != nil || !old(st) {
			continue
		}
		if e.svc != nil {
			if !e.svc.noDownloadAwaitsImport(ctx, id) {
				continue
			}
		} else if importPending(e.downloadRowState(ctx, id)) {
			continue
		}
		// Re-check under the engine lock: the job may have been queued while we were scanning.
		e.mu.Lock()
		live := e.knownJobIDsLocked()[id]
		e.mu.Unlock()
		if !live {
			e.removeJobFolder(ctx, dir)
		}
	}
}

// reloadExpected reports whether a download still waits for a saved job that is not in the queue,
// as when Staging was mounted after the queue was read. Each such job has the queue read once more.
func (e *nativeUsenetEngine) reloadExpected(ctx context.Context, id string) bool {
	if e.svc == nil || e.svc.db == nil || e.svc.noDownloadAwaitsImport(ctx, id) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.reloaded[id] && !e.knownJobIDsLocked()[id] {
		if e.reloaded == nil {
			e.reloaded = map[string]bool{}
		}
		e.reloaded[id] = true
		e.restored = false
	}
	return true
}

// NativeDiskUsage reports what the built-in downloader currently keeps on disk.
type NativeDiskUsage struct {
	StateFiles      int   `json:"state_files"`
	StateBytes      int64 `json:"state_bytes"`
	QueueJobs       int   `json:"queue_jobs"`
	IncompleteBytes int64 `json:"incomplete_bytes"` // .part files of queued jobs
	QueueBytes      int64 `json:"queue_bytes"`      // finished files of queued jobs
	FinishedJobs    int   `json:"finished_jobs"`
	WaitingBytes    int64 `json:"waiting_bytes"`  // completed jobs waiting for import
	LeftoverBytes   int64 `json:"leftover_bytes"` // folders of failed jobs kept for a bounded time
	OrphanFolders   int   `json:"orphan_folders"`
	OrphanBytes     int64 `json:"orphan_bytes"`
}

func dirUsage(dir string) (partBytes, otherBytes int64) {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			if strings.HasSuffix(d.Name(), ".part") {
				partBytes += info.Size()
			} else {
				otherBytes += info.Size()
			}
		}
		return nil
	})
	return partBytes, otherBytes
}

// DiskUsage measures the downloader's own files: state folder, queued job folders, finished job
// folders and tagged folders that no job claims.
func (e *nativeUsenetEngine) DiskUsage(ctx context.Context) NativeDiskUsage {
	e.Restore(ctx)
	var u NativeDiskUsage
	if entries, err := os.ReadDir(e.stateDir(ctx)); err == nil {
		for _, ent := range entries {
			if info, ierr := ent.Info(); ierr == nil && info.Mode().IsRegular() {
				u.StateFiles++
				u.StateBytes += info.Size()
			}
		}
	}
	e.mu.Lock()
	queueDirs := map[string]bool{}
	for _, j := range e.queue {
		queueDirs[filepath.Clean(j.OutputDir)] = true
	}
	history := append([]*CompletedDownload{}, e.completed...)
	e.mu.Unlock()

	known := map[string]bool{}
	u.QueueJobs = len(queueDirs)
	for dir := range queueDirs {
		known[dir] = true
		part, other := dirUsage(dir)
		u.IncompleteBytes += part
		u.QueueBytes += other
	}
	u.FinishedJobs = len(history)
	for _, h := range history {
		dir := filepath.Clean(h.OutputPath)
		if known[dir] {
			continue
		}
		known[dir] = true
		part, other := dirUsage(dir)
		if importPending(e.downloadRowState(ctx, h.ExternalID)) {
			u.WaitingBytes += part + other
		} else {
			u.LeftoverBytes += part + other
		}
	}
	staging := filepath.Clean(e.resolveStagingDir(ctx))
	if entries, err := os.ReadDir(staging); err == nil {
		for _, ent := range entries {
			dir := filepath.Join(staging, ent.Name())
			if !ent.IsDir() || known[dir] || jobFolderOwner(dir) == "" {
				continue
			}
			part, other := dirUsage(dir)
			u.OrphanFolders++
			u.OrphanBytes += part + other
		}
	}
	return u
}

// NativeDiskUsage exposes the built-in downloader's disk footprint for diagnostics.
func (s *Service) NativeDiskUsage(ctx context.Context) NativeDiskUsage {
	if s == nil || s.native == nil {
		return NativeDiskUsage{}
	}
	return s.native.DiskUsage(ctx)
}
