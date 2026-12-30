package importer

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

var (
	ErrSweepRunning    = errors.New("import sweep already running")
	ErrBadState        = errors.New("download cannot be imported from its current state")
	ErrOverlapConfig   = errors.New("staging_dir and media_dir must not overlap")
	ErrOutsideStaging  = errors.New("source path is outside configured staging_dir")
	ErrSymlinkRejected = errors.New("symlinks are not permitted during import")
	ErrMalwareFound    = errors.New("blocked by hygiene guard: dangerous executable found in payload")
	ErrNoPlayableVideo = errors.New("no playable video file found in payload")
	// ErrUnsupportedFormat means the download finished and holds a video, but in a file type
	// Vibarr does not import. Waiting will not change that, so it fails at once.
	ErrUnsupportedFormat = errors.New("the video is in a file type Vibarr does not import (supported: MP4, M4V, MKV, WebM, MOV, AVI)")
	ErrTargetExists      = errors.New("destination file already exists")
	ErrLowDisk           = errors.New("copy import refused: low-disk safety brake is active")
	ErrBusy              = errors.New("another import is actively writing this target")
	// ErrImportRunning means the wait for a running import to finish ran out.
	ErrImportRunning  = fmt.Errorf("an import is still running, try again when it is done: %w", ErrBusy)
	ErrUnrelatedMedia = errors.New("held for review: extracted video appears to be unrelated media")

	// ErrMediaOffline means media_dir is an empty directory although the library records imported
	// files: an unmounted drive or share leaves exactly that behind.
	ErrMediaOffline = errors.New("the media folder is empty but the library has imported files, so the drive or share looks unmounted; remount it and the import will continue (if the folder is meant to be empty, create any folder inside it)")

	// Package-level os.Link seam so tests can inject EXDEV to exercise the atomic copy fallback.
	settlingRetryWaitOverride time.Duration
	linkFn                    = os.Link

	// activeImportTemps holds the "<target>.vibarr.import.tmp" paths this process is writing right now.
	activeImportTemps sync.Map

	unsafeNameReplacer = strings.NewReplacer(
		"<", " ", ">", " ", ":", " ", "\"", " ", "/", " ", "\\", " ", "|", " ", "?", " ", "*", " ",
	)
	windowsReservedNames = map[string]bool{
		"CON": true, "PRN": true, "AUX": true, "NUL": true,
		"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
		"COM6": true, "COM7": true, "COM8": true, "COM9": true,
		"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
		"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
		"COM¹": true, "COM²": true, "COM³": true, "LPT¹": true, "LPT²": true, "LPT³": true,
	}
)

// orphanTempIdle is how long an import temp file no running import owns must sit untouched before it
// is treated as left over from a crashed run. It stays below the sweep's first retry backoff (2m plus
// the sweep interval), so the retry after a crash finishes the import.
const orphanTempIdle = 2 * time.Minute

// leftoverSweepEvery is how often the library is checked again for temp files a crashed import left.
const leftoverSweepEvery = 6 * time.Hour

type StillSettlingError struct {
	WaitSec int
}

func (e *StillSettlingError) Error() string {
	return fmt.Sprintf("file is still settling; retry in %ds", e.WaitSec)
}

type Options struct {
	StableFor          time.Duration // default 60s; tests may set 0
	Now                func() time.Time
	MaxCopyBytes       int64             // 0 = unlimited
	MaxSweepRetries    int               // default 5; after N consecutive transient failures, quarantine as failed
	RetryBackoff       []time.Duration   // default 2m, 5m, 15m, 30m
	VerifyMediaHeaders bool              // enable full container magic/box/pre-alloc sniff (enabled in production)
	MinVideoBytes      int64             // 0 = MinPlayableVideoBytes when VerifyMediaHeaders is true; <0 = disable
	IsMalware          func(string) bool // optional custom malware filename predicate (defaults to downloads.IsMalwareFilename)
}

type Config struct {
	StagingDir func(context.Context) string
	MediaDir   func(context.Context) string
	// MediaRoot, when set, returns both the concrete library_roots.id and folder path selected
	// by library placement so single-file and season-pack imports persist the exact root identity
	// directly into downloads.final_root_id, slots.root_id, and episodes.root_id.
	MediaRoot func(context.Context) (rootID, dir string)
	PathMaps  func(context.Context) []PathMap
	LowDisk   func() bool
}

type Target struct {
	Kind        string // movie | episode | generic
	Title       string
	Year        int
	SlotLabel   string
	Season      int
	Episode     int
	EpisodeEnd  int
	ReleaseName string
	Ext         string
}

