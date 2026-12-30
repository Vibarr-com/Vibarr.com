package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/fserr"
	"github.com/vibarr/vibarr/internal/player"
)

// PlaceFile places src at dstAbs inside mediaRoot using a hardlink first (preserving torrent seeding
// and zero extra disk space), falling back to an atomic no-clobber copy when cross-device.
func PlaceFile(ctx context.Context, mediaRoot, src, dstAbs string, lowDisk bool) (string, error) {
	method, _, err := placeFileDetailed(ctx, mediaRoot, src, dstAbs, lowDisk)
	return method, err
}

// placeFileDetailed is PlaceFile that also returns the hardlink error (nil when the hardlink
// succeeded) so callers can explain WHY an import was copied instead of hardlinked.
func placeFileDetailed(ctx context.Context, mediaRoot, src, dstAbs string, lowDisk bool) (method string, linkErr error, err error) {
	method, err = placeFileInner(ctx, mediaRoot, src, dstAbs, lowDisk, &linkErr)
	return method, linkErr, err
}

func placeFileInner(ctx context.Context, mediaRoot, src, dstAbs string, lowDisk bool, linkErrOut *error) (string, error) {
	realMedia, err := filepath.EvalSymlinks(mediaRoot)
	if err != nil {
		return "", fmt.Errorf("media_dir unavailable: %w", err)
	}
	parentDir := filepath.Dir(dstAbs)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return "", err
	}
	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		return "", err
	}
	if !player.IsContained(realMedia, realParent) {
		return "", errors.New("destination escapes media_dir")
	}

	// 1. Hardlink-first (atomic & zero extra disk usage)
	if err := linkFn(src, dstAbs); err == nil {
		return "hardlink", nil
	} else if errors.Is(err, os.ErrExist) {
		if sameFileOrContent(ctx, src, dstAbs) {
			return "existing", nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrTargetExists
	} else {
		*linkErrOut = err
	}

	// 2. Atomic no-clobber copy fallback
	if lowDisk {
		reason, _ := DescribeLinkError(*linkErrOut)
		return "", fmt.Errorf("%w; hardlink was not possible: %s", ErrLowDisk, reason)
	}
	if _, err := os.Lstat(dstAbs); err == nil {
		if sameFileOrContent(ctx, src, dstAbs) {
			return "existing", nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrTargetExists
	}
	srcFile, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer srcFile.Close()
	srcInfo, err := srcFile.Stat()
	if err != nil {
		return "", err
	}

	tmpPath := dstAbs + ".vibarr.import.tmp"
	if _, running := activeImportTemps.LoadOrStore(tmpPath, struct{}{}); running {
		return "", ErrBusy
	}
	defer activeImportTemps.Delete(tmpPath)
	if ti, terr := os.Lstat(tmpPath); terr == nil {
		// Nothing in this process is writing it. A writer touches the file with every chunk, so one
		// that sat idle was left behind by a crash or kill; a recent one may belong to another process.
		if time.Since(ti.ModTime()) < orphanTempIdle {
			return "", ErrBusy
		}
		_ = os.Remove(tmpPath)
	}
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	buf := make([]byte, 1<<20) // 1 MiB chunk buffer
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			_ = tmpFile.Close()
			return "", err
		}
		n, rerr := srcFile.Read(buf)
		if n > 0 {
			wn, werr := tmpFile.Write(buf[:n])
			written += int64(wn)
			if werr != nil {
				_ = tmpFile.Close()
				return "", werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = tmpFile.Close()
			return "", rerr
		}
	}
	if written != srcInfo.Size() {
		_ = tmpFile.Close()
		return "", fmt.Errorf("incomplete copy: wrote %d of %d bytes", written, srcInfo.Size())
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}

	// Portable no-clobber commit: os.Link(tmp, dst) fails with EEXIST if dst appeared concurrently.
	if err := linkFn(tmpPath, dstAbs); err == nil {
		_ = os.Remove(tmpPath)
		cleanupTmp = false
		syncDir(parentDir)
		return "copy", nil
	} else if errors.Is(err, os.ErrExist) {
		return "", ErrTargetExists
	}
	// Fallback only when filesystem does not support hardlinks at all:
	if _, err := os.Lstat(dstAbs); err == nil {
		return "", ErrTargetExists
	}
	if err := os.Rename(tmpPath, dstAbs); err != nil {
		return "", err
	}
	cleanupTmp = false
	syncDir(parentDir)
	return "copy", nil
}

