package cleanup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/fserr"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

const (
	TrashDirName              = ".vibarr-trash"
	DefaultTrashRetentionDays = 7
)

var (
	ErrTrashNotFound    = errors.New("recycle bin item not found or already processed")
	ErrRestoreCollision = errors.New("a file already exists at the original destination path")
	// ErrRestoreInUse means the library entry of the file has another file or a running download by now.
	ErrRestoreInUse    = errors.New("not restored: this title already has another file, or a download for it is running")
	ErrLeavingNotFound = errors.New("leaving soon item not found")
	// ErrOtherMount means the file sits on a different mount than the recycle bin of its library folder.
	ErrOtherMount = errors.New("not moved: this file is on a different drive or mount than the top of its library folder, where the recycle bin is")
)

// renameIntoTrash is a variable so tests can fail the move.
var renameIntoTrash = os.Rename

type TrashItem struct {
	ID              int64  `json:"id"`
	OriginalRelPath string `json:"original_rel_path"`
	TrashRelPath    string `json:"trash_rel_path"`
	TitleID         int64  `json:"title_id"`
	EpisodeID       int64  `json:"episode_id"`
	SlotID          int64  `json:"slot_id,omitempty"`
	MediaType       string `json:"media_type"`
	TitleName       string `json:"title_name"`
	SizeBytes       int64  `json:"size_bytes"`
	Reason          string `json:"reason"`
	RuleID          int64  `json:"rule_id"`
	TrashedAt       string `json:"trashed_at"`
	ExpiresAt       string `json:"expires_at"`
	RestoredAt      string `json:"restored_at,omitempty"`
	PurgedAt        string `json:"purged_at,omitempty"`
}

type LeavingSoonItem struct {
	ID             int64  `json:"id"`
	RuleID         int64  `json:"rule_id"`
	Kind           string `json:"kind"`
	ItemID         int64  `json:"item_id"`
	TitleID        int64  `json:"title_id"`
	TMDBID         int64  `json:"tmdb_id,omitempty"`
	MediaType      string `json:"media_type,omitempty"`
	Year           int    `json:"year,omitempty"`
	RelPath        string `json:"rel_path"`
	TitleName      string `json:"title_name"`
	PosterURL      string `json:"poster_url,omitempty"`
	SizeBytes      int64  `json:"size_bytes"`
	FirstFlaggedAt string `json:"first_flagged_at"`
	DeleteAfterAt  string `json:"delete_after_at"`
	Status         string `json:"status"`
	UpdatedAt      string `json:"updated_at"`
}

type StorageSnapshot struct {
	Day                 string `json:"day"`
	VolumeKey           string `json:"volume_key"`
	FreeBytes           int64  `json:"free_bytes"`
	TotalBytes          int64  `json:"total_bytes"`
	LibraryBytes        int64  `json:"library_bytes"`
	ReclaimedBytes      int64  `json:"reclaimed_bytes"`
	ConvertedSavedBytes int64  `json:"converted_saved_bytes"`
	TrashBytes          int64  `json:"trash_bytes"`
	CreatedAt           string `json:"created_at"`
}

func randomHex4() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

func resolveRealMediaRoot(mediaDir string) (string, error) {
	root := strings.TrimSpace(mediaDir)
	if root == "" || isFilesystemRoot(root) {
		return "", ErrMediaDirUnset
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absRoot)
}

// resolveTrashAbs verifies trashRel is a direct file inside <realRoot>/.vibarr-trash/ with no symlinks or traversal.
func resolveTrashAbs(realRoot, trashRel string) (string, error) {
	slash := filepath.ToSlash(strings.TrimSpace(trashRel))
	prefix := TrashDirName + "/"
	if !strings.HasPrefix(slash, prefix) {
		return "", errors.New("invalid recycle bin path")
	}
	base := strings.TrimPrefix(slash, prefix)
	if base == "" || strings.Contains(base, "/") || strings.Contains(base, "\\") || base == "." || base == ".." || strings.ContainsRune(base, '\x00') {
		return "", errors.New("invalid recycle bin filename")
	}
	trashDir := filepath.Join(realRoot, TrashDirName)
	if lfi, err := os.Lstat(trashDir); err == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("recycle bin directory is a symlink")
	}
	full := filepath.Join(trashDir, base)
	if !player.IsContained(trashDir, full) {
		return "", errors.New("recycle bin path escape")
	}
	if lfi, err := os.Lstat(full); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("recycle bin entry is a symlink")
		}
		if !lfi.Mode().IsRegular() {
			return "", errors.New("recycle bin entry is not a regular file")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return full, nil
}