type Result struct {
	DownloadID        int64  `json:"download_id"`
	Status            string `json:"status"` // imported | skipped | failed | already
	Method            string `json:"method,omitempty"`
	FinalPath         string `json:"final_path,omitempty"`
	SizeBytes         int64  `json:"size_bytes,omitempty"`
	SubtitlesImported int    `json:"subtitles_imported,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Note              string `json:"note,omitempty"` // e.g. why a copy was used instead of a hardlink
	// LeftBehind counts the videos of the download that were not placed in the library.
	LeftBehind      int `json:"left_behind,omitempty"`
	settlingWaitSec int
}

type SweepReport struct {
	Polled       int      `json:"polled"`
	Matched      int      `json:"matched"`
	Imported     int      `json:"imported"`
	Skipped      int      `json:"skipped"`
	Failed       int      `json:"failed"`
	Results      []Result `json:"results"`
	ClientErrors []string `json:"client_errors"`
}

type retryState struct {
	count  int
	nextAt time.Time
}

type perIDLock struct {
	mu   sync.Mutex
	refs int
}

type Service struct {
	db       *db.Manager
	dl       *downloads.Service
	ev       downloads.EventPublisher
	cfg      Config
	opt      Options
	sweeping atomic.Bool
	// sweepQueued is set while one follow-up sweep is waiting for the running sweep to end.
	sweepQueued   atomic.Bool
	settlingRetry atomic.Bool
	stagingMu     sync.Mutex   // serializes Sweep/ImportByHand imports vs StagingCleanup
	leftoverAt    atomic.Int64 // when the last leftover temp sweep started (Unix nanoseconds)
	perIDMu       sync.Mutex
	perID         map[int64]*perIDLock
	hmacKey       []byte // process-scoped HMAC key for opaque staging finding IDs

	retryMu sync.Mutex
	retries map[int64]*retryState

	asyncMu     sync.Mutex
	asyncCancel context.CancelFunc
	asyncCtx    context.Context
	draining    bool
	asyncWG     sync.WaitGroup
}

func New(dbm *db.Manager, dl *downloads.Service, ev downloads.EventPublisher, cfg Config, opt Options) *Service {
	if opt.Now == nil {
		opt.Now = func() time.Time { return time.Now().UTC() }
	}
	if opt.MaxSweepRetries <= 0 {
		opt.MaxSweepRetries = 5
	}
	if len(opt.RetryBackoff) == 0 {
		opt.RetryBackoff = []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return &Service{
		db:      dbm,
		dl:      dl,
		ev:      ev,
		cfg:     cfg,
		opt:     opt,
		perID:   map[int64]*perIDLock{},
		hmacKey: key,
		retries: map[int64]*retryState{},
	}
}

func (s *Service) SetStableFor(d time.Duration) {
	s.opt.StableFor = d
}

func (s *Service) lockDownload(id int64) func() {
	s.perIDMu.Lock()
	if s.perID == nil {
		s.perID = map[int64]*perIDLock{}
	}
	entry := s.perID[id]
	if entry == nil {
		entry = &perIDLock{}
		s.perID[id] = entry
	}
	entry.refs++
	s.perIDMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.perIDMu.Lock()
		entry.refs--
		if entry.refs == 0 && s.perID[id] == entry {
			delete(s.perID, id)
		}
		s.perIDMu.Unlock()
	}
}

// stagingLockWait is how long a person's request waits for a running import before it is told so.
const stagingLockWait = 30 * time.Second

// lockStaging takes stagingMu, giving up when the request ends or maxWait has passed.
func (s *Service) lockStaging(ctx context.Context, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.stagingMu.TryLock() {
			return nil
		}
		if !time.Now().Before(deadline) {
			return ErrImportRunning
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ImportByHand imports one download like ImportOne and, once it is in the library, removes the
// finished job from its downloader the same way the sweep does after its own imports. Without this
// a hand-imported download leaves the active list, so the sweep never matches it again and the
// job's folder stays behind.
func (s *Service) ImportByHand(ctx context.Context, id int64, sourcePath string) (Result, error) {
	if err := s.lockStaging(ctx, stagingLockWait); err != nil {
		return Result{}, err
	}
	defer s.stagingMu.Unlock()
	reopened, rerr := s.reopenFailed(ctx, id)
	if rerr != nil {
		return Result{}, rerr
	}
	res, err := s.ImportOne(ctx, id, sourcePath)
	if reopened && (err != nil || (res.Status != "imported" && res.Status != "already")) {
		reason := res.Reason
		if reason == "" && err != nil {
			reason = err.Error()
		}
		// The request may be what ended, so the row is put back on its own short deadline.
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if item, gerr := s.dl.GetDownload(pctx, id); gerr == nil {
			s.markFailed(pctx, item, "failed", reason, false, false)
		}
		cancel()
		if err == nil {
			err = errors.New(reason)
		}
	}
	if err != nil || res.Status != "imported" {
		// "already" cannot tell whether an earlier import left videos behind, so the job stays.
		return res, err
	}
	if res.LeftBehind > 0 {
		// Some videos were not placed: the download stays where it is so nothing is lost.
		res.Note = strings.TrimSpace(res.Note + fmt.Sprintf(" %d video file(s) of this download were not imported and were left in the download folder.", res.LeftBehind))
		s.publishPartialImport(ctx, res)
		return res, nil
	}
	item, gerr := s.dl.GetDownload(ctx, id)
	if gerr != nil || item.State != "imported" || item.ClientID == nil || item.ExternalID == "" {
		return res, nil
	}
	completed, _ := s.dl.PollCompleted(ctx)
	for _, c := range completed {
		if c.Failed || c.ClientID != *item.ClientID || !strings.EqualFold(c.ExternalID, item.ExternalID) {
			continue
		}
		s.dl.DiscardImportedJob(ctx, c)
		break
	}
	return res, nil
}

// reopenFailed puts a failed download back into the import queue so the owner can import it by
// hand once the cause is fixed. Downloads blocked as malware stay refused.
func (s *Service) reopenFailed(ctx context.Context, id int64) (bool, error) {
	var reopened bool
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE downloads SET state = 'stable', last_error = '', local_fault = 0, updated_at = ? WHERE id = ? AND state = 'failed'",
			time.Now().UTC().Format(time.RFC3339Nano), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		reopened = n > 0
		return nil
	})
	if reopened {
		s.clearRetry(id)
	}
	return reopened, err
}

// publishPartialImport records a warning event when a completed download imported some videos
// while leaving others behind in the download folder.
func (s *Service) publishPartialImport(ctx context.Context, res Result) {
	if s.ev == nil || res.LeftBehind <= 0 {
		return
	}
	payload := map[string]any{
		"id":          res.DownloadID,
		"left_behind": res.LeftBehind,
		"final_path":  res.FinalPath,
		"note":        res.Note,
		"reason":      res.Reason,
	}
	_, _ = s.ev.Publish(ctx, "download.partially_imported", payload, "download", strconv.FormatInt(res.DownloadID, 10))
}

func (s *Service) checkDirs(ctx context.Context) (stagingDir, mediaDir, rootID string, err error) {
	if s.cfg.StagingDir != nil {
		stagingDir = strings.TrimSpace(s.cfg.StagingDir(ctx))
	}
	if s.cfg.MediaRoot != nil {
		var rid string
		rid, mediaDir = s.cfg.MediaRoot(ctx)
		rootID = strings.TrimSpace(rid)
		mediaDir = strings.TrimSpace(mediaDir)
	} else if s.cfg.MediaDir != nil {
		mediaDir = strings.TrimSpace(s.cfg.MediaDir(ctx))
	}
	if stagingDir == "" || mediaDir == "" {
		return "", "", "", errors.New("both staging_dir and media_dir must be configured in Settings -> General")
	}
	realStage, err := filepath.EvalSymlinks(stagingDir)
	if err != nil {
		return "", "", "", fmt.Errorf("the staging folder %s cannot be reached (is the drive or share mounted?): %w", stagingDir, err)
	}
	realMedia, err := filepath.EvalSymlinks(mediaDir)
	if err != nil {
		return "", "", "", fmt.Errorf("the library folder %s cannot be reached (is the drive or share mounted?): %w", mediaDir, err)
	}
	if player.IsContained(realMedia, realStage) || player.IsContained(realStage, realMedia) {
		return "", "", "", ErrOverlapConfig
	}
	if entries, rerr := os.ReadDir(realMedia); rerr == nil && len(entries) == 0 && s.libraryHasFiles(ctx) {
		return "", "", "", ErrMediaOffline
	}
	return realStage, realMedia, rootID, nil
}

// resolveImportRootID resolves the concrete library_roots.id corresponding to mediaDir OUTSIDE
// the serialized SQLite write transaction so filesystem symlink checks never hold the writer lock.
func (s *Service) resolveImportRootID(ctx context.Context, mediaDir string, titleID *int64) string {
	cleanDir := filepath.Clean(strings.TrimSpace(mediaDir))
	if cleanDir != "" {
		rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT id, path FROM library_roots")
		if err == nil {
			type rootRow struct{ id, path string }
			var list []rootRow
			for rows.Next() {
				var rr rootRow
				if rows.Scan(&rr.id, &rr.path) == nil {
					list = append(list, rr)
				}
			}
			_ = rows.Close()
			for _, rr := range list {
				cp := filepath.Clean(strings.TrimSpace(rr.path))
				if cp == cleanDir {
					return rr.id
				}
				if rp, rerr := filepath.EvalSymlinks(cp); rerr == nil && filepath.Clean(rp) == cleanDir {
					return rr.id
				}
			}
		}
	}
	if titleID != nil && *titleID > 0 {
		var rid string
		if s.db.ReadMain().QueryRowContext(ctx, "SELECT root_id FROM title_locations WHERE title_id = ?", *titleID).Scan(&rid) == nil && rid != "" {
			return rid
		}
	}
	var mainID string
	_ = s.db.ReadMain().QueryRowContext(ctx, "SELECT id FROM library_roots WHERE is_main = 1 LIMIT 1").Scan(&mainID)
	return mainID
}

// libraryHasFiles reports whether any movie slot or episode is recorded as imported.
func (s *Service) libraryHasFiles(ctx context.Context) bool {
	var n int
	err := s.db.Main.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM slots WHERE status = 'available' AND file_path <> '')
		      + EXISTS(SELECT 1 FROM episodes WHERE status = 'available' AND file_path <> '')`).Scan(&n)
	return err == nil && n > 0
}

