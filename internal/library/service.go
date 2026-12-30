package library

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

// Options wires the registry to the rest of the server.
type Options struct {
	// MainPath returns the main library folder (the general media_dir setting or its default).
	MainPath func(context.Context) string
	// ProtectedPaths returns folders a library folder must never overlap (staging, config, backups).
	ProtectedPaths func(context.Context) []string
	// CurrentStaging returns the active staging folder so updating staging_dir does not collide with itself.
	CurrentStaging func(context.Context) string
	// ProbeTimeout bounds each folder's health probe so a hung network share cannot stall a listing.
	ProbeTimeout time.Duration
	Now          func() time.Time
}

// Service is the library folder registry.
type Service struct {
	dbm               *db.Manager
	opts              Options
	repairDone        atomic.Bool
	repairInFlight    atomic.Bool
	repairLastAttempt atomic.Int64
	probeMu           sync.Mutex
	probing           map[string]*rootProbe
}

// rootProbe is one running health probe, shared by every listing that asks while it runs.
type rootProbe struct {
	done chan struct{}
	res  RootStatus
}

// startProbe returns the running probe for the folder, starting one only when none is running,
// so a share that never answers holds a single waiting probe.
func (s *Service) startProbe(r RootFolder) *rootProbe {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if p := s.probing[r.Path]; p != nil {
		return p
	}
	p := &rootProbe{done: make(chan struct{})}
	if s.probing == nil {
		s.probing = map[string]*rootProbe{}
	}
	s.probing[r.Path] = p
	go func() {
		p.res = probeRootHook(r)
		s.probeMu.Lock()
		delete(s.probing, r.Path)
		s.probeMu.Unlock()
		close(p.done)
	}()
	return p
}

// New returns a registry backed by the main database.
func New(dbm *db.Manager, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = 3 * time.Second
	}
	return &Service{dbm: dbm, opts: opts}
}

func (s *Service) now() string { return s.opts.Now().UTC().Format(time.RFC3339Nano) }