// renameNoClobber moves src to dst without overwriting an existing file at dst.
// Uses atomic hardlink + unlink so a file written concurrently at dst is never clobbered.
func renameNoClobber(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrRestoreCollision
		}
		if _, serr := os.Lstat(dst); serr == nil {
			return ErrRestoreCollision
		}
		return os.Rename(src, dst)
	}
	if err := os.Remove(src); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// moveToTrash performs a same-volume rename into <media_dir>/.vibarr-trash/ and records a library_trash row.
// If the DB write fails, the file is immediately moved back so disk and database never diverge.
func (s *Service) moveToTrash(ctx context.Context, mediaDir string, rootID library.RootID, targetAbs string, expectedInfo fs.FileInfo, it RunItem, ruleID, sizeBytes int64) error {
	_, err := s.moveToTrashFor(ctx, mediaDir, rootID, targetAbs, expectedInfo, it, ruleID, sizeBytes, "cleanup")
	return err
}

func (s *Service) moveToTrashFor(ctx context.Context, mediaDir string, rootID library.RootID, targetAbs string, expectedInfo fs.FileInfo, it RunItem, ruleID, sizeBytes int64, reason string) (int64, error) {
	realRoot, err := resolveRealMediaRoot(mediaDir)
	if err != nil {
		return 0, err
	}
	trashDir := filepath.Join(realRoot, TrashDirName)
	if lfi, lerr := os.Lstat(trashDir); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return 0, errors.New("refusing to use symlinked recycle bin directory")
	}
	if err := os.MkdirAll(trashDir, 0o755); err != nil {
		return 0, fmt.Errorf("create recycle bin: %w", err)
	}
	now := s.now().UTC()
	baseName := filepath.Base(filepath.FromSlash(it.RelPath))
	if baseName == "" || baseName == "." || baseName == ".." {
		baseName = "media.mkv"
	}
	prefix := fmt.Sprintf("%s_%s_", now.Format("20060102T150405Z"), randomHex4())
	if maxBase := 240 - len(prefix); len(baseName) > maxBase && maxBase > 16 {
		ext := filepath.Ext(baseName)
		if len(ext) > 16 || ext == baseName {
			ext = ""
		}
		stem := strings.TrimSuffix(baseName, ext)
		if keep := maxBase - len(ext); keep > 0 && len(stem) > keep {
			// Truncate on UTF-8 rune boundaries so multi-byte titles never produce invalid filenames.
			var b strings.Builder
			for _, r := range stem {
				if b.Len()+len(string(r)) > keep {
					break
				}
				b.WriteRune(r)
			}
			stem = b.String()
		}
		baseName = stem + ext
	}
	trashName := prefix + baseName
	trashRel := TrashDirName + "/" + trashName
	trashAbs := filepath.Join(trashDir, trashName)

	origInfo, lerr := os.Lstat(targetAbs)
	if lerr != nil {
		return 0, fmt.Errorf("stat media before recycle bin move: %w", lerr)
	}
	if origInfo.Mode()&os.ModeSymlink != 0 || !origInfo.Mode().IsRegular() {
		return 0, errors.New("refusing to move symlink or non-regular file into recycle bin")
	}
	if expectedInfo != nil && !os.SameFile(expectedInfo, origInfo) {
		return 0, errors.New("refusing recycle bin move: file changed after safety check")
	}

	if err := renameIntoTrash(targetAbs, trashAbs); err != nil {
		if fserr.IsCrossDevice(err) {
			return 0, ErrOtherMount
		}
		return 0, fmt.Errorf("move to recycle bin: %w", err)
	}
	movedInfo, merr := os.Lstat(trashAbs)
	if merr != nil || !os.SameFile(origInfo, movedInfo) {
		_ = renameNoClobber(trashAbs, targetAbs)
		return 0, errors.New("refusing recycle bin move: file identity changed concurrently")
	}

	mediaType := "movie"
	var episodeID, slotID int64
	if it.Kind == "episode" {
		mediaType = "tv"
		episodeID = it.ItemID
	} else if it.Kind == "slot" {
		slotID = it.ItemID
	}
	trashedAt := now.Format(time.RFC3339)
	expiresAt := now.AddDate(0, 0, DefaultTrashRetentionDays).Format(time.RFC3339)

	// Detach DB recording from caller cancellation so a file already moved into .vibarr-trash is
	// reliably tracked; if the DB insert still fails, surface any rollback rename failure explicitly.
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer wcancel()
	var trashID int64
	if err := s.dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(wctx,
			`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, slot_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at, root_id)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))
			 RETURNING id`,
			it.RelPath, trashRel, it.TitleID, episodeID, slotID, mediaType, it.TitleName, sizeBytes, reason, ruleID, trashedAt, expiresAt, string(rootID),
		).Scan(&trashID)
	}); err != nil {
		if rerr := renameNoClobber(trashAbs, targetAbs); rerr != nil {
			return 0, fmt.Errorf("record recycle bin item (%w) and rollback rename failed (%v)", err, rerr)
		}
		return 0, fmt.Errorf("record recycle bin item: %w", err)
	}
	return trashID, nil
}