// offlineFolderError is ErrMediaOffline for one folder inside the media folder.
type offlineFolderError struct {
	folder string
	gone   bool
}

func (e *offlineFolderError) Error() string {
	const tail = " the library has imported files in it, so that drive or share looks unmounted; remount it and the import will continue"
	if e.gone {
		return "the " + e.folder + " folder inside the media folder is a link to a place that cannot be reached and" + tail
	}
	return "the " + e.folder + " folder inside the media folder is empty but" + tail + " (if the folder is meant to be empty, create any folder inside it)"
}

func (e *offlineFolderError) Is(target error) bool { return target == ErrMediaOffline }

// targetFolderOffline reports the top folder of an import target when it is an empty directory or
// a dangling link although the library records a file inside it: what a dropped share or an
// ejected drive leaves behind.
func (s *Service) targetFolderOffline(ctx context.Context, mediaDir, rootID, relTarget string) error {
	top, _, nested := strings.Cut(filepath.ToSlash(relTarget), "/")
	if !nested || top == "" {
		return nil
	}
	topAbs := filepath.Join(mediaDir, top)
	gone := false
	if entries, err := os.ReadDir(topAbs); err != nil {
		// A link whose target is gone is what an ejected drive leaves behind.
		if fi, lerr := os.Lstat(topAbs); lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		if _, serr := os.Stat(topAbs); !errors.Is(serr, os.ErrNotExist) {
			return nil
		}
		gone = true
	} else if len(entries) > 0 {
		return nil
	}
	onRoot := "(" + library.EffectiveRootSQL("x") + " = ?1 OR (?1 IN ('', COALESCE((SELECT id FROM library_roots WHERE is_main = 1), '')) AND " + library.OnMainRootSQL("x") + "))"
	under := " x WHERE x.status = 'available' AND substr(x.file_path, 1, length(?2)) = ?2 AND " + onRoot
	var n int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM slots"+under+") + EXISTS(SELECT 1 FROM episodes"+under+")",
		rootID, top+"/").Scan(&n)
	if err != nil || n == 0 {
		return nil
	}
	return &offlineFolderError{folder: top, gone: gone}
}

// ImportOne verifies, places, and commits a single download into media_dir and updates its slot/episode to available.
func (s *Service) ImportOne(ctx context.Context, id int64, sourcePath string) (Result, error) {
	return s.importOne(ctx, id, sourcePath, false)
}