func (s *Service) mainPath(ctx context.Context) string {
	if s.opts.MainPath == nil {
		return ""
	}
	p := strings.TrimSpace(s.opts.MainPath(ctx))
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func newRootID() (RootID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return RootID(hex.EncodeToString(b[:])), nil
}

// ValidRootID reports whether id has the shape of a server-generated folder ID.
func ValidRootID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// EnsureSeeded creates the main library folder from the media_dir setting and points both
// defaults at it the first time it runs, and keeps the main folder's path in step with that
// setting afterwards. Safe to call on every start.
func (s *Service) EnsureSeeded(ctx context.Context) error {
	want := s.mainPath(ctx)
	var mainID, mainPathNow string
	var cfgRows int
	err := s.dbm.Main.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT id FROM library_roots WHERE is_main = 1), ''),
		       COALESCE((SELECT path FROM library_roots WHERE is_main = 1), ''),
		       (SELECT COUNT(*) FROM library_root_config)`).Scan(&mainID, &mainPathNow, &cfgRows)
	if err != nil {
		return err
	}
	if mainID != "" && cfgRows == 1 && (want == "" || mainPathNow == want) {
		s.maybeRepairHistoricalDownloadRoots(ctx, mainID)
		return nil
	}
	// Folder probes stay outside the write transaction so a hung share cannot stall other writes.
	wantDev := ""
	if want != "" {
		if d, distinct, derr := rootMountDevHook(want); derr == nil && distinct {
			wantDev = d
		}
	}
	var seededMainID, markerPath string
	err = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		markerPath = ""
		now := s.now()
		var id string
		var cur string
		err := tx.QueryRowContext(ctx, "SELECT id, path FROM library_roots WHERE is_main = 1").Scan(&id, &cur)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if want == "" {
				return errors.New("main library folder is not configured")
			}
			nid, gerr := newRootID()
			if gerr != nil {
				return gerr
			}
			id = string(nid)
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO library_roots (id, label, path, media_kind, is_main, mount_dev_id, created_at, updated_at) VALUES (?, 'Main library', ?, 'any', 1, ?, ?, ?)",
				id, want, wantDev, now, now); err != nil {
				return fmt.Errorf("seed main library folder: %w", err)
			}
			markerPath = want
		case err != nil:
			return err
		case want != "" && cur != want:
			var clash int
			_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_roots WHERE path = ? AND id <> ?", want, id).Scan(&clash)
			if clash > 0 {
				slog.Warn("main library folder matches another library folder; keeping the previous path", "folder", id)
				break
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE library_roots SET path = ?, mount_dev_id = ?, revision = revision + 1, updated_at = ? WHERE id = ?", want, wantDev, now, id); err != nil {
				return err
			}
			markerPath = want
		}
		seededMainID = id
		_, err = tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO library_root_config (singleton, default_movie_root_id, default_tv_root_id) VALUES (1, ?, ?)", id, id)
		return err
	})
	if err != nil {
		return err
	}
	if markerPath != "" && seededMainID != "" {
		_ = writeRootMarkerSafe(markerPath, seededMainID)
	}
	if seededMainID != "" {
		s.maybeRepairHistoricalDownloadRoots(ctx, seededMainID)
	}
	return nil
}

const rootMarkerFilename = ".vibarr-root-id"

// statFileHook, rootMountDevHook, and repairRetryBackoff are package-level seams so tests can
// verify that unexpected filesystem errors, unmounted/swapped roots, or placeholder files leave
// historical roots unresolved and retryable without re-running on every playback request.
var (
	statFileHook       = os.Stat
	probeRootHook      = probeRoot
	rootMountDevHook   = probeRootMountDevID
	repairRetryBackoff = 30 * time.Second
)

func (s *Service) maybeRepairHistoricalDownloadRoots(ctx context.Context, mainID string) {
	if mainID == "" || s.repairDone.Load() {
		return
	}
	nowUnix := s.opts.Now().UnixNano()
	if last := s.repairLastAttempt.Load(); last > 0 && repairRetryBackoff > 0 && time.Duration(nowUnix-last) < repairRetryBackoff {
		return
	}
	if !s.repairInFlight.CompareAndSwap(false, true) {
		return
	}
	s.repairLastAttempt.Store(nowUnix)
	ok := s.repairHistoricalDownloadRoots(ctx, mainID)
	if ok {
		s.repairDone.Store(true)
	}
	s.repairInFlight.Store(false)
}

// VerifyRootMounted verifies that a configured library root is genuinely mounted and matches its
// recorded identity. It requires positive mount evidence:
//  1. A matching .vibarr-root-id marker inside rootPath (refreshing mount_dev_id across reboots;
//     rejecting mismatched/swapped markers), OR
//  2. When no marker exists yet (legacy root), a matching recorded mount_dev_id (if any) AND at
//     least one cataloged witness file (slots, episodes, or watch_media_index) verified on disk.
//
// Directories without a marker and without verified catalog witnesses (empty folders, residual
// hidden files such as Movies/.DS_Store, or unrelated files) are never trusted and never receive
// a newly written .vibarr-root-id marker. The one exception is a folder that cannot be written
// (it can never hold a marker): it is accepted on its recorded device while nothing is cataloged
// from it, and after a device change once cataloged files are found in it.
func (s *Service) VerifyRootMounted(ctx context.Context, rootID, rootPath string) bool {
	if s == nil || s.dbm == nil {
		return false
	}
	rootID = strings.TrimSpace(rootID)
	rootPath = strings.TrimSpace(rootPath)
	if rootID == "" || rootPath == "" {
		return false
	}
	fi, serr := statFileHook(rootPath)
	if serr != nil || !fi.IsDir() {
		return false
	}
	curDev, distinct, derr := rootMountDevHook(rootPath)
	if derr != nil {
		return false
	}
	var mountDevID string
	if err := s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE(mount_dev_id, '') FROM library_roots WHERE id = ?", rootID,
	).Scan(&mountDevID); err != nil {
		return false
	}
	markerPath := filepath.Join(rootPath, rootMarkerFilename)
	if lfi, lerr := os.Lstat(markerPath); lerr == nil {
		if !lfi.Mode().IsRegular() {
			return false
		}
		rawMarker, merr := os.ReadFile(markerPath)
		if merr != nil {
			return false
		}
		if strings.TrimSpace(string(rawMarker)) != rootID {
			return false
		}
		if distinct && curDev != "" && curDev != mountDevID {
			_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				_, uerr := tx.ExecContext(ctx, "UPDATE library_roots SET mount_dev_id = ? WHERE id = ?", curDev, rootID)
				return uerr
			})
		}
		return true
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return false
	}
	// No .vibarr-root-id marker present: a changed device ID is rejected, unless the folder cannot
	// be written (it can never hold a marker) and cataloged files prove it below.
	devChanged := mountDevID != "" && curDev != mountDevID
	if devChanged && diagnostics.DirWritable(rootPath) {
		return false
	}
	// Require positive witness evidence from cataloged files referencing this root.
	var witnesses []string
	wRows, werr := s.dbm.ReadMain().QueryContext(ctx, `
		SELECT file_path FROM (
			SELECT file_path FROM slots WHERE root_id = ? AND file_path <> ''
			UNION ALL
			SELECT file_path FROM episodes WHERE root_id = ? AND file_path <> ''
			UNION ALL
			SELECT rel_path AS file_path FROM watch_media_index WHERE root_id = ? AND rel_path <> ''
		) LIMIT 20`, rootID, rootID, rootID,
	)
	if werr != nil {
		return false
	}
	for wRows.Next() {
		var wp string
		if wRows.Scan(&wp) == nil && strings.TrimSpace(wp) != "" {
			witnesses = append(witnesses, wp)
		}
	}
	_ = wRows.Close()
	if len(witnesses) == 0 {
		// Nothing cataloged yet: only a read-only folder on its recorded device is accepted, so
		// its first scan can run.
		return !devChanged && !diagnostics.DirWritable(rootPath)
	}
	witnessFound := false
	for _, wp := range witnesses {
		if wfi, wserr := statFileHook(filepath.Join(rootPath, filepath.FromSlash(wp))); wserr == nil && wfi.Mode().IsRegular() {
			witnessFound = true
			break
		}
	}
	if !witnessFound {
		return false
	}
	if mountDevID == "" && distinct && curDev != "" {
		_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, uerr := tx.ExecContext(ctx, "UPDATE library_roots SET mount_dev_id = ? WHERE id = ? AND mount_dev_id = ''", curDev, rootID)
			return uerr
		})
	}
	if devChanged {
		newDev := ""
		if distinct {
			newDev = curDev
		}
		_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, uerr := tx.ExecContext(ctx, "UPDATE library_roots SET mount_dev_id = ? WHERE id = ?", newDev, rootID)
			return uerr
		})
	}
	_ = writeRootMarkerSafe(rootPath, rootID)
	return true
}

// writeRootMarkerSafe writes .vibarr-root-id without ever following a symlink at the marker path.
func writeRootMarkerSafe(rootPath, rootID string) error {
	if strings.TrimSpace(rootPath) == "" || strings.TrimSpace(rootID) == "" {
		return errors.New("invalid root marker arguments")
	}
	markerPath := filepath.Join(rootPath, rootMarkerFilename)
	if fi, err := os.Lstat(markerPath); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("refusing to write non-regular root marker at %s", markerPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	suffix, err := newRootID()
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(rootPath, rootMarkerFilename+"."+string(suffix)+".tmp")
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(rootID + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if fi, err := os.Lstat(markerPath); err == nil && !fi.Mode().IsRegular() {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("refusing to replace non-regular root marker at %s", markerPath)
	}
	if err := os.Rename(tmpPath, markerPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// repairHistoricalDownloadRoots runs until one clean pass completes to backfill immutable
// final_root_id on historical imported downloads created before library root seeding. It queries
// library_roots directly without calling ListRoots/EnsureSeeded (preventing recursion), paginates
// by id, and returns false on any transient DB error so a later EnsureSeeded call retries.
func (s *Service) repairHistoricalDownloadRoots(ctx context.Context, mainID string) bool {
	if mainID == "" {
		return false
	}
	var unbackfilled int
	if err := s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM downloads WHERE final_path <> '' AND final_root_id = '')",
	).Scan(&unbackfilled); err != nil {
		return false
	}
	if unbackfilled == 0 {
		return true
	}
	if err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE downloads
			SET final_root_id = ?, final_root_source = 'single_root'
			WHERE final_path <> '' AND final_root_id = ''
			  AND (SELECT COUNT(*) FROM library_roots) = 1`, mainID)
		return err
	}); err != nil {
		return false
	}

	// Load roots directly from SQL (never via ListRoots) to disambiguate any remaining multi-root
	// historical rows by checking mount identity and file presence outside WriteMain.
	type rootRef struct {
		id, path, mountDevID string
	}
	rRows, err := s.dbm.ReadMain().QueryContext(ctx, "SELECT id, path, COALESCE(mount_dev_id, '') FROM library_roots")
	if err != nil {
		return false
	}
	var roots []rootRef
	for rRows.Next() {
		var rr rootRef
		if err := rRows.Scan(&rr.id, &rr.path, &rr.mountDevID); err != nil {
			_ = rRows.Close()
			return false
		}
		roots = append(roots, rr)
	}
	if err := rRows.Err(); err != nil {
		_ = rRows.Close()
		return false
	}
	_ = rRows.Close()
	if len(roots) <= 1 {
		return true
	}

	// Verify positive mount identity for every configured root BEFORE attempting uniqueness checks.
	for i := range roots {
		if !s.VerifyRootMounted(ctx, roots[i].id, roots[i].path) {
			return false
		}
	}

	var lastID int64
	hadStatErr := false
	for {
		type pending struct {
			id        int64
			finalPath string
		}
		rows, err := s.dbm.ReadMain().QueryContext(ctx,
			"SELECT id, final_path FROM downloads WHERE id > ? AND final_path <> '' AND final_root_id = '' ORDER BY id ASC LIMIT 500",
			lastID,
		)
		if err != nil {
			return false
		}
		var todo []pending
		for rows.Next() {
			var p pending
			if err := rows.Scan(&p.id, &p.finalPath); err != nil {
				_ = rows.Close()
				return false
			}
			todo = append(todo, p)
			lastID = p.id
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return false
		}
		_ = rows.Close()
		if len(todo) == 0 {
			return !hadStatErr
		}
		resolved := map[int64]string{}
		for _, p := range todo {
			var matchID string
			matches := 0
			rootErr := false
			for _, r := range roots {
				full := filepath.Join(r.path, filepath.FromSlash(p.finalPath))
				fi, serr := statFileHook(full)
				if serr == nil {
					if fi.Mode().IsRegular() {
						matchID = r.id
						matches++
					}
				} else if !errors.Is(serr, os.ErrNotExist) {
					// Unexpected I/O, permission, or disconnected NAS error: cannot prove uniqueness;
					// leave this row unresolved and keep repair retryable on a later boot/EnsureSeeded.
					rootErr = true
					hadStatErr = true
					break
				}
			}
			if !rootErr && matches == 1 && matchID != "" {
				resolved[p.id] = matchID
			}
		}
		if len(resolved) > 0 {
			if err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				for dlID, rid := range resolved {
					if _, err := tx.ExecContext(ctx, "UPDATE downloads SET final_root_id = ?, final_root_source = 'disk_unique' WHERE id = ? AND final_root_id = ''", rid, dlID); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return false
			}
		}
		if len(todo) < 500 {
			return !hadStatErr
		}
	}
}

