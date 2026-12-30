package importer

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

type PickedVideo struct {
	Path      string
	RelPath   string
	SizeBytes int64
}

// These limits only stop a runaway folder tree. A download that goes past them is not imported,
// because its folder may be removed after an import, with the videos that were never seen.
var maxScanEntries = 50000

const maxScanDepth = 12

func isRsyncTempVideoFile(lowName string) bool {
	// rsync creates dot-prefixed temp files like ".Movie.2024.mkv.a1b2c3" (6-char random suffix after real ext).
	if !strings.HasPrefix(lowName, ".") {
		return false
	}
	lastDot := strings.LastIndexByte(lowName, '.')
	if lastDot <= 1 {
		return false
	}
	suffix := lowName[lastDot+1:]
	if len(suffix) != 6 {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	inner := lowName[1:lastDot]
	return player.IsVideoExt(filepath.Ext(inner))
}

func isPartialDownloadFile(lowName string) bool {
	return strings.HasSuffix(lowName, ".part") ||
		strings.HasSuffix(lowName, ".partial") ||
		strings.HasSuffix(lowName, ".download") ||
		strings.HasSuffix(lowName, ".downloading") ||
		strings.HasSuffix(lowName, ".inprogress") ||
		strings.HasSuffix(lowName, ".filepart") ||
		strings.HasSuffix(lowName, ".aria2") ||
		strings.HasSuffix(lowName, ".!qb") ||
		strings.HasSuffix(lowName, ".!ut") ||
		strings.HasSuffix(lowName, ".!sync") ||
		strings.HasSuffix(lowName, ".bc!") ||
		strings.HasSuffix(lowName, ".jc!") ||
		strings.HasSuffix(lowName, ".crdownload") ||
		strings.HasSuffix(lowName, ".rclone-tmp") ||
		strings.HasSuffix(lowName, ".lftp-pget-status") ||
		strings.HasSuffix(lowName, ".tmp") ||
		strings.HasSuffix(lowName, ".nzbget_tmp") ||
		strings.HasPrefix(lowName, ".syncthing.") ||
		strings.HasPrefix(lowName, "~syncthing~") ||
		isRsyncTempVideoFile(lowName)
}

// PickVideos inspects a single regular video file or directory (depth <= maxScanDepth, <= maxScanEntries entries),
// blocking the entire payload if malware is found, if unpack/failed folders exist, if active partial
// files or settling/pre-allocated videos exist, or if no video passes the container integrity checks,
// skipping samples/extras/symlinks, and returning all playable videos largest-first.
func PickVideos(root string, opt Options) ([]PickedVideo, error) {
	videos, _, err := pickVideos(root, opt)
	return videos, err
}

// corruptVideo is a video that failed the integrity check next to at least one that passed.
type corruptVideo struct {
	PickedVideo
	err error
}

// pickVideos is PickVideos that also returns the videos that failed the integrity check.
func pickVideos(root string, opt Options) (videos []PickedVideo, corrupt []corruptVideo, err error) {
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn()
	var unsupportedName string
	var unsupportedSize int64

	fi, err := os.Lstat(root)
	if err != nil {
		return nil, nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, nil, ErrSymlinkRejected
	}
	if fi.IsDir() {
		if isFailedDirName(fi.Name()) {
			return nil, nil, ErrFailedUnpack
		}
		if isUnpackingDirName(fi.Name()) {
			if now.Sub(fi.ModTime()) < 6*time.Hour {
				return nil, nil, &StillSettlingError{WaitSec: 30}
			}
			return nil, nil, ErrStuckUnpack
		}
	}

	var minWaitSec int
	var hasPartial bool
	var hasStuckUnpack bool
	var hasFailedUnpack bool
	var walkErr error
	var cutShort error // the scan hit a limit, so some videos may not have been seen
	var archiveCount int
	var archiveBytes int64
	type archiveCand struct {
		path    string
		size    int64
		primary bool
	}
	var primaryArchiveCands []archiveCand
	var secondaryArchiveCands []archiveCand

	minBytes := opt.MinVideoBytes
	if opt.VerifyMediaHeaders && minBytes == 0 {
		minBytes = MinPlayableVideoBytes
	}

	considerFile := func(fullPath, relPath string, info fs.FileInfo) error {
		markCorrupt := func(why error) {
			corrupt = append(corrupt, corruptVideo{PickedVideo{Path: fullPath, RelPath: relPath, SizeBytes: info.Size()}, why})
		}
		name := info.Name()
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".vibarr.import.tmp") {
			return nil
		}
		if isPartialDownloadFile(low) {
			// Actively written partial file (modified within StableFor) blocks import;
			// stale/deselected .!qB files older than StableFor are ignored safely.
			if opt.StableFor > 0 {
				age := now.Sub(info.ModTime())
				if age >= 0 && age < opt.StableFor {
					hasPartial = true
				}
			}
			return nil
		}
		// Check malware before skipping dotfiles (including ._*) or files inside hidden
		// dot-folders so payloads like .Codec.exe, ._Codec.exe, or .hidden/Codec.exe
		// cannot slip past the import malware gate. Benign macOS ._Movie.mkv sidecars do
		// not match malware extensions and are still ignored below.
		malwareCheck := opt.IsMalware
		if malwareCheck == nil {
			malwareCheck = downloads.IsMalwareFilename
		}
		if malwareCheck(name) {
			return ErrMalwareFound
		}
		if strings.HasPrefix(name, ".") || hasHiddenPathSegment(relPath) {
			return nil
		}
		if isArchiveFilename(name) {
			archiveCount++
			archiveBytes += info.Size()
			if info.Size() > 0 {
				if isPrimaryArchiveVolume(name) {
					if len(primaryArchiveCands) < 8 {
						primaryArchiveCands = append(primaryArchiveCands, archiveCand{path: fullPath, size: info.Size(), primary: true})
					}
				} else if len(secondaryArchiveCands) < 4 {
					secondaryArchiveCands = append(secondaryArchiveCands, archiveCand{path: fullPath, size: info.Size()})
				}
			}
			return nil
		}
		supported := player.IsVideoExt(filepath.Ext(name))
		if !supported && !isOtherVideoExt(filepath.Ext(name)) {
			return nil
		}
		if skip, _ := scanner.IsSampleOrExtraPath(relPath, false); skip {
			return nil
		}
		if !supported {
			if info.Size() > unsupportedSize {
				unsupportedName, unsupportedSize = name, info.Size()
			}
			return nil
		}
		if opt.StableFor > 0 {
			age := now.Sub(info.ModTime())
			// Ignore negative age (future mtime from NAS/Docker clock skew) so files never loop forever.
			if age >= 0 && age < opt.StableFor {
				rem := int((opt.StableFor - age).Seconds()) + 1
				if minWaitSec == 0 || rem < minWaitSec {
					minWaitSec = rem
				}
				return nil
			}
		}
		if info.Size() <= 0 {
			markCorrupt(fmt.Errorf("%w: %s is empty (0 bytes)", ErrCorruptMedia, name))
			return nil
		}
		// Header integrity check: always block obvious non-media masquerading (HTML/JSON/RAR/ZIP/7z/EXE/PDF);
		// when VerifyMediaHeaders is enabled (production), enforce full container magic/box/size/pre-alloc sniff.
		if f, oerr := os.Open(fullPath); oerr == nil {
			var res VideoIntegrityResult
			if opt.VerifyMediaHeaders {
				res = SniffVideoFile(f, filepath.Ext(name), info.Size(), minBytes)
			} else {
				// Lightweight masquerade guard even when strict header verification is disabled in unit fixtures.
				var head [64]byte
				hn, _ := f.ReadAt(head[:], 0)
				res = sniffMasqueradeOnly(head[:hn])
			}
			_ = f.Close()
			switch res.Status {
			case VideoIntegrityIncomplete:
				// Freshly modified pre-allocated/zero-filled files wait as StillSettlingError,
				// but a file unchanged for >= 2 hours will never self-heal: classify as corrupt
				// so ImportOne fails, releases the slot/episode, and auto-blocklists instead of looping forever.
				if now.Sub(info.ModTime()) >= 2*time.Hour {
					markCorrupt(fmt.Errorf("%w: %s (%s — unchanged for >2h)", ErrCorruptMedia, name, res.Reason))
				} else {
					hasPartial = true
				}
				return nil
			case VideoIntegrityCorrupt:
				markCorrupt(fmt.Errorf("%w: %s (%s)", ErrCorruptMedia, name, res.Reason))
				return nil
			}
		}
		videos = append(videos, PickedVideo{Path: fullPath, RelPath: relPath, SizeBytes: info.Size()})
		return nil
	}

	if !fi.IsDir() {
		if !fi.Mode().IsRegular() {
			return nil, nil, ErrNoPlayableVideo
		}
		if err := considerFile(root, fi.Name(), fi); err != nil {
			return nil, nil, err
		}
	} else {
		visited := 0
		baseDepth := strings.Count(filepath.Clean(root), string(os.PathSeparator))
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				if walkErr == nil {
					walkErr = fmt.Errorf("staging directory read error: %w", werr)
				}
				return nil
			}
			visited++
			if visited > maxScanEntries {
				cutShort = fmt.Errorf("staging directory exceeds %d entries; inspect manually before importing", maxScanEntries)
				return filepath.SkipAll
			}
			if p == root {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				if isFailedDirName(d.Name()) {
					hasFailedUnpack = true
					return filepath.SkipDir
				}
				if isUnpackingDirName(d.Name()) {
					if di, derr := d.Info(); derr == nil && now.Sub(di.ModTime()) < 6*time.Hour {
						hasPartial = true
					} else {
						hasStuckUnpack = true
					}
					return filepath.SkipDir
				}
				depth := strings.Count(filepath.Clean(p), string(os.PathSeparator)) - baseDepth
				skipDir, _ := scanner.IsSampleOrExtraPath(relSlash, true)
				// Walk hidden dot-directories (e.g. .hidden/) within depth/entry limits so
				// malwareCheck still inspects their files; considerFile ignores non-malware
				// files inside dot-directories.
				if !strings.HasPrefix(d.Name(), ".") && (skipDir || scanner.IsSkippedDirName(d.Name())) {
					return filepath.SkipDir
				}
				if depth > maxScanDepth {
					cutShort = fmt.Errorf("staging directory is more than %d folders deep; inspect manually before importing", maxScanDepth)
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				if walkErr == nil {
					walkErr = ierr
				}
				return nil
			}
			return considerFile(p, relSlash, info)
		})
		if err != nil {
			return nil, nil, err
		}
	}

	// Any active partial/unpack artifact or still-settling video blocks the entire payload
	// so we never import a smaller clip while the main file is still downloading/extracting.
	if hasPartial {
		wait := minWaitSec
		if wait <= 0 {
			wait = 30
		}
		return nil, nil, &StillSettlingError{WaitSec: wait}
	}
	if minWaitSec > 0 {
		return nil, nil, &StillSettlingError{WaitSec: minWaitSec}
	}
	if cutShort != nil {
		return nil, nil, cutShort
	}
	if hasFailedUnpack && len(videos) == 0 {
		return nil, nil, ErrFailedUnpack
	}
	if hasStuckUnpack && len(videos) == 0 {
		return nil, nil, ErrStuckUnpack
	}
	if walkErr != nil && len(videos) == 0 {
		return nil, nil, walkErr
	}
	sort.SliceStable(videos, func(i, j int) bool {
		return videos[i].SizeBytes > videos[j].SizeBytes
	})
	if archiveCount > 0 && (len(videos) == 0 || archiveBytes > 2*videos[0].SizeBytes) {
		archiveCands := append(primaryArchiveCands, secondaryArchiveCands...)
		for _, ac := range archiveCands {
			if insp, ok := inspectArchiveCandidate(ac.path, ac.size); ok && insp.Encrypted {
				detail := strings.TrimSpace(insp.Detail)
				if detail == "" {
					detail = "encrypted " + strings.ToUpper(insp.Format)
				}
				return nil, nil, fmt.Errorf("%w: %s (%s)", ErrEncryptedArchive, filepath.Base(ac.path), detail)
			}
		}
		return nil, nil, ErrNeedsExtraction
	}
	if len(videos) == 0 {
		if len(corrupt) > 0 {
			return nil, nil, corrupt[len(corrupt)-1].err
		}
		if unsupportedName != "" {
			if why := unsupportedFormatReason(filepath.Ext(unsupportedName)); why != "" {
				return nil, nil, fmt.Errorf("%w: %s, %s", ErrUnsupportedFormat, unsupportedName, why)
			}
			return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, unsupportedName)
		}
		return nil, nil, ErrNoPlayableVideo
	}
	return videos, corrupt, nil
}