func (s *Service) importOne(ctx context.Context, id int64, sourcePath string, skipStableWait bool) (Result, error) {
	unlock := s.lockDownload(id)
	defer unlock()

	item, err := s.dl.GetDownload(ctx, id)
	if err != nil {
		return Result{}, err
	}
	if item.State == "imported" {
		return Result{
			DownloadID: id,
			Status:     "already",
			Method:     "existing",
			FinalPath:  item.FinalPath,
		}, nil
	}
	if item.State == "failed" || item.State == "blocked" {
		return Result{DownloadID: id, Status: "failed", Reason: ErrBadState.Error()}, ErrBadState
	}

	if item.TitleID != nil {
		ctx = library.WithTitle(ctx, *item.TitleID)
	}
	stagingDir, mediaDir, destRootID, err := s.checkDirs(ctx)
	if err != nil {
		// The folders are unusable for every download, so this is not an attempt at this one:
		// "skipped" keeps the sweep from spending its retries while a drive is offline.
		note := err.Error()
		if inner := errors.Unwrap(err); inner != nil {
			note = strings.TrimSuffix(note, ": "+inner.Error())
		}
		s.recordWaitingNote(ctx, id, "Waiting to import: "+note)
		return Result{DownloadID: id, Status: "skipped", Reason: err.Error()}, err
	}
	if destRootID == "" {
		destRootID = s.resolveImportRootID(ctx, mediaDir, item.TitleID)
	}

	var maps []PathMap
	if s.cfg.PathMaps != nil {
		maps = s.cfg.PathMaps(ctx)
	}

	rawSource := strings.TrimSpace(sourcePath)
	if rawSource == "" && item.ClientID != nil && item.ExternalID != "" {
		completed, _ := s.dl.PollCompleted(ctx)
		for _, c := range completed {
			if c.ClientID == *item.ClientID && strings.EqualFold(c.ExternalID, item.ExternalID) {
				if c.Failed {
					s.markFailed(ctx, item, "failed", c.FailReason, !c.LocalFault && shouldBlocklistClientFailure(c.FailReason), c.LocalFault)
					return Result{DownloadID: id, Status: "failed", Reason: c.FailReason}, errors.New(c.FailReason)
				}
				rawSource = c.OutputPath
				if c.Kind == downloads.ClientKindVibarrUsenet {
					skipStableWait = true
				}
				break
			}
		}
	}
	if rawSource == "" && strings.TrimSpace(item.StagingPath) != "" {
		rawSource = item.StagingPath
	}
	if rawSource == "" {
		rawSource = filepath.Join(stagingDir, SafeName(item.ReleaseTitle))
	}

	resolvedSrc, err := ResolveSource(stagingDir, rawSource, maps)
	if err != nil {
		return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
	}

	pickOpt := s.opt
	if pickOpt.IsMalware == nil && s.dl != nil {
		pickOpt.IsMalware = s.dl.MalwareChecker(ctx)
	}
	if skipStableWait {
		// Built-in Usenet writes, verifies, unpacks, and closes files before signalling completion.
		pickOpt.StableFor = 0
	}
	videos, corrupt, err := pickVideos(resolvedSrc, pickOpt)
	if err != nil {
		var settling *StillSettlingError
		if errors.As(err, &settling) {
			return Result{DownloadID: id, Status: "skipped", Reason: settling.Error(), settlingWaitSec: settling.WaitSec}, nil
		}
		if errors.Is(err, ErrMalwareFound) {
			s.markFailed(ctx, item, "blocked", err.Error(), true, false)
			return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
		}
		// ErrNoPlayableVideo and ErrNeedsExtraction can happen transiently while a client is still moving
		// or unpacking files; let Sweep's bounded 5-attempt backoff quarantine it instead of failing on tick 1.
		if errors.Is(err, ErrNoPlayableVideo) || errors.Is(err, ErrNeedsExtraction) || ctx.Err() != nil {
			return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
		}
		blocklistBad := errors.Is(err, ErrEncryptedArchive) || errors.Is(err, ErrCorruptMedia) || errors.Is(err, ErrFailedUnpack) ||
			errors.Is(err, ErrUnsupportedFormat)
		s.markFailed(ctx, item, "failed", err.Error(), blocklistBad, isLocalImportError(err))
		return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
	}

	// Season-pack multi-episode import: when a TV series download contains multiple episode videos,
	// import every matched episode instead of discarding all but the single largest file.
	// Also handles season packs grabbed from episode search / AutoHunt where item.EpisodeID is non-zero.
	allVideos := videos
	for _, c := range corrupt {
		allVideos = append(allVideos[:len(allVideos):len(allVideos)], c.PickedVideo)
	}
	if len(allVideos) > 1 && item.TitleID != nil && *item.TitleID > 0 && item.SlotID == 0 &&
		(item.EpisodeID == 0 || isMultiEpisodeTVPack(item.ReleaseTitle, stagingDir, allVideos)) {
		var mediaType, showTitle string
		if qerr := s.db.Main.QueryRowContext(ctx, "SELECT media_type, title FROM titles WHERE id = ?", *item.TitleID).Scan(&mediaType, &showTitle); qerr == nil && mediaType == "tv" {
			res, perr := s.importSeasonPack(ctx, item, *item.TitleID, showTitle, stagingDir, mediaDir, destRootID, videos)
			if res.Status == "imported" && len(corrupt) > 0 {
				s.recordCorruptPackVideos(ctx, item, &res, corrupt)
			}
			return res, perr
		}
	}
	if cerr := brokenMainVideo(item.ReleaseTitle, videos[0], corrupt); cerr != nil {
		s.markFailed(ctx, item, "failed", cerr.Error(), true, false)
		return Result{DownloadID: id, Status: "failed", Reason: cerr.Error()}, cerr
	}

	videoPath, sizeBytes := videos[0].Path, videos[0].SizeBytes

	targetSpec, targetEpisodeIDs := s.resolveTargetAndEpisodes(ctx, item, filepath.Base(videoPath), sizeBytes)
	if len(targetEpisodeIDs) > 0 && item.SlotID == 0 {
		wanted := make([]int64, 0, len(targetEpisodeIDs))
		for _, eid := range targetEpisodeIDs {
			if item.EpisodeID > 0 && eid == item.EpisodeID {
				wanted = append(wanted, eid)
				continue
			}
			if !s.keepsLibraryEpisode(ctx, item, eid, mediaDir, destRootID, videos[0]) {
				wanted = append(wanted, eid)
			}
		}
		if len(wanted) == 0 {
			err := errors.New("nothing to import: these episodes are already in the library in the same or better quality; to use this release anyway, delete them from the library and import it again")
			s.markFailed(ctx, item, "failed", err.Error(), false, false)
			return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
		}
		targetEpisodeIDs = wanted
	}
	relTarget, err := BuildTarget(targetSpec)
	if err != nil {
		s.markFailed(ctx, item, "failed", err.Error(), false, true)
		return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
	}
	if targetSpec.Kind == "movie" || targetSpec.Kind == "episode" {
		relTarget = s.homeInTitleFolder(ctx, mediaDir, s.targetTitleID(ctx, item), relTarget, targetSpec.Kind == "episode", targetSpec.Season)
	}

	if oerr := s.targetFolderOffline(ctx, mediaDir, destRootID, relTarget); oerr != nil {
		s.recordWaitingNote(ctx, id, "Waiting to import: "+oerr.Error())
		return Result{DownloadID: id, Status: "skipped", Reason: oerr.Error()}, oerr
	}
	dstAbs, err := player.SafeResolve(mediaDir, relTarget)
	if err != nil {
		return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
	}
	if player.IsContained(stagingDir, dstAbs) {
		return Result{DownloadID: id, Status: "failed", Reason: ErrOverlapConfig.Error()}, ErrOverlapConfig
	}

	// A mislabeled release must neither fill the wanted movie or episode nor replace a good library file.
	if holdReason := cmp.Or(s.wrongContentReason(ctx, item, videos), s.fakeUpgradeReason(ctx, item, videos[0])); holdReason != "" {
		slog.Warn("holding download for review: wrong content",
			"download_id", id,
			"slot_id", item.SlotID,
			"episode_id", item.EpisodeID,
			"extracted_file", filepath.Base(videoPath),
			"reason", holdReason,
		)
		s.markFailed(ctx, item, "blocked", holdReason, true, false)
		return Result{DownloadID: id, Status: "failed", Reason: holdReason}, fmt.Errorf("%w: %s", ErrUnrelatedMedia, holdReason)
	}

	// Read before the write transaction: the main database has a single connection.
	var profiles []decision.IntentProfile
	if item.SlotID > 0 {
		if profiles, err = decision.NewStore(s.db).ListAll(ctx); err != nil {
			return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
		}
	}

	lowDisk := s.cfg.LowDisk != nil && s.cfg.LowDisk()
	inPlaceReplaced := false
	method, linkErr, err := placeFileDetailed(ctx, mediaDir, videoPath, dstAbs, lowDisk)
	if errors.Is(err, ErrTargetExists) &&
		(s.isOwnedUpgradeTarget(ctx, mediaDir, item, relTarget) || (len(targetEpisodeIDs) > 0 && s.isOwnedEpisodeSetTarget(ctx, mediaDir, targetEpisodeIDs, relTarget))) {
		method, linkErr, err = replaceFileDetailed(ctx, mediaDir, videoPath, dstAbs, lowDisk)
		if err == nil {
			inPlaceReplaced = true
		}
	}
	if errors.Is(err, ErrTargetExists) && s.isUnrecordedCopyOf(ctx, videoPath, dstAbs, relTarget) {
		method, linkErr, err = "existing", nil, nil
	}
	if errors.Is(err, ErrTargetExists) {
		err = fmt.Errorf("%w: %s", ErrTargetExists, relTarget)
	}
	if err != nil {
		// Keep transient conditions (low-disk brake, target conflict, disk full, I/O error, shutdown)
		// eligible for Sweep's bounded retry/backoff instead of permanently failing on attempt 1.
		if isTransientPlaceErr(ctx, err) {
			return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
		}
		s.markFailed(ctx, item, "failed", err.Error(), false, true)
		return Result{DownloadID: id, Status: "failed", Reason: err.Error()}, err
	}

	var replacedPaths []string
	addReplaced := func(p string) {
		if p == "" || p == relTarget {
			return
		}
		for _, prev := range replacedPaths {
			if prev == p {
				return
			}
		}
		replacedPaths = append(replacedPaths, p)
	}
	var replacedPath string
	if inPlaceReplaced {
		replacedPath = relTarget
	}
	// Probe actual video/audio/HDR facts outside the SQLite write transaction so ffprobe never holds the writer lock.
	measuredMQ := buildMeasuredQualityWithProbe(ctx, dstAbs, relTarget, item.ReleaseTitle, filepath.Base(videoPath), sizeBytes)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	txErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curState string
		if err := tx.QueryRowContext(ctx, "SELECT state FROM downloads WHERE id = ?", id).Scan(&curState); err != nil {
			return err
		}
		if curState == "imported" {
			return nil
		}
		if curState == "failed" || curState == "blocked" {
			return ErrBadState
		}
		if err := s.dl.AdvanceTx(ctx, tx, id, curState, "imported", videoPath, relTarget, downloads.PartialImportMarker(len(videos)-1)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET final_root_id = ?, final_root_source = 'import' WHERE id = ?", destRootID, id); err != nil {
			return err
		}
		if item.SlotID > 0 {
			var oldPath string
			_ = tx.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE id = ?", item.SlotID).Scan(&oldPath)
			if oldPath != "" && oldPath != relTarget {
				moved, err := moveReplacedToFittingVersion(ctx, tx, item.SlotID, profiles, now)
				if err != nil {
					return err
				}
				if !moved {
					replacedPath = oldPath
					addReplaced(oldPath)
				}
			}
			var slotRoot any
			if destRootID != "" {
				slotRoot = destRootID
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, root_id = COALESCE(?, root_id), updated_at = ? WHERE id = ?",
				relTarget, sizeBytes, measuredMQ, slotRoot, now, item.SlotID,
			); err != nil {
				return err
			}
		} else if len(targetEpisodeIDs) > 0 {
			ownedSet := make(map[int64]bool, len(targetEpisodeIDs))
			for _, eid := range targetEpisodeIDs {
				ownedSet[eid] = true
			}
			// Reject only if an episode OUTSIDE this target episode set already owns relTarget.
			cRows, cerr := tx.QueryContext(ctx, "SELECT id FROM episodes WHERE file_path = ?", relTarget)
			if cerr != nil {
				return cerr
			}
			for cRows.Next() {
				var ownerID int64
				if cRows.Scan(&ownerID) == nil && !ownedSet[ownerID] {
					_ = cRows.Close()
					return ErrTargetExists
				}
			}
			if rerr := cRows.Err(); rerr != nil {
				_ = cRows.Close()
				return rerr
			}
			_ = cRows.Close()

			for _, eid := range targetEpisodeIDs {
				var oldPath string
				_ = tx.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", eid).Scan(&oldPath)
				if oldPath != "" && oldPath != relTarget {
					if replacedPath == "" {
						replacedPath = oldPath
					}
					addReplaced(oldPath)
				}
				var epRoot any
				if destRootID != "" {
					epRoot = destRootID
				}
				if _, err := tx.ExecContext(ctx,
					"UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, root_id = COALESCE(?, root_id), updated_at = ? WHERE id = ?",
					relTarget, sizeBytes, measuredMQ, epRoot, now, eid,
				); err != nil {
					return err
				}
			}
			if scanner.HoldsSeveralEpisodes(item.ReleaseTitle) {
				return releaseEpisodesNotInPack(ctx, tx, item, now)
			}
		}
		return nil
	})
	if txErr != nil {
		// Remove file we created if DB commit failed (never delete pre-existing or swapped target files).
		if method != "existing" && !inPlaceReplaced {
			_ = os.Remove(dstAbs)
		}
		return Result{DownloadID: id, Status: "failed", Reason: txErr.Error()}, txErr
	}

	// Clean up obsolete previous-extension video file(s) after a cross-extension upgrade (e.g. .mp4 -> .mkv),
	// only when no other slot or episode references that old path.
	for _, oldP := range replacedPaths {
		s.cleanupReplacedFile(ctx, mediaDir, oldP)
	}
	if inPlaceReplaced {
		removeSubtitlesOf(dstAbs)
	}

	subsImported := importSidecarSubtitles(ctx, mediaDir, videoPath, dstAbs, lowDisk)
	s.clearRetry(id)

	note := copyFallbackNote(method, linkErr)
	if note != "" {
		slog.Warn("import fell back from hardlink to copy",
			"download_id", id,
			"final_path", relTarget,
			"note", note,
		)
	}

	if s.ev != nil {
		payload := map[string]any{
			"id":                 id,
			"title_id":           item.TitleID,
			"slot_id":            item.SlotID,
			"episode_id":         item.EpisodeID,
			"method":             method,
			"final_path":         relTarget,
			"size_bytes":         sizeBytes,
			"subtitles_imported": subsImported,
			"client_name":        item.ClientName,
		}
		if replacedPath != "" {
			payload["replaced_path"] = replacedPath
		}
		if note != "" {
			payload["note"] = note
		}
		_, _ = s.ev.Publish(ctx, "download.imported", payload, "download", strconv.FormatInt(id, 10))
	}

	return Result{
		DownloadID:        id,
		Status:            "imported",
		Method:            method,
		FinalPath:         relTarget,
		SizeBytes:         sizeBytes,
		SubtitlesImported: subsImported,
		LeftBehind:        len(videos) - 1,
		Note:              note,
	}, nil
}