// KeepTrashedTitleFiles marks recycle-bin entries of a kept title so dry-run cleanup never auto-purges them.
func (s *Service) KeepTrashedTitleFiles(ctx context.Context, titleID int64) {
	if titleID <= 0 {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx,
			"UPDATE library_trash SET reason = 'cleanup' WHERE title_id = ? AND reason = ? AND restored_at = '' AND purged_at = ''",
			titleID, reasonTitleDeleted,
		)
		return err
	})
}

// ListTrash returns every active (not restored, not purged) recycle bin item, newest first. It has no
// row limit: a file missing from the list would be purged without the owner ever seeing it.
func (s *Service) ListTrash(ctx context.Context) ([]TrashItem, error) {
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		`SELECT id, original_rel_path, trash_rel_path, title_id, episode_id, slot_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at
		 FROM library_trash
		 WHERE restored_at = '' AND purged_at = ''
		 ORDER BY id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrashItem{}
	for rows.Next() {
		var it TrashItem
		if err := rows.Scan(&it.ID, &it.OriginalRelPath, &it.TrashRelPath, &it.TitleID, &it.EpisodeID, &it.SlotID, &it.MediaType, &it.TitleName, &it.SizeBytes, &it.Reason, &it.RuleID, &it.TrashedAt, &it.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RestoreTrashItem moves a quarantined media file back to its original location and restores its library DB row.
func (s *Service) RestoreTrashItem(ctx context.Context, trashID int64) (TrashItem, error) {
	if !s.mu.TryLock() {
		return TrashItem{}, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.restoreTrashItemLocked(ctx, trashID)
}

// restorableSQL matches a library row that has no file and no download on its way: one whose file was
// removed, also when a new download of it was tried since and failed.
const restorableSQL = "(status = 'pruned' OR (status = 'missing' AND file_path = ''))"

func (s *Service) restoreTrashItemLocked(ctx context.Context, trashID int64) (TrashItem, error) {

	var item TrashItem
	var rootID string
	err := s.dbm.ReadMain().QueryRowContext(ctx,
		`SELECT id, original_rel_path, trash_rel_path, title_id, episode_id, slot_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at, COALESCE(root_id, '')
		 FROM library_trash
		 WHERE id = ? AND restored_at = '' AND purged_at = ''`,
		trashID,
	).Scan(&item.ID, &item.OriginalRelPath, &item.TrashRelPath, &item.TitleID, &item.EpisodeID, &item.SlotID, &item.MediaType, &item.TitleName, &item.SizeBytes, &item.Reason, &item.RuleID, &item.TrashedAt, &item.ExpiresAt, &rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return TrashItem{}, ErrTrashNotFound
	}
	if err != nil {
		return TrashItem{}, err
	}

	mediaDir, err := s.mainFolder(ctx)
	if err != nil {
		return TrashItem{}, err
	}
	if mediaDir, err = s.trashFolder(ctx, rootID, mediaDir); err != nil {
		return TrashItem{}, err
	}
	realRoot, err := resolveRealMediaRoot(mediaDir)
	if err != nil {
		return TrashItem{}, err
	}
	trashAbs, err := resolveTrashAbs(realRoot, item.TrashRelPath)
	if err != nil {
		return TrashItem{}, err
	}
	if _, serr := os.Lstat(trashAbs); errors.Is(serr, fs.ErrNotExist) {
		return TrashItem{}, errors.New("recycle bin file is no longer present on disk")
	} else if serr != nil {
		return TrashItem{}, serr
	}

	destAbs, err := player.SafeResolve(realRoot, item.OriginalRelPath)
	if err != nil {
		return TrashItem{}, fmt.Errorf("invalid restore destination: %w", err)
	}
	if _, serr := os.Lstat(destAbs); serr == nil {
		return TrashItem{}, ErrRestoreCollision
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return TrashItem{}, serr
	}

	if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
		return TrashItem{}, fmt.Errorf("create destination folder: %w", err)
	}
	realParent, perr := filepath.EvalSymlinks(filepath.Dir(destAbs))
	if perr != nil || !player.IsContained(realRoot, realParent) {
		return TrashItem{}, errors.New("restore destination resolves outside library root")
	}
	if err := renameNoClobber(trashAbs, destAbs); err != nil {
		if errors.Is(err, ErrRestoreCollision) {
			return TrashItem{}, ErrRestoreCollision
		}
		return TrashItem{}, fmt.Errorf("restore file from recycle bin: %w", err)
	}

	nowStr := s.now().UTC().Format(time.RFC3339Nano)
	nowSec := s.now().UTC().Format(time.RFC3339)
	// Detach DB recording from caller cancellation so a file already moved back from .vibarr-trash
	// is reliably recorded; if the DB update still fails, surface any rollback rename failure.
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer wcancel()
	if err := s.dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(wctx,
			"UPDATE library_trash SET restored_at = ? WHERE id = ? AND restored_at = '' AND purged_at = ''",
			nowSec, item.ID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrTrashNotFound
		}
		if item.EpisodeID > 0 {
			epRes, err := tx.ExecContext(wctx,
				"UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, root_id = NULLIF(?, ''), updated_at = ? WHERE id = ? AND "+restorableSQL,
				item.OriginalRelPath, item.SizeBytes, rootID, nowStr, item.EpisodeID,
			)
			if err != nil {
				return err
			}
			if n, _ := epRes.RowsAffected(); n != 1 && item.Reason != reasonTitleDeleted {
				if err := refuseIfRowExists(wctx, tx, "SELECT EXISTS (SELECT 1 FROM episodes WHERE id = ?)", item.EpisodeID); err != nil {
					return err
				}
			}
			// If the restored file covers multiple episodes (e.g. S01E01-E02), restore any
			// co-referencing episodes without a file of the same title in that range as well.
			if item.TitleID > 0 {
				parsed := scanner.ParseFilename(filepath.Base(filepath.FromSlash(item.OriginalRelPath)), item.SizeBytes)
				if parsed.Kind == scanner.KindEpisode && parsed.Season >= 0 && parsed.Episode > 0 &&
					parsed.EpisodeEnd > parsed.Episode && parsed.EpisodeEnd-parsed.Episode <= 6 {
					_, _ = tx.ExecContext(wctx,
						"UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, root_id = NULLIF(?, ''), updated_at = ? "+
							"WHERE title_id = ? AND season_number = ? AND episode_number BETWEEN ? AND ? AND file_path = '' AND "+restorableSQL+" "+
							"AND NOT EXISTS (SELECT 1 FROM library_trash lt WHERE lt.episode_id = episodes.id AND lt.restored_at = '' AND lt.purged_at = '' AND lt.id != ?)",
						item.OriginalRelPath, item.SizeBytes, rootID, nowStr, item.TitleID, parsed.Season, parsed.Episode, parsed.EpisodeEnd, item.ID,
					)
				}
			}
		} else if item.TitleID > 0 {
			var slRes sql.Result
			if item.SlotID > 0 {
				slRes, err = tx.ExecContext(wctx,
					`UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, root_id = NULLIF(?, ''), updated_at = ?
					 WHERE id = ? AND title_id = ? AND `+restorableSQL,
					item.OriginalRelPath, item.SizeBytes, rootID, nowStr, item.SlotID, item.TitleID,
				)
			} else {
				// An entry of an older version does not say which version the file was. One that is only
				// missing is taken when the title has no other.
				slRes, err = tx.ExecContext(wctx,
					`UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, root_id = NULLIF(?, ''), updated_at = ?
					 WHERE id = (
					   SELECT id FROM slots
					   WHERE title_id = ? AND (status = 'pruned' OR (`+restorableSQL+` AND (SELECT COUNT(*) FROM slots o WHERE o.title_id = slots.title_id) = 1))
					   ORDER BY CASE WHEN file_path = ? THEN 0 ELSE 1 END, id ASC
					   LIMIT 1
					 )`,
					item.OriginalRelPath, item.SizeBytes, rootID, nowStr, item.TitleID, item.OriginalRelPath,
				)
			}
			if err != nil {
				return err
			}
			if n, _ := slRes.RowsAffected(); n != 1 && item.Reason != reasonTitleDeleted {
				query, id := "SELECT EXISTS (SELECT 1 FROM slots WHERE title_id = ?)", item.TitleID
				if item.SlotID > 0 {
					query, id = "SELECT EXISTS (SELECT 1 FROM slots WHERE id = ?)", item.SlotID
				}
				if err := refuseIfRowExists(wctx, tx, query, id); err != nil {
					return err
				}
			}
		}
		if item.TitleID > 0 && item.Reason != reasonTitleDeleted {
			_, _ = tx.ExecContext(wctx, "UPDATE titles SET pinned = 1, updated_at = ? WHERE id = ?", nowStr, item.TitleID)
		}
		_, _ = tx.ExecContext(wctx,
			"UPDATE cleanup_leaving_soon SET status = 'kept', updated_at = ? WHERE rel_path = ? AND status != 'kept'",
			nowSec, item.OriginalRelPath,
		)
		return nil
	}); err != nil {
		if rerr := renameNoClobber(destAbs, trashAbs); rerr != nil {
			return TrashItem{}, fmt.Errorf("record recycle bin restore (%w) and rollback rename failed (%v)", err, rerr)
		}
		return TrashItem{}, err
	}

	item.RestoredAt = nowSec
	return item, nil
}

// refuseIfRowExists returns ErrRestoreInUse when the library row is still there and in use. When the
// row is gone, its title left the library and only the file has to come back.
func refuseIfRowExists(ctx context.Context, tx *sql.Tx, query string, id int64) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, query, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrRestoreInUse
	}
	return nil
}

// PurgeTrashItem permanently removes one file from the recycle bin and marks it purged.
func (s *Service) PurgeTrashItem(ctx context.Context, trashID int64) (int64, error) {
	if !s.mu.TryLock() {
		return 0, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.purgeTrashItemLocked(ctx, trashID)
}

func (s *Service) purgeTrashItemLocked(ctx context.Context, trashID int64) (int64, error) {
	var trashRel, rootID string
	var sizeBytes int64
	err := s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT trash_rel_path, size_bytes, COALESCE(root_id, '') FROM library_trash WHERE id = ? AND restored_at = '' AND purged_at = ''",
		trashID,
	).Scan(&trashRel, &sizeBytes, &rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrTrashNotFound
	}
	if err != nil {
		return 0, err
	}

	mediaDir, err := s.mainFolder(ctx)
	if err != nil {
		return 0, err
	}
	if mediaDir, err = s.trashFolder(ctx, rootID, mediaDir); err != nil {
		return 0, err
	}
	realRoot, err := resolveRealMediaRoot(mediaDir)
	if err != nil {
		return 0, err
	}
	trashAbs, err := resolveTrashAbs(realRoot, trashRel)
	if err != nil {
		return 0, err
	}
	if err := os.Remove(trashAbs); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		// Only treat a missing file as already removed when the recycle bin folder itself is
		// mounted and present, so an unmounted network share never silently marks files purged.
		if _, derr := os.Lstat(filepath.Join(realRoot, TrashDirName)); derr != nil {
			return 0, fmt.Errorf("recycle bin directory unavailable: %w", derr)
		}
	}
	nowSec := s.now().UTC().Format(time.RFC3339)
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer wcancel()
	if err := s.dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(wctx, "UPDATE library_trash SET purged_at = ? WHERE id = ? AND restored_at = '' AND purged_at = ''", nowSec, trashID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrTrashNotFound
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return sizeBytes, nil
}

// PurgeExpiredTrash permanently deletes recycle bin items past their expires_at timestamp.
func (s *Service) PurgeExpiredTrash(ctx context.Context) (int, int64, error) {
	if !s.mu.TryLock() {
		return 0, 0, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.purgeExpiredTrashLocked(ctx, "")
}

// PurgeExpiredRemovedTitles permanently deletes expired files of titles that are no longer in the library.
func (s *Service) PurgeExpiredRemovedTitles(ctx context.Context) (int, int64, error) {
	if !s.mu.TryLock() {
		return 0, 0, ErrAlreadyRunning
	}
	defer s.mu.Unlock()
	return s.purgeExpiredTrashLocked(ctx, purgeRemovedTitles)
}

// purgeExpiredScanLimit bounds how many expired entries one purge pass looks at.
const purgeExpiredScanLimit = 5000

// Filters for purges nobody asked for. A removal that stopped halfway leaves the title in the library
// with its only copy in the recycle bin, so those files are left out of both.
const (
	purgeAutomatic = " AND NOT (reason = '" + reasonTitleDeleted + "' AND EXISTS (SELECT 1 FROM titles t WHERE t.id = library_trash.title_id))"
	// purgeRemovedTitles also leaves out the files a rule pruned.
	purgeRemovedTitles = purgeAutomatic + " AND reason = '" + reasonTitleDeleted + "'"
)

// purgeExpiredTrashLocked removes expired entries that match filter; an empty filter takes them all.
func (s *Service) purgeExpiredTrashLocked(ctx context.Context, filter string) (int, int64, error) {
	nowSec := s.now().UTC().Format(time.RFC3339)
	var count int
	var freed int64
	// Walk by id so entries that cannot be purged (folder offline or removed) never hold back the rest.
	var after int64
	for seen := 0; seen < purgeExpiredScanLimit; {
		rows, err := s.dbm.ReadMain().QueryContext(ctx,
			"SELECT id FROM library_trash WHERE restored_at = '' AND purged_at = '' AND expires_at <= ? AND id > ?"+filter+" ORDER BY id ASC LIMIT 200",
			nowSec, after,
		)
		if err != nil {
			return count, freed, err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		_ = rows.Close()
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return count, freed, nil
			}
			if b, perr := s.purgeTrashItemLocked(ctx, id); perr == nil {
				count++
				freed += b
			}
		}
		after = ids[len(ids)-1]
		seen += len(ids)
	}
	return count, freed, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// noticeCovers reports whether a notice stored for one library item is also the notice for it: the
// same item, or another available item recorded on the same file, such as a double episode.
func noticeCovers(ctx context.Context, q rowQuerier, kind string, itemID int64, it RunItem) bool {
	if kind == it.Kind && itemID == it.ItemID {
		return true
	}
	table := "slots"
	if kind == "episode" {
		table = "episodes"
	}
	var root string
	err := q.QueryRowContext(ctx,
		"SELECT CASE WHEN "+library.OnMainRootSQL("x")+" THEN '' ELSE "+library.EffectiveRootSQL("x")+" END FROM "+table+" x WHERE x.id = ? AND x.status = 'available' AND x.file_path = ?",
		itemID, it.RelPath,
	).Scan(&root)
	return err == nil && root == it.rootKey
}

// stageLeavingSoon records would_delete candidates from a grace-period rule into cleanup_leaving_soon.
func (s *Service) stageLeavingSoon(ctx context.Context, rule Rule, items []RunItem) error {
	if rule.GraceDays <= 0 {
		return nil
	}
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	deleteAfter := now.AddDate(0, 0, rule.GraceDays).Format(time.RFC3339)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, it := range items {
			if it.Action != "would_delete" || strings.TrimSpace(it.RelPath) == "" {
				continue
			}
			var posterURL string
			_ = tx.QueryRowContext(ctx, "SELECT COALESCE(poster_url, '') FROM titles WHERE id = ?", it.TitleID).Scan(&posterURL)
			var storedKind string
			var storedItemID int64
			err := tx.QueryRowContext(ctx, "SELECT kind, item_id FROM cleanup_leaving_soon WHERE rule_id = ? AND rel_path = ?", rule.ID, it.RelPath).Scan(&storedKind, &storedItemID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			otherFile := err == nil && !noticeCovers(ctx, tx, storedKind, storedItemID, it)
			_, err = tx.ExecContext(ctx,
				`INSERT INTO cleanup_leaving_soon (rule_id, kind, item_id, title_id, rel_path, title_name, poster_url, size_bytes, first_flagged_at, delete_after_at, status, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)
				 ON CONFLICT(rule_id, rel_path) DO UPDATE SET
				   kind = excluded.kind,
				   item_id = excluded.item_id,
				   title_id = excluded.title_id,
				   title_name = excluded.title_name,
				   poster_url = excluded.poster_url,
				   size_bytes = excluded.size_bytes,
				   first_flagged_at = CASE WHEN cleanup_leaving_soon.status = 'deleted' OR ? THEN excluded.first_flagged_at ELSE cleanup_leaving_soon.first_flagged_at END,
				   delete_after_at = CASE WHEN cleanup_leaving_soon.status = 'deleted' OR ? THEN excluded.delete_after_at ELSE cleanup_leaving_soon.delete_after_at END,
				   status = CASE WHEN cleanup_leaving_soon.status = 'deleted' OR ? THEN 'pending' ELSE cleanup_leaving_soon.status END,
				   updated_at = excluded.updated_at`,
				rule.ID, it.Kind, it.ItemID, it.TitleID, it.RelPath, it.TitleName, posterURL, it.SizeBytes, nowStr, deleteAfter, nowStr,
				otherFile, otherFile, otherFile,
			)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// dropStaleNotices removes a rule's pending notices for files it would no longer delete, so a title
// that becomes a candidate again later gets a full new notice.
func (s *Service) dropStaleNotices(ctx context.Context, ruleID int64, items []RunItem) error {
	leaving := map[string]bool{}
	for _, it := range items {
		if it.Action == "would_delete" {
			leaving[it.RelPath] = true
		}
	}
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT id, rel_path FROM cleanup_leaving_soon WHERE rule_id = ? AND status = 'pending'", ruleID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var stale []int64
		for rows.Next() {
			var id int64
			var rel string
			if err := rows.Scan(&id, &rel); err != nil {
				return err
			}
			if !leaving[rel] {
				stale = append(stale, id)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		for _, id := range stale {
			if _, err := tx.ExecContext(ctx, "DELETE FROM cleanup_leaving_soon WHERE id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

// checkLeavingSoonGate enforces a rule's grace_days window before live Apply deletes a file.
// Returns (true, "") only when the item is still pending AND delete_after_at has passed.
func (s *Service) checkLeavingSoonGate(ctx context.Context, rule Rule, it RunItem) (bool, string) {
	if rule.GraceDays <= 0 {
		return true, ""
	}
	var status, deleteAfter, storedKind string
	var storedItemID int64
	err := s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT status, delete_after_at, kind, item_id FROM cleanup_leaving_soon WHERE rule_id = ? AND rel_path = ?",
		rule.ID, it.RelPath,
	).Scan(&status, &deleteAfter, &storedKind, &storedItemID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !noticeCovers(ctx, s.dbm.ReadMain(), storedKind, storedItemID, it)) {
		_ = s.stageLeavingSoon(ctx, rule, []RunItem{it})
		return false, "leaving_soon_grace"
	}
	if err != nil {
		return false, "leaving_soon_check_error"
	}
	if status == "kept" {
		return false, "kept"
	}
	if status != "pending" {
		return false, "leaving_soon_" + status
	}
	delAt, ok := parseCleanupTime(deleteAfter)
	if !ok || s.now().UTC().Before(delAt) {
		return false, "leaving_soon_grace"
	}
	return true, ""
}

func (s *Service) markLeavingSoonDeleted(ctx context.Context, ruleID int64, relPath string) {
	nowStr := s.now().UTC().Format(time.RFC3339)
	_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE cleanup_leaving_soon SET status = 'deleted', updated_at = ? WHERE rule_id = ? AND rel_path = ? AND status = 'pending'",
			nowStr, ruleID, relPath,
		)
		return err
	})
}

// ListLeavingSoon returns pending Leaving Soon items whose titles are not pinned.
// When kidUserID > 0, results are strictly filtered to that child profile's allowlists.
func (s *Service) ListLeavingSoon(ctx context.Context, kidUserID int64) ([]LeavingSoonItem, error) {
	// The allowlists are read first: a second read while the list is still open can use up the read pool.
	var kidTitles map[int64]bool
	var kidTMDB map[string]bool
	if kidUserID > 0 {
		kidTitles = map[int64]bool{}
		kidTMDB = map[string]bool{}
		if r1, e1 := s.dbm.ReadMain().QueryContext(ctx, "SELECT title_id FROM kids_title_allowlist WHERE kid_user_id = ?", kidUserID); e1 == nil {
			for r1.Next() {
				var tid int64
				if r1.Scan(&tid) == nil {
					kidTitles[tid] = true
				}
			}
			_ = r1.Close()
		}
		if r2, e2 := s.dbm.ReadMain().QueryContext(ctx, "SELECT media_type, tmdb_id FROM kids_allowlist WHERE kid_user_id = ?", kidUserID); e2 == nil {
			for r2.Next() {
				var mt string
				var tid int64
				if r2.Scan(&mt, &tid) == nil {
					kidTMDB[fmt.Sprintf("%s:%d", mt, tid)] = true
				}
			}
			_ = r2.Close()
		}
	}

	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		`SELECT ls.id, ls.rule_id, ls.kind, ls.item_id, ls.title_id, COALESCE(t.tmdb_id, 0), COALESCE(t.media_type, ''), COALESCE(t.year, 0),
		        ls.rel_path, ls.title_name, COALESCE(NULLIF(ls.poster_url, ''), COALESCE(t.poster_url, '')),
		        ls.size_bytes, ls.first_flagged_at, ls.delete_after_at, ls.status, ls.updated_at
		 FROM cleanup_leaving_soon ls
		 LEFT JOIN titles t ON t.id = ls.title_id
		 WHERE ls.status = 'pending' AND COALESCE(t.pinned, 0) = 0
		 ORDER BY ls.delete_after_at ASC, ls.id ASC LIMIT 100`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []LeavingSoonItem{}
	for rows.Next() {
		var it LeavingSoonItem
		if err := rows.Scan(
			&it.ID, &it.RuleID, &it.Kind, &it.ItemID, &it.TitleID, &it.TMDBID, &it.MediaType, &it.Year,
			&it.RelPath, &it.TitleName, &it.PosterURL, &it.SizeBytes, &it.FirstFlaggedAt, &it.DeleteAfterAt, &it.Status, &it.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if kidUserID > 0 {
			if !kidTitles[it.TitleID] && !kidTMDB[fmt.Sprintf("%s:%d", it.MediaType, it.TMDBID)] {
				continue
			}
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// KeepLeavingSoonItem lets a user protect a Leaving Soon title with 1 click: marks it kept and pins the title.
func (s *Service) KeepLeavingSoonItem(ctx context.Context, id, byUserID int64) error {
	nowStr := s.now().UTC().Format(time.RFC3339)
	nowNano := s.now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var titleID int64
		err := tx.QueryRowContext(ctx, "SELECT title_id FROM cleanup_leaving_soon WHERE id = ?", id).Scan(&titleID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLeavingNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE cleanup_leaving_soon SET status = 'kept', updated_at = ? WHERE id = ?", nowStr, id); err != nil {
			return err
		}
		if titleID > 0 {
			_, _ = tx.ExecContext(ctx, "UPDATE titles SET pinned = 1, pinned_at = ?, pinned_by = ? WHERE id = ?", nowNano, byUserID, titleID)
		}
		return nil
	})
}

// RecordStorageSnapshot writes today's daily storage growth & savings snapshot and prunes rows older than 365 days.
func (s *Service) RecordStorageSnapshot(ctx context.Context) (StorageSnapshot, error) {
	now := s.now().UTC()
	snap := StorageSnapshot{
		Day:       now.Format("2006-01-02"),
		VolumeKey: "media",
		CreatedAt: now.Format(time.RFC3339),
	}
	if mediaDir, err := s.mainFolder(ctx); err == nil {
		if freeB, totalB, derr := diagnostics.DiskSpaceBytes(mediaDir); derr == nil {
			snap.FreeBytes = freeB
			snap.TotalBytes = totalB
		}
	}

	var slotBytes, epBytes int64
	_ = s.dbm.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(SUM(file_size_bytes), 0) FROM slots WHERE status = 'available' AND file_path != ''").Scan(&slotBytes)
	_ = s.dbm.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(SUM(file_size_bytes), 0) FROM episodes WHERE status = 'available' AND file_path != ''").Scan(&epBytes)
	snap.LibraryBytes = slotBytes + epBytes

	_ = s.dbm.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(SUM(bytes_reclaimed), 0) FROM cleanup_runs WHERE mode = 'apply'").Scan(&snap.ReclaimedBytes)
	_ = s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE(SUM(CASE WHEN size_before_bytes > size_after_bytes AND size_after_bytes > 0 THEN size_before_bytes - size_after_bytes ELSE 0 END), 0) FROM transcode_jobs WHERE state = 'completed' AND replace_original = 1",
	).Scan(&snap.ConvertedSavedBytes)
	_ = s.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE(SUM(size_bytes), 0) FROM library_trash WHERE restored_at = '' AND purged_at = ''",
	).Scan(&snap.TrashBytes)

	cutoffDay := now.AddDate(0, 0, -365).Format("2006-01-02")
	if err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO storage_snapshots (day, volume_key, free_bytes, total_bytes, library_bytes, reclaimed_bytes, converted_saved_bytes, trash_bytes, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(day, volume_key) DO UPDATE SET
			   free_bytes = excluded.free_bytes,
			   total_bytes = excluded.total_bytes,
			   library_bytes = excluded.library_bytes,
			   reclaimed_bytes = excluded.reclaimed_bytes,
			   converted_saved_bytes = excluded.converted_saved_bytes,
			   trash_bytes = excluded.trash_bytes,
			   created_at = excluded.created_at`,
			snap.Day, snap.VolumeKey, snap.FreeBytes, snap.TotalBytes, snap.LibraryBytes,
			snap.ReclaimedBytes, snap.ConvertedSavedBytes, snap.TrashBytes, snap.CreatedAt,
		); err != nil {
			return err
		}
		_, _ = tx.ExecContext(ctx, "DELETE FROM storage_snapshots WHERE day < ?", cutoffDay)
		return nil
	}); err != nil {
		return StorageSnapshot{}, err
	}
	return snap, nil
}

// StorageHistory returns the daily storage snapshots for the last N days (clamped 7..365).
func (s *Service) StorageHistory(ctx context.Context, days int) ([]StorageSnapshot, error) {
	if days <= 0 {
		days = 30
	}
	if days < 7 {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	sinceDay := s.now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		`SELECT day, volume_key, free_bytes, total_bytes, library_bytes, reclaimed_bytes, converted_saved_bytes, trash_bytes, created_at
		 FROM storage_snapshots
		 WHERE volume_key = 'media' AND day >= ?
		 ORDER BY day ASC`,
		sinceDay,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StorageSnapshot{}
	for rows.Next() {
		var sn StorageSnapshot
		if err := rows.Scan(&sn.Day, &sn.VolumeKey, &sn.FreeBytes, &sn.TotalBytes, &sn.LibraryBytes, &sn.ReclaimedBytes, &sn.ConvertedSavedBytes, &sn.TrashBytes, &sn.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}