const rootColumns = "r.id, r.label, r.path, r.media_kind, r.is_main, r.revision, r.created_at, r.updated_at, " +
	"COALESCE(c.default_movie_root_id, ''), COALESCE(c.default_tv_root_id, '')"

const rootFrom = " FROM library_roots r LEFT JOIN library_root_config c ON c.singleton = 1"

type rowScanner interface{ Scan(dest ...any) error }

func scanRoot(sc rowScanner) (RootFolder, error) {
	var r RootFolder
	var isMain int
	var defMovie, defTV string
	if err := sc.Scan(&r.ID, &r.Label, &r.Path, &r.MediaKind, &isMain, &r.Revision, &r.CreatedAt, &r.UpdatedAt, &defMovie, &defTV); err != nil {
		return RootFolder{}, err
	}
	r.IsMain = isMain == 1
	r.DefaultFor = []string{}
	if defMovie == string(r.ID) {
		r.DefaultFor = append(r.DefaultFor, KindMovie)
	}
	if defTV == string(r.ID) {
		r.DefaultFor = append(r.DefaultFor, KindTV)
	}
	return r, nil
}

// ListRoots returns every library folder, main folder first.
func (s *Service) ListRoots(ctx context.Context) ([]RootFolder, error) {
	if err := s.EnsureSeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := s.dbm.Main.QueryContext(ctx, "SELECT "+rootColumns+rootFrom+" ORDER BY r.is_main DESC, r.created_at ASC, r.id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RootFolder{}
	for rows.Next() {
		r, err := scanRoot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Root returns one library folder.
func (s *Service) Root(ctx context.Context, id RootID) (RootFolder, error) {
	if !ValidRootID(string(id)) {
		return RootFolder{}, ErrRootNotFound
	}
	if err := s.EnsureSeeded(ctx); err != nil {
		return RootFolder{}, err
	}
	r, err := scanRoot(s.dbm.Main.QueryRowContext(ctx, "SELECT "+rootColumns+rootFrom+" WHERE r.id = ?", string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return RootFolder{}, ErrRootNotFound
	}
	return r, err
}

// MainRoot returns the main library folder.
func (s *Service) MainRoot(ctx context.Context) (RootFolder, error) {
	if err := s.EnsureSeeded(ctx); err != nil {
		return RootFolder{}, err
	}
	r, err := scanRoot(s.dbm.Main.QueryRowContext(ctx, "SELECT "+rootColumns+rootFrom+" WHERE r.is_main = 1"))
	if errors.Is(err, sql.ErrNoRows) {
		return RootFolder{}, ErrRootNotFound
	}
	return r, err
}

// DefaultRoot returns the configured default library folder for kind ("movie" or "tv"),
// falling back to MainRoot when unset, missing, or incompatible.
func (s *Service) DefaultRoot(ctx context.Context, kind string) (RootFolder, error) {
	if err := s.EnsureSeeded(ctx); err != nil {
		return RootFolder{}, err
	}
	norm, err := normalizeKind(kind)
	if err != nil {
		return s.MainRoot(ctx)
	}
	col := ""
	switch norm {
	case KindMovie:
		col = "default_movie_root_id"
	case KindTV:
		col = "default_tv_root_id"
	default:
		return s.MainRoot(ctx)
	}
	var id string
	if qerr := s.dbm.Main.QueryRowContext(ctx,
		"SELECT COALESCE("+col+", '') FROM library_root_config WHERE singleton = 1",
	).Scan(&id); qerr == nil && id != "" {
		if r, rerr := s.Root(ctx, RootID(id)); rerr == nil && r.Accepts(norm) {
			return r, nil
		}
	}
	return s.MainRoot(ctx)
}

// Revision is a fingerprint of the whole registry; mutations may require it to match.
func (s *Service) Revision(ctx context.Context) (int64, error) {
	var rev int64
	err := s.dbm.Main.QueryRowContext(ctx,
		"SELECT COALESCE((SELECT SUM(revision) FROM library_roots), 0) + COALESCE((SELECT revision FROM library_root_config), 0) + (SELECT COUNT(*) FROM library_roots)").Scan(&rev)
	return rev, err
}

// AddInput describes a new library folder.
type AddInput struct {
	Path      string
	Label     string
	MediaKind string
}

func normalizeKind(k string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "", KindAny:
		return KindAny, nil
	case KindMovie, "movies":
		return KindMovie, nil
	case KindTV, "shows", "series":
		return KindTV, nil
	case KindPhotos, "photo", "pictures", "images", "gifs":
		return KindPhotos, nil
	}
	return "", fmt.Errorf("%w: media kind must be any, movie, tv or photos", ErrRootInvalid)
}

func cleanLabel(label, fallbackPath string) string {
	label = strings.TrimSpace(label)
	var b strings.Builder
	for _, r := range label {
		if !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	label = b.String()
	if len([]rune(label)) > 60 {
		label = string([]rune(label)[:60])
	}
	if label == "" {
		label = filepath.Base(fallbackPath)
	}
	return label
}

// CheckCandidate validates a prospective library folder without saving it. ignore skips one
// existing folder (the folder being edited).
func (s *Service) CheckCandidate(ctx context.Context, rawPath string, ignore RootID) (clean string, err error) {
	clean, real, err := checkRootPath(rawPath)
	if err != nil {
		return "", err
	}
	if err := s.checkNoOverlap(ctx, real, ignore); err != nil {
		return "", err
	}
	return clean, nil
}

func (s *Service) checkNoOverlap(ctx context.Context, real string, ignore RootID) error {
	if s.opts.ProtectedPaths != nil {
		for _, p := range s.opts.ProtectedPaths(ctx) {
			if pr := realOrClean(p); pr != "" && overlaps(pr, real) {
				return fmt.Errorf("%w: it overlaps the staging, config or backup folder", ErrRootOverlap)
			}
		}
	}
	roots, err := s.ListRoots(ctx)
	if err != nil {
		return err
	}
	for _, r := range roots {
		if r.ID == ignore {
			continue
		}
		if other := realOrClean(r.Path); other != "" && overlaps(other, real) {
			return fmt.Errorf("%w: it is the same as, inside, or contains %q", ErrRootOverlap, r.Label)
		}
	}
	return nil
}

// CheckSettingsPaths refuses a new main folder (media_dir) or staging folder that targets
// an OS system folder or overlaps protected folders (config, backups, staging) or library roots.
// Empty arguments are not being changed.
func (s *Service) CheckSettingsPaths(ctx context.Context, mediaDir, stagingDir string) error {
	var mediaReal, stagingReal string
	if mediaDir != "" {
		_, real, err := checkSettingsPath(mediaDir)
		if err != nil {
			return err
		}
		mediaReal = real
	}
	if stagingDir != "" {
		_, real, err := checkSettingsPath(stagingDir)
		if err != nil {
			return err
		}
		stagingReal = real
	}
	if mediaReal != "" && stagingReal != "" && overlaps(mediaReal, stagingReal) {
		return fmt.Errorf("%w: the main library folder and staging folder cannot overlap", ErrRootOverlap)
	}

	var curStagingReal string
	if s.opts.CurrentStaging != nil {
		curStagingReal = realOrClean(s.opts.CurrentStaging(ctx))
	}
	if s.opts.ProtectedPaths != nil {
		for _, p := range s.opts.ProtectedPaths(ctx) {
			pr := realOrClean(p)
			if pr == "" {
				continue
			}
			isCurStaging := curStagingReal != "" && samePath(pr, curStagingReal)
			if mediaReal != "" && !(isCurStaging && stagingReal != "") && overlaps(pr, mediaReal) {
				return fmt.Errorf("%w: the main library folder cannot overlap the staging, config or backup folder", ErrRootOverlap)
			}
			if stagingReal != "" && !isCurStaging && overlaps(pr, stagingReal) {
				return fmt.Errorf("%w: the staging folder cannot overlap the config or backup folder", ErrRootOverlap)
			}
		}
	}

	roots, err := s.ListRoots(ctx)
	if err != nil {
		return err
	}
	for _, r := range roots {
		other := realOrClean(r.Path)
		if other == "" {
			continue
		}
		if r.IsMain {
			if stagingReal != "" && mediaReal == "" && overlaps(other, stagingReal) {
				return fmt.Errorf("%w: the staging folder would overlap the main library folder", ErrRootOverlap)
			}
			continue
		}
		if mediaReal != "" && overlaps(other, mediaReal) {
			return fmt.Errorf("%w: the main library folder would overlap %q", ErrRootOverlap, r.Label)
		}
		if stagingReal != "" && overlaps(other, stagingReal) {
			return fmt.Errorf("%w: the staging folder would overlap %q", ErrRootOverlap, r.Label)
		}
	}
	return nil
}

// AddRoot registers an existing folder. It creates the Movies and/or TV subfolders the importer
// uses so an empty new folder is not mistaken for an unmounted share.
func (s *Service) AddRoot(ctx context.Context, in AddInput) (RootFolder, error) {
	kind, err := normalizeKind(in.MediaKind)
	if err != nil {
		return RootFolder{}, err
	}
	clean, err := s.CheckCandidate(ctx, in.Path, "")
	if err != nil {
		return RootFolder{}, err
	}
	id, err := newRootID()
	if err != nil {
		return RootFolder{}, err
	}
	label := cleanLabel(in.Label, clean)
	realClean := realOrClean(clean)
	// Resolve existing root paths and mount device outside the SQLite write transaction so a
	// slow or hung network share never blocks other database writers.
	resolvedExisting := map[string]string{}
	if preRoots, rerr := s.ListRoots(ctx); rerr == nil {
		for _, r := range preRoots {
			resolvedExisting[r.Path] = realOrClean(r.Path)
		}
	}
	mountDev := ""
	if dev, distinct, derr := rootMountDevHook(clean); derr == nil && distinct {
		mountDev = dev
	}
	var errRetryResolve = errors.New("resolve newly added root")
	for attempt := 0; attempt < 4; attempt++ {
		var unresolved []string
		err = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			rows, qerr := tx.QueryContext(ctx, "SELECT label, path FROM library_roots")
			if qerr != nil {
				return qerr
			}
			var existing []struct{ label, path string }
			for rows.Next() {
				var lbl, p string
				if serr := rows.Scan(&lbl, &p); serr != nil {
					_ = rows.Close()
					return serr
				}
				existing = append(existing, struct{ label, path string }{label: lbl, path: p})
			}
			if rerr := rows.Err(); rerr != nil {
				_ = rows.Close()
				return rerr
			}
			_ = rows.Close()
			if len(existing) >= MaxRoots {
				return ErrRootLimit
			}
			for _, ex := range existing {
				if ex.path == clean {
					return fmt.Errorf("%w: this folder is already registered", ErrRootOverlap)
				}
				other, ok := resolvedExisting[ex.path]
				if !ok {
					unresolved = append(unresolved, ex.path)
					continue
				}
				if other != "" && overlaps(other, realClean) {
					return fmt.Errorf("%w: it is the same as, inside, or contains %q", ErrRootOverlap, ex.label)
				}
			}
			if len(unresolved) > 0 {
				return errRetryResolve
			}
			now := s.now()
			_, err := tx.ExecContext(ctx,
				"INSERT INTO library_roots (id, label, path, media_kind, is_main, mount_dev_id, created_at, updated_at) VALUES (?, ?, ?, ?, 0, ?, ?, ?)",
				string(id), label, clean, kind, mountDev, now, now)
			return err
		})
		if !errors.Is(err, errRetryResolve) {
			break
		}
		for _, p := range unresolved {
			resolvedExisting[p] = realOrClean(p)
		}
	}
	if errors.Is(err, errRetryResolve) {
		err = errors.New("library folders changed concurrently; please try again")
	}
	if err != nil {
		return RootFolder{}, err
	}
	if merr := writeRootMarkerSafe(clean, string(id)); merr != nil {
		slog.Warn("could not write the library folder marker", "folder", string(id), "err", merr)
	}
	for _, sub := range kindFolders(kind) {
		if mkErr := os.Mkdir(filepath.Join(clean, sub), 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			slog.Warn("could not create library subfolder", "folder", string(id), "sub", sub, "err", mkErr)
		}
	}
	return s.Root(ctx, id)
}

func kindFolders(kind string) []string {
	switch kind {
	case KindMovie:
		return []string{"Movies"}
	case KindTV:
		return []string{"TV"}
	case KindPhotos:
		return nil
	default:
		return []string{"Movies", "TV"}
	}
}

// UpdateInput changes a folder's label or accepted media kind. Nil fields stay as they are.
type UpdateInput struct {
	Label     *string
	MediaKind *string
	Revision  int64
}

// UpdateRoot edits a library folder. A folder that is the default for a kind cannot stop accepting it.
func (s *Service) UpdateRoot(ctx context.Context, id RootID, in UpdateInput) (RootFolder, error) {
	cur, err := s.Root(ctx, id)
	if err != nil {
		return RootFolder{}, err
	}
	if in.Revision > 0 && in.Revision != cur.Revision {
		return RootFolder{}, ErrStaleRevision
	}
	label := cur.Label
	if in.Label != nil {
		label = cleanLabel(*in.Label, cur.Path)
	}
	kind := cur.MediaKind
	if in.MediaKind != nil {
		if kind, err = normalizeKind(*in.MediaKind); err != nil {
			return RootFolder{}, err
		}
		if cur.IsMain && kind != KindAny {
			return RootFolder{}, fmt.Errorf("%w: the main library folder accepts every kind of media", ErrKindMismatch)
		}
		for _, d := range cur.DefaultFor {
			if kind != KindAny && kind != d {
				return RootFolder{}, fmt.Errorf("%w: pick another default for %s first", ErrKindMismatch, d)
			}
		}
	}
	err = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if in.MediaKind != nil && kind != KindAny {
			var defMovie, defTV string
			if qerr := tx.QueryRowContext(ctx,
				"SELECT COALESCE(default_movie_root_id, ''), COALESCE(default_tv_root_id, '') FROM library_root_config WHERE singleton = 1",
			).Scan(&defMovie, &defTV); qerr == nil {
				if defMovie == string(id) && kind != KindMovie {
					return fmt.Errorf("%w: pick another default for %s first", ErrKindMismatch, KindMovie)
				}
				if defTV == string(id) && kind != KindTV {
					return fmt.Errorf("%w: pick another default for %s first", ErrKindMismatch, KindTV)
				}
			}
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE library_roots SET label = ?, media_kind = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?",
			label, kind, s.now(), string(id), cur.Revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrStaleRevision
		}
		return nil
	})
	if err != nil {
		return RootFolder{}, err
	}
	return s.Root(ctx, id)
}