// recordCorruptPackVideos counts the broken videos of an imported pack as left behind, so its files
// are kept, frees their episodes for another search, and blocks the release from being picked again.
func (s *Service) recordCorruptPackVideos(ctx context.Context, item downloads.DownloadItem, res *Result, corrupt []corruptVideo) {
	res.LeftBehind += len(corrupt)
	res.Note = strings.TrimSpace(res.Note + " Broken video not imported: " + corrupt[0].err.Error() + ".")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET last_error = ?, updated_at = ? WHERE id = ? AND state = 'imported'",
			downloads.PartialImportMarker(res.LeftBehind), now, item.ID); err != nil {
			return err
		}
		downloads.ReleaseGrabbedTargetsTx(ctx, tx, item.ID, item.TitleID, item.SlotID, item.EpisodeID, now)
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) SELECT ?1, ?2, 'tv', ?3, ?4 "+
				"WHERE trim(?1) <> '' AND NOT EXISTS (SELECT 1 FROM release_blocklist WHERE lower(trim(release_title)) = lower(trim(?1)))",
			item.ReleaseTitle, cmp.Or(strings.TrimSpace(item.ClientName), "Importer"), downloads.RedactString(corrupt[0].err.Error()), now)
		return err
	})
	if err != nil {
		slog.Warn("the broken videos of a season pack could not be recorded", "download_id", item.ID, "error", err.Error())
	}
}