// isTransientPlaceErr reports whether placing a file failed for a reason that can clear by itself.
func isTransientPlaceErr(ctx context.Context, err error) bool {
	return errors.Is(err, ErrTargetExists) || errors.Is(err, ErrLowDisk) || errors.Is(err, ErrBusy) ||
		fserr.IsDiskFull(err) || fserr.IsReadOnly(err) || fserr.IsInUse(err) || errors.Is(err, syscall.EIO) || ctx.Err() != nil
}

// sameFileOrContent reports whether src and dst are the same regular file (same inode or identical
// size and SHA-256), allowing retries after a crash between cross-filesystem copy rename and DB commit.
func sameFileOrContent(ctx context.Context, src, dst string) bool {
	if ctx.Err() != nil {
		return false
	}
	srcInfo, sErr := os.Stat(src)
	dstInfo, dErr := os.Lstat(dst)
	if sErr != nil || dErr != nil || !srcInfo.Mode().IsRegular() || !dstInfo.Mode().IsRegular() {
		return false
	}
	if os.SameFile(srcInfo, dstInfo) {
		return true
	}
	if srcInfo.Size() != dstInfo.Size() {
		return false
	}
	sh, err1 := hashFileSHA256(ctx, src)
	if err1 != nil {
		return false
	}
	dh, err2 := hashFileSHA256(ctx, dst)
	return err2 == nil && sh == dh
}

func hashFileSHA256(ctx context.Context, p string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	f, err := os.Open(p)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return zero, rerr
		}
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// syncDir best-effort fsyncs a directory so a freshly committed directory entry survives a crash
// before the import is recorded as done (some filesystems reject directory fsync; that is ignored).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// isOwnedUpgradeTarget reports whether relTarget is exclusively owned by this download's movie slot
// or TV episode, making an atomic in-place PROPER/REPACK/upgrade replacement safe without clobbering
// any unowned or other-title file on disk.
func (s *Service) isOwnedUpgradeTarget(ctx context.Context, mediaDir string, item downloads.DownloadItem, relTarget string) bool {
	table, id := "", int64(0)
	switch {
	case item.SlotID > 0:
		table, id = "slots", item.SlotID
	case item.EpisodeID > 0:
		table, id = "episodes", item.EpisodeID
	default:
		return false
	}
	var curPath string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT file_path FROM "+table+" WHERE id = ?", id).Scan(&curPath); err != nil || !sameLibraryFile(mediaDir, curPath, relTarget) {
		return false
	}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT file_path FROM "+table+" WHERE file_path = ? COLLATE NOCASE AND id != ?", relTarget, id)
	if err != nil {
		return false
	}
	var others []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			_ = rows.Close()
			return false
		}
		others = append(others, p)
	}
	rerr := rows.Err()
	_ = rows.Close()
	if rerr != nil {
		return false
	}
	for _, p := range others {
		if p == relTarget || p == curPath || sameLibraryFile(mediaDir, p, relTarget) {
			return false
		}
	}
	return true
}