// SetDefault makes id the folder new titles of kind ("movie" or "tv") are placed in.
// Titles that already have a folder keep it.
func (s *Service) SetDefault(ctx context.Context, kind string, id RootID) error {
	if kind != KindMovie && kind != KindTV {
		return fmt.Errorf("%w: kind must be movie or tv", ErrRootInvalid)
	}
	r, err := s.Root(ctx, id)
	if err != nil {
		return err
	}
	if !r.Accepts(kind) {
		return ErrKindMismatch
	}
	col := "default_movie_root_id"
	if kind == KindTV {
		col = "default_tv_root_id"
	}
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var curKind string
		if qerr := tx.QueryRowContext(ctx, "SELECT media_kind FROM library_roots WHERE id = ?", string(id)).Scan(&curKind); qerr != nil {
			if errors.Is(qerr, sql.ErrNoRows) {
				return ErrRootNotFound
			}
			return qerr
		}
		if curKind != KindAny && curKind != kind {
			return ErrKindMismatch
		}
		_, err := tx.ExecContext(ctx, "UPDATE library_root_config SET "+col+" = ?, revision = revision + 1 WHERE singleton = 1", string(id))
		return err
	})
}

// RootUsage counts what still depends on a folder.
func (s *Service) RootUsage(ctx context.Context, id RootID) (Usage, error) {
	r, err := s.Root(ctx, id)
	if err != nil {
		return Usage{}, err
	}
	return s.usage(ctx, s.dbm.Main, r)
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) usage(ctx context.Context, q queryer, r RootFolder) (Usage, error) {
	u := Usage{IsMain: r.IsMain, DefaultFor: append([]string{}, r.DefaultFor...)}
	err := q.QueryRowContext(ctx, `
		SELECT
		  (SELECT COUNT(*) FROM title_locations WHERE root_id = ?1),
		  (SELECT COUNT(*) FROM slots WHERE root_id = ?1 AND file_path <> '') + (SELECT COUNT(*) FROM episodes WHERE root_id = ?1 AND file_path <> '')
		    + (SELECT COUNT(*) FROM channel_items WHERE root_id = ?1 AND file_path <> ''),
		  (SELECT COUNT(*) FROM library_trash WHERE root_id = ?1 AND restored_at = '' AND purged_at = '')`,
		string(r.ID)).Scan(&u.Titles, &u.Files, &u.Trash)
	return u, err
}