// Sweep polls completed download clients, matches active downloads by (client_id, external_id), and imports ready files.
func (s *Service) Sweep(ctx context.Context) (SweepReport, error) {
	if !s.sweeping.CompareAndSwap(false, true) {
		return SweepReport{}, ErrSweepRunning
	}
	defer s.sweeping.Store(false)
	if now := s.opt.Now(); s.leftoverAt.Load() == 0 || now.Sub(time.Unix(0, s.leftoverAt.Load())) >= leftoverSweepEvery {
		if _, mediaDir, _, derr := s.checkDirs(ctx); derr == nil {
			if asyncCtx, cancel, ok := s.registerAsync(nil); ok {
				s.leftoverAt.Store(now.UnixNano())
				go func() {
					defer s.asyncWG.Done()
					defer cancel()
					defer recoverBackground("leftover sweep")
					RemoveUpgradeLeftoversCtx(asyncCtx, mediaDir, now.Add(-24*time.Hour))
				}()
			}
		}
	}
	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	rep := SweepReport{Results: []Result{}, ClientErrors: []string{}}
	// Settle any pending_dispatch intent that stalled longer than 2 minutes without waiting for restart.
	_, _ = s.dl.ReconcilePendingDispatch(ctx, time.Now().Add(-2*time.Minute))

	completed, errs := s.dl.PollCompleted(ctx)
	rep.Polled = len(completed)
	rep.ClientErrors = errs

	active, err := s.dl.ListActiveDownloads(ctx)
	if err != nil {
		return rep, err
	}
	if len(active) > 0 && len(errs) == 0 {
		live := s.dl.SharedLiveView(ctx)
		s.dl.SyncLiveProgress(ctx, active, live)
		if len(live.Errors) == 0 {
			if healed, rerr := s.dl.ReconcileStaleActiveDownloads(ctx, live); rerr == nil && healed > 0 {
				slog.Info("reconciled stale active downloads", "count", healed)
				if refreshed, lerr := s.dl.ListActiveDownloads(ctx); lerr == nil {
					active = refreshed
				}
			}
		}
	}
	if len(active) == 0 || len(completed) == 0 {
		return rep, nil
	}

	type key struct {
		clientID int64
		extID    string
	}
	byKey := make(map[key]downloads.CompletedDownload, len(completed))
	for _, c := range completed {
		if c.ClientID > 0 && c.ExternalID != "" {
			byKey[key{clientID: c.ClientID, extID: strings.ToLower(c.ExternalID)}] = c
		}
	}

	for _, item := range active {
		if ctx.Err() != nil {
			break
		}
		if item.ClientID == nil || item.ExternalID == "" {
			continue
		}
		match, ok := byKey[key{clientID: *item.ClientID, extID: strings.ToLower(item.ExternalID)}]
		if !ok {
			continue
		}
		rep.Matched++
		if match.Failed {
			s.markFailed(ctx, item, "failed", match.FailReason, !match.LocalFault && shouldBlocklistClientFailure(match.FailReason), match.LocalFault)
			rep.Failed++
			rep.Results = append(rep.Results, Result{DownloadID: item.ID, Status: "failed", Reason: match.FailReason})
			continue
		}
		if skip, wait := s.shouldSkipBackoff(item.ID); skip {
			rep.Skipped++
			rep.Results = append(rep.Results, Result{
				DownloadID: item.ID,
				Status:     "skipped",
				Reason:     fmt.Sprintf("retry backoff (%ds remaining)", max(1, int(wait.Seconds()))),
			})
			continue
		}
		res, ierr := s.importOne(ctx, item.ID, match.OutputPath, match.Kind == downloads.ClientKindVibarrUsenet)
		if ierr != nil && res.Status == "" {
			res = Result{DownloadID: item.ID, Status: "failed", Reason: ierr.Error()}
		}
		switch res.Status {
		case "imported", "already":
			s.clearRetry(item.ID)
			rep.Imported++
			slog.Info("download imported", "download_id", item.ID, "release", item.ReleaseTitle, "method", res.Method, "dest", res.FinalPath, "left_behind", res.LeftBehind)
			if res.LeftBehind > 0 {
				// Some videos were not placed: the download stays where it is so nothing is lost.
				res.Note = strings.TrimSpace(res.Note + fmt.Sprintf(" %d video file(s) of this download were not imported and were left in the download folder.", res.LeftBehind))
				s.publishPartialImport(ctx, res)
				break
			}
			if res.Status == "already" {
				// Imported elsewhere meanwhile; that import decided whether the job may go.
				break
			}
			s.dl.DiscardImportedJob(ctx, match)
		case "skipped":
			rep.Skipped++
		default:
			if ctx.Err() != nil {
				break
			}
			// Prevent infinite retry loops on persistent transient failures (e.g. missing mapped path or target conflict).
			if latest, gerr := s.dl.GetDownload(ctx, item.ID); gerr == nil && latest.State != "failed" && latest.State != "blocked" && latest.State != "imported" {
				if match.Kind == downloads.ClientKindVibarrTorrent && errors.Is(ierr, ErrNeedsExtraction) {
					// Nothing unpacks a finished built-in torrent, so waiting cannot help.
					s.clearRetry(item.ID)
					s.markFailed(ctx, item, "failed", res.Reason, true, false)
				} else if attempts, quarantined := s.recordTransientFailure(item.ID); quarantined {
					qReason := fmt.Sprintf("quarantined after %d failed import attempts: %s", attempts, res.Reason)
					noVideo := errors.Is(ierr, ErrNeedsExtraction) || errors.Is(ierr, ErrNoPlayableVideo)
					s.markFailed(ctx, item, "failed", qReason, noVideo, isLocalImportError(ierr))
					res.Reason = qReason
				} else {
					s.recordTransientNote(ctx, item.ID, attempts, res.Reason)
				}
			}
			slog.Warn("download import failed", "download_id", item.ID, "release", item.ReleaseTitle, "reason", res.Reason)
			rep.Failed++
		}
		rep.Results = append(rep.Results, res)
	}

	// Prune stale retry entries for downloads that are no longer active (deleted/imported/failed).
	activeSet := make(map[int64]struct{}, len(active))
	for _, a := range active {
		activeSet[a.ID] = struct{}{}
	}
	s.retryMu.Lock()
	for id := range s.retries {
		if _, ok := activeSet[id]; !ok {
			delete(s.retries, id)
		}
	}
	s.retryMu.Unlock()

	return rep, nil
}