// isUnrecordedCopyOf reports whether the file at the target is a complete copy of the source that
// no movie slot or episode records, as left by a copy import whose process died before the import
// was saved. The contents are compared in full, so a different file is never taken over.
func (s *Service) isUnrecordedCopyOf(ctx context.Context, src, dstAbs, relTarget string) bool {
	var refs int
	if err := s.db.Main.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM slots WHERE file_path = ? COLLATE NOCASE)
		      + (SELECT COUNT(*) FROM episodes WHERE file_path = ? COLLATE NOCASE)`,
		relTarget, relTarget).Scan(&refs); err != nil || refs > 0 {
		return false
	}
	di, err := os.Lstat(dstAbs)
	if err != nil || !di.Mode().IsRegular() {
		return false
	}
	si, err := os.Stat(src)
	if err != nil || !si.Mode().IsRegular() || si.Size() != di.Size() || si.Size() == 0 {
		return false
	}
	return sameContents(ctx, src, dstAbs)
}

// sameContents compares two files byte for byte.
func sameContents(ctx context.Context, a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	bufA := make([]byte, 1<<20)
	bufB := make([]byte, 1<<20)
	for {
		if ctx.Err() != nil {
			return false
		}
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false
		}
		doneA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		doneB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if doneA || doneB {
			return doneA && doneB
		}
		if errA != nil || errB != nil {
			return false
		}
	}
}

// sameLibraryFile reports whether a stored library path names the target file: the same path, or a
// path that differs only in letter case on a disk where both names open one file.
func sameLibraryFile(mediaDir, stored, target string) bool {
	if stored == target {
		return true
	}
	if mediaDir == "" || stored == "" || !strings.EqualFold(stored, target) {
		return false
	}
	storedAbs, err := player.SafeResolve(mediaDir, stored)
	if err != nil {
		return false
	}
	targetAbs, err := player.SafeResolve(mediaDir, target)
	if err != nil {
		return false
	}
	a, err := os.Lstat(storedAbs)
	if err != nil || !a.Mode().IsRegular() {
		return false
	}
	b, err := os.Lstat(targetAbs)
	if err != nil {
		return false
	}
	return os.SameFile(a, b)
}

// isOwnedEpisodeSetTarget reports whether relTarget is exclusively owned by the given episode IDs
// (and not referenced by any movie slot or unrelated episode), making an atomic season-pack
// upgrade replacement safe without clobbering unowned files on disk.
func (s *Service) isOwnedEpisodeSetTarget(ctx context.Context, mediaDir string, epIDs []int64, relTarget string) bool {
	if len(epIDs) == 0 || relTarget == "" {
		return false
	}
	allowed := make(map[int64]bool, len(epIDs))
	for _, id := range epIDs {
		allowed[id] = true
	}
	slotRows, err := s.db.Main.QueryContext(ctx, "SELECT file_path FROM slots WHERE file_path = ? COLLATE NOCASE", relTarget)
	if err != nil {
		return false
	}
	var slotPaths []string
	for slotRows.Next() {
		var p string
		if err := slotRows.Scan(&p); err != nil {
			_ = slotRows.Close()
			return false
		}
		slotPaths = append(slotPaths, p)
	}
	serr := slotRows.Err()
	_ = slotRows.Close()
	if serr != nil {
		return false
	}
	for _, p := range slotPaths {
		if sameLibraryFile(mediaDir, p, relTarget) {
			return false
		}
	}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT id, file_path FROM episodes WHERE file_path = ? COLLATE NOCASE", relTarget)
	if err != nil {
		return false
	}
	type epRef struct {
		id   int64
		path string
	}
	var refs []epRef
	for rows.Next() {
		var r epRef
		if err := rows.Scan(&r.id, &r.path); err != nil {
			_ = rows.Close()
			return false
		}
		refs = append(refs, r)
	}
	rerr := rows.Err()
	_ = rows.Close()
	if rerr != nil {
		return false
	}
	ownedCount := 0
	for _, r := range refs {
		if !sameLibraryFile(mediaDir, r.path, relTarget) {
			continue
		}
		if !allowed[r.id] {
			return false
		}
		ownedCount++
	}
	return ownedCount > 0
}

// replaceFileDetailed atomically replaces an exclusively owned library file (same-extension PROPER /
// REPACK / quality upgrade) by placing into a sibling temp path first (hardlink-first, atomic copy
// fallback) and renaming into place so the old file is never removed before the new file is ready.
func replaceFileDetailed(ctx context.Context, mediaRoot, src, dstAbs string, lowDisk bool) (method string, linkErr error, err error) {
	tmpDst := dstAbs + upgradeTmpSuffix
	if _, busy := activeImportTemps.LoadOrStore(tmpDst, struct{}{}); busy {
		return "", nil, ErrBusy
	}
	defer activeImportTemps.Delete(tmpDst)
	if fi, lerr := os.Lstat(tmpDst); lerr == nil && fi.Mode().IsRegular() {
		_ = os.Remove(tmpDst)
	}
	method, linkErr, err = placeFileDetailed(ctx, mediaRoot, src, tmpDst, lowDisk)
	if err != nil {
		_ = os.Remove(tmpDst)
		return "", linkErr, err
	}
	if rerr := os.Rename(tmpDst, dstAbs); rerr != nil {
		// Windows fallback when destination cannot be overwritten directly by Rename.
		prevTmp := dstAbs + prevTmpSuffix
		if berr := os.Rename(dstAbs, prevTmp); berr != nil {
			_ = os.Remove(tmpDst)
			return "", linkErr, rerr
		}
		if rerr2 := os.Rename(tmpDst, dstAbs); rerr2 != nil {
			_ = os.Rename(prevTmp, dstAbs)
			_ = os.Remove(tmpDst)
			return "", linkErr, rerr2
		}
		_ = os.Remove(prevTmp)
	}
	syncDir(filepath.Dir(dstAbs))
	return method, linkErr, nil
}

const (
	upgradeTmpSuffix = ".vibarr.upgrade.tmp"
	prevTmpSuffix    = ".vibarr.prev.tmp"
)

var reUpgradeLeftover = regexp.MustCompile(`^(.+)\.vibarr\.(upgrade|prev|import)(\.[0-9a-f]{12})?\.tmp$`)

// RemoveUpgradeLeftovers removes temp files that an interrupted import or upgrade left below root and
// that were last changed before cutoff. A kept previous file whose target is missing is put
// back in place instead. Only regular files with these exact names are touched.
func RemoveUpgradeLeftovers(root string, cutoff time.Time) {
	RemoveUpgradeLeftoversCtx(context.Background(), root, cutoff)
}

// RemoveUpgradeLeftoversCtx is like RemoveUpgradeLeftovers but stops walking promptly if ctx is cancelled.
func RemoveUpgradeLeftoversCtx(ctx context.Context, root string, cutoff time.Time) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		m := reUpgradeLeftover.FindStringSubmatch(d.Name())
		if m == nil {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil || !fi.ModTime().Before(cutoff) {
			return nil
		}
		if _, writing := activeImportTemps.Load(p); writing {
			return nil
		}
		if m[2] == "prev" {
			target := filepath.Join(filepath.Dir(p), m[1])
			if _, serr := os.Lstat(target); os.IsNotExist(serr) {
				_ = os.Rename(p, target)
				return nil
			} else if serr != nil {
				return nil
			}
		}
		_ = os.Remove(p)
		return nil
	})
}

// cleanupReplacedFile removes an obsolete previous-extension video file inside mediaDir
// only if no slot or episode still references it.
func (s *Service) cleanupReplacedFile(ctx context.Context, mediaDir, oldRel string) {
	oldAbs, err := player.SafeResolve(mediaDir, oldRel)
	if err != nil {
		return
	}
	if s.stillReferenced(ctx, mediaDir, oldRel, oldAbs) {
		return
	}
	if fi, serr := os.Lstat(oldAbs); serr == nil && fi.Mode().IsRegular() {
		_ = os.Remove(oldAbs)
		removeSubtitlesOf(oldAbs)
		syncDir(filepath.Dir(oldAbs))
	}
}

// stillReferenced reports whether a slot or episode points at oldRel, or at a path that differs
// only in letter case and is the same file on disk (case-insensitive file systems).
func (s *Service) stillReferenced(ctx context.Context, mediaDir, oldRel, oldAbs string) bool {
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT file_path FROM slots WHERE file_path = ? COLLATE NOCASE UNION ALL SELECT file_path FROM episodes WHERE file_path = ? COLLATE NOCASE",
		oldRel, oldRel,
	)
	if err != nil {
		return true
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			paths = append(paths, p)
		}
	}
	if rows.Err() != nil {
		return true
	}
	oldFi, oerr := os.Lstat(oldAbs)
	for _, p := range paths {
		if p == oldRel {
			return true
		}
		if oerr != nil {
			continue
		}
		pAbs, perr := player.SafeResolve(mediaDir, p)
		if perr != nil {
			continue
		}
		if fi, serr := os.Lstat(pAbs); serr == nil && os.SameFile(oldFi, fi) {
			return true
		}
	}
	return false
}

// removeSubtitlesOf deletes the subtitle files that belonged to a video which has just been
// replaced and removed ("Name.en.srt" next to "Name.mkv"). They were timed for that file and
// would otherwise stay behind as orphans. A subtitle that also fits another video still in the
// folder is kept.
func removeSubtitlesOf(videoAbs string) {
	dir := filepath.Dir(videoAbs)
	stem := strings.TrimSuffix(filepath.Base(videoAbs), filepath.Ext(videoAbs))
	if stem == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var otherStems []string
	for _, ent := range entries {
		name := ent.Name()
		if ent.Type().IsRegular() && !subtitleExts[strings.ToLower(filepath.Ext(name))] {
			otherStems = append(otherStems, strings.TrimSuffix(name, filepath.Ext(name)))
		}
	}
	prefix := stem + "."
next:
	for _, ent := range entries {
		name := ent.Name()
		if !ent.Type().IsRegular() || !strings.HasPrefix(name, prefix) || !subtitleExts[strings.ToLower(filepath.Ext(name))] {
			continue
		}
		// Between the video name and the extension only short tags may stand (language, forced, sdh).
		tags := strings.TrimSuffix(strings.TrimPrefix(name, prefix), filepath.Ext(name))
		if strings.Count(tags, ".") > 2 {
			continue
		}
		for _, other := range otherStems {
			if len(other) > len(stem) && strings.HasPrefix(name, other+".") {
				continue next
			}
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// copyFallbackNote explains, in plain English, why a file was copied instead of hardlinked.
func copyFallbackNote(method string, linkErr error) string {
	if method != "copy" || linkErr == nil {
		return ""
	}
	reason, hint := DescribeLinkError(linkErr)
	if hint != "" {
		return "Copied instead of hardlinked. " + reason + " " + hint
	}
	return "Copied instead of hardlinked. " + reason
}