// DeleteRoot unregisters an unused folder. Files on disk are never touched.
func (s *Service) DeleteRoot(ctx context.Context, id RootID, revision int64) error {
	r, err := s.Root(ctx, id)
	if err != nil {
		return err
	}
	if r.IsMain {
		return ErrMainRoot
	}
	if revision > 0 && revision != r.Revision {
		return ErrStaleRevision
	}
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		cur, err := scanRoot(tx.QueryRowContext(ctx, "SELECT "+rootColumns+rootFrom+" WHERE r.id = ?", string(id)))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRootNotFound
		}
		if err != nil {
			return err
		}
		u, err := s.usage(ctx, tx, cur)
		if err != nil {
			return err
		}
		if u.InUse() {
			return ErrRootInUse
		}
		for _, q := range []string{
			"UPDATE slots SET root_id = NULL WHERE root_id = ? AND file_path = ''",
			"UPDATE episodes SET root_id = NULL WHERE root_id = ? AND file_path = ''",
			"UPDATE channel_items SET root_id = NULL WHERE root_id = ? AND file_path = ''",
			"UPDATE library_trash SET root_id = NULL WHERE root_id = ? AND (restored_at <> '' OR purged_at <> '')",
		} {
			if _, err := tx.ExecContext(ctx, q, string(id)); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM library_roots WHERE id = ? AND is_main = 0 AND revision = ?", string(id), cur.Revision)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrRootInUse, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrStaleRevision
		}
		return nil
	})
}