// SweepWhenFree runs a sweep, first waiting up to maxWait for a sweep that is already running to end,
// so a person who asks for an import right after a download finished gets the result, not a "busy".
func (s *Service) SweepWhenFree(ctx context.Context, maxWait time.Duration) (SweepReport, error) {
	deadline := time.Now().Add(maxWait)
	for {
		rep, err := s.Sweep(ctx)
		if !errors.Is(err, ErrSweepRunning) || !time.Now().Before(deadline) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return rep, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// HoldSweepForTest makes every sweep report ErrSweepRunning until release is called.
func (s *Service) HoldSweepForTest() (release func()) {
	for !s.sweeping.CompareAndSwap(false, true) {
		time.Sleep(10 * time.Millisecond)
	}
	return func() { s.sweeping.Store(false) }
}

// recoverBackground keeps a panic in background import work from ending the program. The
// sweep's own deferred unlocks have already run by the time it gets here.
func recoverBackground(task string) {
	if rec := recover(); rec != nil {
		slog.Error("background import task panic recovered", "task", task, "panic", rec, "stack", string(debug.Stack()))
	}
}

func (s *Service) registerAsync(parent context.Context) (context.Context, context.CancelFunc, bool) {
	s.asyncMu.Lock()
	if s.draining {
		s.asyncMu.Unlock()
		return nil, nil, false
	}
	if s.asyncCtx == nil || s.asyncCtx.Err() != nil {
		s.asyncCtx, s.asyncCancel = context.WithCancel(context.Background())
	}
	base := s.asyncCtx
	s.asyncWG.Add(1)
	s.asyncMu.Unlock()

	ctx, cancel := context.WithCancel(base)
	if parent != nil {
		stop := context.AfterFunc(parent, cancel)
		origCancel := cancel
		cancel = func() {
			stop()
			origCancel()
		}
	}
	return ctx, cancel, true
}

// CloseAsync stops admitting new asynchronous import work and cancels in-flight sweeps/retries
// without blocking.
func (s *Service) CloseAsync() {
	if s == nil {
		return
	}
	s.asyncMu.Lock()
	s.draining = true
	cancel := s.asyncCancel
	s.asyncCancel = nil
	s.asyncCtx = nil
	s.asyncMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// DrainAsync stops admitting new asynchronous import work, cancels all in-flight sweeps and
// delayed settling retries, and waits until every background importer goroutine has exited.
// Admission remains closed until ResumeAsync is called.
func (s *Service) DrainAsync() {
	if s == nil {
		return
	}
	s.CloseAsync()
	s.asyncWG.Wait()
}

// ResumeAsync re-enables asynchronous import sweep admission after exclusive maintenance ends.
func (s *Service) ResumeAsync() {
	if s == nil {
		return
	}
	s.asyncMu.Lock()
	s.draining = false
	s.asyncMu.Unlock()
}

// SweepAsync launches a single-flight background import sweep. It returns "started" if one was
// launched, or "busy" if a sweep is already running; in that case one follow-up sweep is queued
// to run as soon as the current one ends, so a download that finished mid-sweep is not left
// waiting for the next scheduled run.
func (s *Service) SweepAsync(ctx context.Context) string {
	if s.sweeping.Load() {
		if s.sweepQueued.CompareAndSwap(false, true) {
			runCtx, cancel, ok := s.registerAsync(ctx)
			if !ok {
				s.sweepQueued.Store(false)
				return "busy"
			}
			go func() {
				defer s.asyncWG.Done()
				defer cancel()
				defer recoverBackground("queued import sweep")
				s.sweepWhenFree(runCtx, ctx)
			}()
		}
		return "busy"
	}
	runCtx, cancel, ok := s.registerAsync(ctx)
	if !ok {
		return "busy"
	}
	go func() {
		defer s.asyncWG.Done()
		defer cancel()
		defer recoverBackground("import sweep")
		s.sweepInBackground(runCtx, ctx)
	}()
	return "started"
}

func (s *Service) sweepWhenFree(ctx, parent context.Context) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for s.sweeping.Load() {
		select {
		case <-ctx.Done():
			s.sweepQueued.Store(false)
			return
		case <-tick.C:
		}
	}
	s.sweepQueued.Store(false)
	if ctx.Err() != nil {
		return
	}
	s.sweepInBackground(ctx, parent)
}

func (s *Service) sweepInBackground(ctx, parent context.Context) {
	rep, err := s.Sweep(ctx)
	if err != nil {
		if errors.Is(err, ErrSweepRunning) {
			// Two concurrent SweepAsync calls raced before Sweep set sweeping=true; re-queue one
			// follow-up sweep so any just-completed download is not left waiting for the timer.
			s.SweepAsync(parent)
			return
		}
		slog.Warn("background import sweep failed", "error", err)
		return
	}
	if rep.Imported > 0 || rep.Failed > 0 {
		slog.Info("background import sweep finished",
			"polled", rep.Polled, "matched", rep.Matched, "imported", rep.Imported, "skipped", rep.Skipped, "failed", rep.Failed)
	}
	var minSettling int
	for _, r := range rep.Results {
		if r.settlingWaitSec > 0 && (minSettling == 0 || r.settlingWaitSec < minSettling) {
			minSettling = r.settlingWaitSec
		}
	}
	if minSettling > 0 && ctx.Err() == nil && s.settlingRetry.CompareAndSwap(false, true) {
		wait := time.Duration(minSettling) * time.Second
		if wait > 65*time.Second {
			wait = 65 * time.Second
		}
		if settlingRetryWaitOverride > 0 {
			wait = settlingRetryWaitOverride
		}
		// Tie the delayed retry to the service's maintenance lifecycle and the caller's long-lived
		// parent context — NEVER to this sweep's own runCtx, which cancels as soon as we return.
		retryCtx, cancel, ok := s.registerAsync(parent)
		if !ok {
			s.settlingRetry.Store(false)
			return
		}
		go func() {
			defer s.asyncWG.Done()
			defer cancel()
			defer recoverBackground("settling retry")
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-retryCtx.Done():
				s.settlingRetry.Store(false)
				return
			case <-timer.C:
				// Clear the retry slot BEFORE dispatching the follow-up sweep so consecutive
				// settling delays can immediately schedule another retry without racing.
				s.settlingRetry.Store(false)
				s.SweepAsync(parent)
			}
		}()
	}
}