func inspectArchiveCandidate(path string, size int64) (ArchiveInspection, bool) {
	f, err := os.Open(path)
	if err != nil {
		return ArchiveInspection{}, false
	}
	defer f.Close()
	return InspectArchiveFile(f, size), true
}

// PickVideo inspects a single regular video file or directory (depth <= maxScanDepth, <= maxScanEntries entries),
// blocking the entire payload if malware is found or files are still settling, and returns the largest playable video.
func PickVideo(root string, opt Options) (string, int64, error) {
	videos, err := PickVideos(root, opt)
	if err != nil {
		return "", 0, err
	}
	return videos[0].Path, videos[0].SizeBytes, nil
}

func hasHiddenPathSegment(relSlash string) bool {
	for _, seg := range strings.Split(relSlash, "/") {
		if len(seg) > 1 && seg[0] == '.' {
			return true
		}
	}
	return false
}

// brokenMainVideo returns the integrity error of a corrupt video that is the real content of a
// single-title download: it is at least as large as the best playable video, or it carries the
// release's name while the playable one has a readable name that shares nothing with it.
func brokenMainVideo(releaseTitle string, best PickedVideo, corrupt []corruptVideo) error {
	release := titleContentTokens(releaseTitle)
	sharesName := func(path string) bool {
		for tok := range titleContentTokens(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))) {
			if release[tok] {
				return true
			}
		}
		return false
	}
	bestStem := strings.TrimSuffix(filepath.Base(best.Path), filepath.Ext(best.Path))
	bestIsOther := !scanner.LooksObfuscatedStem(bestStem) && !unrelatedGenericStems[strings.ToLower(bestStem)] && !sharesName(best.Path)
	for _, c := range corrupt {
		if c.SizeBytes >= best.SizeBytes || (bestIsOther && sharesName(c.Path)) {
			return c.err
		}
	}
	return nil
}