// Statuses returns every folder with live health and usage. Each probe is time-boxed.
func (s *Service) Statuses(ctx context.Context) ([]RootStatus, error) {
	roots, err := s.ListRoots(ctx)
	if err != nil {
		return nil, err
	}
	var mainID RootID
	for _, r := range roots {
		if r.IsMain {
			mainID = r.ID
		}
	}
	counts, err := s.titleAndFileCounts(ctx, mainID)
	if err != nil {
		return nil, err
	}
	out := make([]RootStatus, len(roots))
	probes := make([]*rootProbe, len(roots))
	for i, r := range roots {
		out[i] = RootStatus{RootFolder: r}
		c := counts[r.ID]
		out[i].TitleCount, out[i].FileCount = c[0], c[1]
		probes[i] = s.startProbe(r)
	}
	deadline := time.NewTimer(s.opts.ProbeTimeout)
	defer deadline.Stop()
	expired := false
	for i := range probes {
		var p RootStatus
		got := false
		if !expired {
			select {
			case <-probes[i].done:
				p, got = probes[i].res, true
			case <-deadline.C:
				expired = true
			case <-ctx.Done():
				return out, ctx.Err()
			}
		}
		if !got && expired {
			select {
			case <-probes[i].done:
				p, got = probes[i].res, true
			default:
			}
		}
		if !got {
			out[i].Problem = "the folder is not responding"
			continue
		}
		out[i].Online, out[i].Writable, out[i].FreeBytes, out[i].TotalBytes, out[i].Problem = p.Online, p.Writable, p.FreeBytes, p.TotalBytes, p.Problem
		if p.NotCreated && out[i].IsMain && out[i].TitleCount == 0 && out[i].FileCount == 0 && s.libraryEmpty(ctx) {
			out[i].NotCreated = true
			out[i].Problem = "the folder does not exist yet; create it or choose another folder"
		}
	}
	return out, nil
}

func probeRoot(r RootFolder) RootStatus {
	st := RootStatus{RootFolder: r}
	info, err := os.Stat(r.Path)
	if err != nil {
		st.Problem = "the folder cannot be reached (is the drive or share mounted?)"
		if errors.Is(err, fs.ErrNotExist) {
			st.NotCreated = true
		}
		return st
	}
	if !info.IsDir() {
		st.Problem = "the path is not a folder"
		return st
	}
	st.Online = true
	st.Writable = diagnostics.DirWritable(r.Path)
	if !st.Writable {
		st.Problem = "Vibarr cannot write to this folder"
	}
	if free, err := diagnostics.FreeBytes(r.Path); err == nil {
		st.FreeBytes = free
	}
	if gb, err := diagnostics.TotalSpaceGB(r.Path); err == nil && gb > 0 {
		st.TotalBytes = uint64(gb * (1 << 30))
	}
	return st
}

// libraryEmpty is true when no title has been added yet, so a missing folder was never in use.
func (s *Service) libraryEmpty(ctx context.Context) bool {
	var n int
	return s.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM titles").Scan(&n) == nil && n == 0
}

// titleAndFileCounts returns, per folder, how many titles live there and how many files it holds.
func (s *Service) titleAndFileCounts(ctx context.Context, mainID RootID) (map[RootID][2]int, error) {
	out := map[RootID][2]int{}
	rows, err := s.dbm.ReadMain().QueryContext(ctx, `
		SELECT COALESCE(NULLIF(eff, ''), ?), COUNT(DISTINCT title_id), COUNT(*) FROM (
		  SELECT `+effectiveRootExpr("sl")+` AS eff, sl.title_id FROM slots sl WHERE sl.file_path <> ''
		  UNION ALL SELECT `+effectiveRootExpr("ep")+`, ep.title_id FROM episodes ep WHERE ep.file_path <> ''
		  UNION ALL SELECT `+effectiveRootExpr("ci")+`, ci.title_id FROM channel_items ci WHERE ci.file_path <> ''
		) GROUP BY 1`, string(mainID))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var titles, files int
		if err := rows.Scan(&id, &titles, &files); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[RootID(id)] = [2]int{titles, files}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.dbm.ReadMain().QueryContext(ctx, `
		SELECT tl.root_id, COUNT(*) FROM title_locations tl
		WHERE NOT EXISTS (SELECT 1 FROM slots WHERE title_id = tl.title_id AND file_path <> '')
		  AND NOT EXISTS (SELECT 1 FROM episodes WHERE title_id = tl.title_id AND file_path <> '')
		  AND NOT EXISTS (SELECT 1 FROM channel_items WHERE title_id = tl.title_id AND file_path <> '')
		GROUP BY tl.root_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		c := out[RootID(id)]
		c[0] += n
		out[RootID(id)] = c
	}
	return out, rows.Err()
}

// effectiveRootExpr is the folder a file row lives in: its own root_id, else its title's folder,
// else an empty string for the main folder.
func effectiveRootExpr(alias string) string {
	return "COALESCE(" + alias + ".root_id, (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = " + alias + ".title_id), '')"
}
