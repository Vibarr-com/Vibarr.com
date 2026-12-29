package importer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

const (
	stagingMaxDepth      = 6
	stagingMaxEntries    = 20000
	stagingMaxSniffFiles = 500
	stagingTrashDirName  = ".vibarr-trash"
	stagingTrashMaxAge   = 7 * 24 * time.Hour
	stalePartialMaxAge   = 7 * 24 * time.Hour
)

var (
	ErrStagingUnsafe      = errors.New("staging directory is unsafe for automated cleanup (cannot be root, home, or overlap media/config)")
	ErrCleanupBlocked     = errors.New("staging cleanup is temporarily paused because a download client could not be polled")
	ErrCleanupInvalidMode = errors.New("cleanup mode must be 'trash' or 'delete'")
)

// StagingFinding represents one archive, unpack, or corrupt-media issue discovered inside staging_dir.
type StagingFinding struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`     // stuck_unpack | failed_unpack | encrypted_archive | missing_volumes | unextracted_archive | corrupt_media | tiny_media | stale_partial
	Severity   string `json:"severity"` // error | warning
	RelPath    string `json:"rel_path"` // strictly relative to staging_dir; never exposes host absolute path
	IsDir      bool   `json:"is_dir"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
	AgeHours   int    `json:"age_hours"`
	Detail     string `json:"detail"`
	Active     bool   `json:"active"`
	Cleanable  bool   `json:"cleanable"`
	SkipReason string `json:"skip_reason,omitempty"`

	// Internal fields used for server-side verification during StagingCleanup (never serialized).
	mtimeNano int64
}

// StagingHealthReport is returned by GET /api/v1/downloads/staging-health.
type StagingHealthReport struct {
	Configured     bool             `json:"configured"`
	Truncated      bool             `json:"truncated"`
	CleanupBlocked bool             `json:"cleanup_blocked"`
	BlockReason    string           `json:"block_reason,omitempty"`
	ClientErrors   []string         `json:"client_errors"`
	Findings       []StagingFinding `json:"findings"`
	TotalBytes     int64            `json:"total_bytes"`
	CleanableCount int              `json:"cleanable_count"`
	CleanableBytes int64            `json:"cleanable_bytes"`
	TrashBytes     int64            `json:"trash_bytes"`
	ScannedEntries int              `json:"scanned_entries"`
	ScannedAt      string           `json:"scanned_at"`
}

// StagingCleanupInput is the validated request body for POST /api/v1/downloads/staging-cleanup.
// Raw paths are never accepted; only opaque server-issued finding IDs.
type StagingCleanupInput struct {
	IDs    []string `json:"ids"`
	DryRun *bool    `json:"dry_run,omitempty"` // defaults to true if omitted
	Mode   string   `json:"mode,omitempty"`    // trash (default) | delete
}

// StagingCleanupItemResult reports the outcome for a single finding ID.
type StagingCleanupItemResult struct {
	ID         string `json:"id"`
	RelPath    string `json:"rel_path,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Status     string `json:"status"` // would_trash | would_delete | trashed | deleted | skipped
	BytesFreed int64  `json:"bytes_freed,omitempty"`
	TrashPath  string `json:"trash_path,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// StagingCleanupResult is returned by POST /api/v1/downloads/staging-cleanup.
type StagingCleanupResult struct {
	DryRun     bool                       `json:"dry_run"`
	Mode       string                     `json:"mode"`
	Results    []StagingCleanupItemResult `json:"results"`
	FreedBytes int64                      `json:"freed_bytes"`
	ActedCount int                        `json:"acted_count"`
	Skipped    int                        `json:"skipped"`
}

func (s *Service) computeFindingID(relPath string, size int64, mtimeNano int64, kind string) string {
	mac := hmac.New(sha256.New, s.hmacKey)
	fmt.Fprintf(mac, "%s\x00%d\x00%d\x00%s", relPath, size, mtimeNano, kind)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// validateSafeStagingRoot ensures stagingDir is real, non-root, not $HOME, and does not overlap mediaDir or configDir.
func (s *Service) validateSafeStagingRoot(ctx context.Context, configDir string) (string, error) {
	if s.cfg.StagingDir == nil {
		return "", errors.New("staging_dir is not configured")
	}
	rawStage := strings.TrimSpace(s.cfg.StagingDir(ctx))
	if rawStage == "" {
		return "", errors.New("staging_dir is not configured")
	}
	realStage, err := filepath.EvalSymlinks(rawStage)
	if err != nil {
		return "", fmt.Errorf("staging_dir unavailable: %w", err)
	}
	cleanStage := filepath.Clean(realStage)
	if filepath.Dir(cleanStage) == cleanStage {
		return "", ErrStagingUnsafe
	}
	if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
		if realHome, rherr := filepath.EvalSymlinks(home); rherr == nil {
			if strings.EqualFold(filepath.Clean(realHome), cleanStage) {
				return "", ErrStagingUnsafe
			}
		}
	}
	if s.cfg.MediaDir != nil {
		if rawMedia := strings.TrimSpace(s.cfg.MediaDir(ctx)); rawMedia != "" {
			if realMedia, merr := filepath.EvalSymlinks(rawMedia); merr == nil {
				if player.IsContained(realMedia, cleanStage) || player.IsContained(cleanStage, realMedia) {
					return "", ErrOverlapConfig
				}
			}
		}
	}
	if strings.TrimSpace(configDir) != "" {
		if realCfg, cerr := filepath.EvalSymlinks(configDir); cerr == nil {
			if player.IsContained(realCfg, cleanStage) || player.IsContained(cleanStage, realCfg) {
				return "", ErrStagingUnsafe
			}
		}
	}
	return cleanStage, nil
}

func isValidStagingRelPath(rel string) bool {
	if rel == "" || rel == "." || rel == ".." {
		return false
	}
	if strings.ContainsRune(rel, '\x00') || strings.ContainsRune(rel, ':') || strings.ContainsRune(rel, '\\') {
		return false
	}
	if strings.HasPrefix(rel, "/") {
		return false
	}
	cleaned := path.Clean(rel)
	if cleaned != rel || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == stagingTrashDirName {
			return false
		}
	}
	return true
}

type dirScanSummary struct {
	relPath             string
	totalBytes          int64
	newestMod           time.Time
	hasRecentPartial    bool
	hasSubdirs          bool
	videoCount          int
	nonSampleVideoCount int
	largestVideoBytes   int64
	archiveFiles        []string // relative paths inside root
	archiveSets         map[string]bool
	archiveBytes        int64
	isDir               bool
}

// ScanStagingHealth inspects staging_dir strictly through os.OpenRoot (blocking symlinks & traversal)
// to surface stuck unpacks, failed unpacks, password-protected archives, missing volumes, unextracted
// archives, corrupted/tiny media files, and stale partials.
func (s *Service) ScanStagingHealth(ctx context.Context, configDir string) (StagingHealthReport, error) {
	scanCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	now := s.opt.Now()
	rep := StagingHealthReport{
		ClientErrors: []string{},
		Findings:     []StagingFinding{},
		ScannedAt:    now.UTC().Format(time.RFC3339),
	}

	realStage, err := s.validateSafeStagingRoot(scanCtx, configDir)
	if err != nil {
		if errors.Is(err, ErrStagingUnsafe) || errors.Is(err, ErrOverlapConfig) {
			rep.Configured = true
			rep.CleanupBlocked = true
			rep.BlockReason = err.Error()
			return rep, nil
		}
		// Staging dir not configured or doesn't exist yet -> graceful empty report.
		return rep, nil
	}
	rep.Configured = true

	// Cross-check active/seeding/DB downloads so we NEVER mark live transfers as cleanable.
	rawStage := ""
	if s.cfg.StagingDir != nil {
		rawStage = filepath.Clean(strings.TrimSpace(s.cfg.StagingDir(scanCtx)))
	}
	var maps []PathMap
	if s.cfg.PathMaps != nil {
		maps = s.cfg.PathMaps(scanCtx)
	}
	activeTokens := map[string]bool{}
	var clientErrors []string
	if s.dl != nil {
		liveItems, liveErrs := s.dl.PollLiveQueues(scanCtx)
		clientErrors = append(clientErrors, liveErrs...)
		for _, it := range liveItems {
			addActiveToken(activeTokens, it.Title)
		}
		completed, compErrs := s.dl.PollCompleted(scanCtx)
		clientErrors = append(clientErrors, compErrs...)
		gaveUp := s.importGaveUp(scanCtx, completed)
		for _, c := range completed {
			if !c.Failed && !gaveUp[completedKey(c.ClientID, c.ExternalID)] {
				addActiveToken(activeTokens, c.Name)
				addActivePathToken(activeTokens, c.OutputPath, rawStage, realStage, maps)
			}
		}
		if dbActive, derr := s.dl.ListActiveDownloads(scanCtx); derr == nil {
			for _, d := range dbActive {
				addActiveToken(activeTokens, d.ReleaseTitle)
				addActivePathToken(activeTokens, d.StagingPath, rawStage, realStage, maps)
			}
		}
	}
	if len(clientErrors) > 0 {
		rep.ClientErrors = clientErrors
		rep.CleanupBlocked = true
		rep.BlockReason = "One or more download clients could not be reached; cleanup is paused to avoid touching active downloads."
	}

	root, err := os.OpenRoot(realStage)
	if err != nil {
		return rep, fmt.Errorf("open staging root: %w", err)
	}
	defer root.Close()

	minAge := max(s.opt.StableFor, 15*time.Minute)
	entries := 0
	sniffed := 0
	dirStats := map[string]*dirScanSummary{}
	var findings []StagingFinding

	getOrCreateDir := func(relDir string) *dirScanSummary {
		if d, ok := dirStats[relDir]; ok {
			return d
		}
		d := &dirScanSummary{relPath: relDir, isDir: true}
		dirStats[relDir] = d
		return d
	}

	var walkDir func(relDir string, depth int)
	walkDir = func(relDir string, depth int) {
		if scanCtx.Err() != nil || entries >= stagingMaxEntries {
			rep.Truncated = true
			return
		}
		openName := relDir
		if openName == "" {
			openName = "."
		}
		df, oerr := root.Open(openName)
		if oerr != nil {
			return
		}
		dirents, rerr := df.ReadDir(-1)
		_ = df.Close()
		if rerr != nil {
			return
		}
		for _, de := range dirents {
			if scanCtx.Err() != nil || entries >= stagingMaxEntries {
				rep.Truncated = true
				return
			}
			entries++
			name := de.Name()
			rel := name
			if relDir != "" {
				rel = relDir + "/" + name
			}

			// Measure existing trash size separately; never scan trash as findings.
			if relDir == "" && name == stagingTrashDirName {
				rep.TrashBytes += measureRootDirSize(root, rel, 2000)
				continue
			}

			// Strictly never follow symlinks or special non-regular/non-dir entries.
			fi, lerr := root.Lstat(rel)
			if lerr != nil {
				continue
			}
			mode := fi.Mode()
			if mode&os.ModeSymlink != 0 {
				continue
			}

			if fi.IsDir() {
				if !mode.IsDir() {
					continue
				}
				parentKey := relDir
				if parentKey == "" {
					parentKey = "."
				}
				getOrCreateDir(parentKey).hasSubdirs = true
				if isFailedDirName(name) {
					sz, newest, hasRecPart, truncated := inspectDirTree(root, rel, now, 2000)
					age := now.Sub(newest)
					f := s.makeFinding(rel, "failed_unpack", "error", true, sz, newest, now,
						"Download client left a failed unpack folder (_FAILED_); safe to remove and re-hunt.",
						activeTokens, rep.CleanupBlocked, minAge, hasRecPart)
					if truncated && !f.Active {
						f.Cleanable = false
						f.SkipReason = "folder too large to verify safely"
					} else if age < minAge && !f.Active {
						f.Cleanable = false
						f.SkipReason = "modified too recently"
					}
					findings = append(findings, f)
					continue
				}
				if isUnpackingDirName(name) {
					sz, newest, hasRecPart, truncated := inspectDirTree(root, rel, now, 2000)
					if now.Sub(newest) >= 6*time.Hour {
						f := s.makeFinding(rel, "stuck_unpack", "error", true, sz, newest, now,
							fmt.Sprintf("Unpack folder has been untouched for %dh (likely crashed or out-of-space extraction).", int(now.Sub(newest).Hours())),
							activeTokens, rep.CleanupBlocked, 6*time.Hour, hasRecPart)
						if truncated && !f.Active {
							f.Cleanable = false
							f.SkipReason = "folder too large to verify safely"
						}
						findings = append(findings, f)
					}
					continue
				}
				if scanner.IsSkippedDirName(name) {
					continue
				}
				if depth < stagingMaxDepth {
					walkDir(rel, depth+1)
				} else {
					rep.Truncated = true
				}
				continue
			}

			if !mode.IsRegular() {
				continue
			}
			size := fi.Size()
			modTime := fi.ModTime()
			low := strings.ToLower(name)

			parentKey := relDir
			if parentKey == "" {
				parentKey = "."
			}
			ds := getOrCreateDir(parentKey)
			ds.totalBytes += size
			if modTime.After(ds.newestMod) {
				ds.newestMod = modTime
			}

			if isPartialDownloadFile(low) {
				age := now.Sub(modTime)
				if age >= 0 && age < 24*time.Hour {
					ds.hasRecentPartial = true
				}
				if age >= stalePartialMaxAge {
					f := s.makeFinding(rel, "stale_partial", "warning", false, size, modTime, now,
						fmt.Sprintf("Stale partial transfer file untouched for %d days.", int(age.Hours()/24)),
						activeTokens, rep.CleanupBlocked, minAge, false)
					findings = append(findings, f)
				}
				continue
			}

			if isArchiveFilename(name) {
				ds.archiveFiles = append(ds.archiveFiles, rel)
				if ds.archiveSets == nil {
					ds.archiveSets = map[string]bool{}
				}
				ds.archiveSets[archiveSetKey(name)] = true
				ds.archiveBytes += size
				continue
			}

			if player.IsVideoExt(filepath.Ext(name)) {
				ds.videoCount++
				if skip, _ := scanner.IsSampleOrExtraPath(rel, false); !skip {
					ds.nonSampleVideoCount++
				}
				if size > ds.largestVideoBytes {
					ds.largestVideoBytes = size
				}
				if sniffed < stagingMaxSniffFiles {
					sniffed++
					if vf, verr := root.Open(rel); verr == nil {
						res := SniffVideoFile(vf, filepath.Ext(name), size, MinPlayableVideoBytes)
						_ = vf.Close()
						switch res.Status {
						case VideoIntegrityCorrupt:
							f := s.makeFinding(rel, "corrupt_media", "error", false, size, modTime, now,
								res.Reason, activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
							findings = append(findings, f)
						case VideoIntegrityOK:
							if size < SoftTinyVideoBytes {
								if skip, _ := scanner.IsSampleOrExtraPath(rel, false); !skip {
									f := s.makeFinding(rel, "tiny_media", "warning", false, size, modTime, now,
										fmt.Sprintf("Unusually small video (%.1f MiB); verify before importing.", float64(size)/(1024*1024)),
										activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
									findings = append(findings, f)
								}
							}
						}
					}
				}
			}
		}
	}

	walkDir("", 0)

	// Evaluate folders containing packed archives (RAR4/RAR5/ZIP/7z)
	for relDir, ds := range dirStats {
		if len(ds.archiveFiles) == 0 {
			continue
		}
		sort.Strings(ds.archiveFiles)
		// Never mark the staging root, a category folder (e.g. complete/, radarr/, movies/), a
		// directory with child folders, a directory containing standalone non-sample videos, or a
		// directory holding multiple unrelated archive sets as a directory-level archive target —
		// cleaning it would remove unrelated downloads or seeding files alongside a single bad archive.
		targetIsDir := relDir != "." &&
			!ds.hasSubdirs &&
			!isProtectedCategoryDir(relDir) &&
			ds.nonSampleVideoCount == 0 &&
			len(ds.archiveSets) <= 1

		resolveTarget := func(offendingRel string) (string, bool, int64, time.Time) {
			if targetIsDir {
				return relDir, true, ds.totalBytes, ds.newestMod
			}
			rel := offendingRel
			if rel == "" {
				rel = ds.archiveFiles[0]
			}
			sz := ds.totalBytes
			mt := ds.newestMod
			if fi, serr := root.Lstat(rel); serr == nil && fi.Mode().IsRegular() {
				sz = fi.Size()
				mt = fi.ModTime()
			}
			return rel, false, sz, mt
		}

		// 1. Inspect primary archive headers (up to 16 per folder so multi-episode archive packs
		// don't hide an encrypted or corrupt archive behind a clean first episode).
		var primaryArchives []string
		for _, af := range ds.archiveFiles {
			if isFirstArchiveVolume(af) {
				primaryArchives = append(primaryArchives, af)
				if len(primaryArchives) >= 16 {
					break
				}
			}
		}
		if len(primaryArchives) == 0 {
			primaryArchives = []string{ds.archiveFiles[0]}
		}
		var archInfo ArchiveInspection
		var offendingArchRel string
		for _, cand := range primaryArchives {
			if sniffed >= stagingMaxSniffFiles {
				break
			}
			sniffed++
			af, aerr := root.Open(cand)
			if aerr != nil {
				continue
			}
			var cur ArchiveInspection
			if st, serr := af.Stat(); serr == nil {
				cur = InspectArchiveFile(af, st.Size())
			}
			_ = af.Close()
			if cur.Encrypted {
				archInfo = cur
				offendingArchRel = cand
				break
			}
			if cur.Corrupt && !archInfo.Corrupt {
				archInfo = cur
				offendingArchRel = cand
			}
		}

		if archInfo.Encrypted {
			tRel, tIsDir, tSz, tMod := resolveTarget(offendingArchRel)
			f := s.makeFinding(tRel, "encrypted_archive", "error", tIsDir, tSz, tMod, now,
				archInfo.Detail+" — cannot auto-extract; delete and blocklist release.",
				activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
			findings = append(findings, f)
			continue
		}

		// 2. Check for missing split volumes (.part01.rar gaps, .r00 gaps, .7z.001 gaps)
		if missingDetail, missingTarget := detectMissingArchiveVolumesWithTarget(ds.archiveFiles); missingDetail != "" {
			tRel, tIsDir, tSz, tMod := resolveTarget(missingTarget)
			f := s.makeFinding(tRel, "missing_volumes", "error", tIsDir, tSz, tMod, now,
				missingDetail, activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
			findings = append(findings, f)
			continue
		}

		if archInfo.Corrupt {
			tRel, tIsDir, tSz, tMod := resolveTarget(offendingArchRel)
			f := s.makeFinding(tRel, "corrupt_media", "error", tIsDir, tSz, tMod, now,
				archInfo.Detail, activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
			findings = append(findings, f)
			continue
		}

		// 3. Unextracted archive set with no playable video (or archives > 2x largest video)
		if ds.videoCount == 0 || ds.archiveBytes > 2*ds.largestVideoBytes {
			tRel, tIsDir, tSz, tMod := resolveTarget(primaryArchives[0])
			f := s.makeFinding(tRel, "unextracted_archive", "warning", tIsDir, tSz, tMod, now,
				fmt.Sprintf("Contains %d packed archive file(s) (%.1f MiB) with no extracted video yet.", len(ds.archiveFiles), float64(ds.archiveBytes)/(1024*1024)),
				activeTokens, rep.CleanupBlocked, minAge, ds.hasRecentPartial)
			findings = append(findings, f)
		}
	}

	// If the walk stopped early (timeout, entry cap, or depth cap), folder summaries may be partial
	// (e.g. a complete archive set missing later volumes from the walk), so mark nothing cleanable.
	if rep.Truncated {
		for i := range findings {
			if findings[i].Cleanable {
				findings[i].Cleanable = false
				findings[i].SkipReason = "staging scan was truncated; cleanup paused"
			}
		}
	}

	// Sort errors first, then largest first
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Severity != findings[j].Severity {
			return findings[i].Severity == "error"
		}
		return findings[i].SizeBytes > findings[j].SizeBytes
	})

	rep.Findings = findings
	rep.ScannedEntries = entries
	for _, f := range findings {
		rep.TotalBytes += f.SizeBytes
		if f.Cleanable {
			rep.CleanableCount++
			rep.CleanableBytes += f.SizeBytes
		}
	}
	return rep, nil
}

// StagingCleanup moves selected verified staging findings to `.vibarr-trash/<timestamp>/` (default)
// or permanently removes them (`mode: "delete"`), strictly inside os.Root and never accepting raw paths.
func (s *Service) StagingCleanup(ctx context.Context, configDir string, in StagingCleanupInput) (StagingCleanupResult, error) {
	dryRun := true
	if in.DryRun != nil {
		dryRun = *in.DryRun
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = "trash"
	}
	if mode != "trash" && mode != "delete" {
		return StagingCleanupResult{}, ErrCleanupInvalidMode
	}
	if len(in.IDs) == 0 {
		return StagingCleanupResult{}, errors.New("at least one finding id is required")
	}
	if len(in.IDs) > 50 {
		return StagingCleanupResult{}, errors.New("maximum 50 finding ids per cleanup request")
	}

	if err := s.lockStaging(ctx, stagingLockWait); err != nil {
		return StagingCleanupResult{}, err
	}
	defer s.stagingMu.Unlock()

	realStage, err := s.validateSafeStagingRoot(ctx, configDir)
	if err != nil {
		return StagingCleanupResult{}, err
	}

	// Fresh server-side scan so IDs are verified against current disk state and live downloads.
	scan, err := s.ScanStagingHealth(ctx, configDir)
	if err != nil {
		return StagingCleanupResult{}, err
	}
	if scan.CleanupBlocked {
		return StagingCleanupResult{}, ErrCleanupBlocked
	}

	byID := make(map[string]StagingFinding, len(scan.Findings))
	for _, f := range scan.Findings {
		byID[f.ID] = f
	}

	root, err := os.OpenRoot(realStage)
	if err != nil {
		return StagingCleanupResult{}, fmt.Errorf("open staging root: %w", err)
	}
	defer root.Close()

	now := s.opt.Now()
	if !dryRun {
		purgeExpiredTrash(root, now)
	}

	out := StagingCleanupResult{
		DryRun:  dryRun,
		Mode:    mode,
		Results: make([]StagingCleanupItemResult, 0, len(in.IDs)),
	}
	seenID := map[string]bool{}
	var cleanedRelPaths []string

	for _, rawID := range in.IDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true

		f, ok := byID[id]
		if !ok {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, Status: "skipped", Reason: "finding no longer exists or changed on disk; refresh scan",
			})
			continue
		}
		if !isValidStagingRelPath(f.RelPath) {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: "unsafe relative path rejected",
			})
			continue
		}
		if !f.Cleanable {
			out.Skipped++
			reason := f.SkipReason
			if reason == "" {
				reason = "item is not eligible for cleanup"
			}
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: reason,
			})
			continue
		}

		// Final TOCTOU Lstat check directly through os.Root right before acting
		fi, lerr := root.Lstat(f.RelPath)
		if lerr != nil {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: "item disappeared before cleanup",
			})
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 || (!fi.Mode().IsRegular() && !fi.Mode().IsDir()) {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: "refused: only plain files and directories may be cleaned",
			})
			continue
		}
		if fi.Mode().IsDir() && isProtectedCategoryDir(f.RelPath) {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: "refused: protected staging category directory",
			})
			continue
		}
		if !f.IsDir && (fi.Size() != f.SizeBytes || fi.ModTime().UnixNano() != f.mtimeNano) {
			out.Skipped++
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: "file changed on disk since scan",
			})
			continue
		}

		if dryRun {
			st := "would_trash"
			if mode == "delete" {
				st = "would_delete"
			}
			out.ActedCount++
			out.FreedBytes += f.SizeBytes
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: st, BytesFreed: f.SizeBytes,
			})
			continue
		}

		if mode == "trash" {
			tsDir := path.Join(stagingTrashDirName, now.UTC().Format("20060102-150405"))
			if mkErr := root.MkdirAll(tsDir, 0o755); mkErr != nil {
				out.Skipped++
				out.Results = append(out.Results, StagingCleanupItemResult{
					ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: fmt.Sprintf("trash mkdir failed: %v", mkErr),
				})
				continue
			}
			leaf := stagingTrashLeaf(f.RelPath)
			dst := path.Join(tsDir, id[:8]+"_"+leaf)
			if rerr := root.Rename(f.RelPath, dst); rerr != nil {
				out.Skipped++
				out.Results = append(out.Results, StagingCleanupItemResult{
					ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: fmt.Sprintf("move to trash failed: %v", rerr),
				})
				continue
			}
			out.ActedCount++
			out.FreedBytes += f.SizeBytes
			cleanedRelPaths = append(cleanedRelPaths, f.RelPath)
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "trashed", BytesFreed: f.SizeBytes, TrashPath: dst,
			})
		} else {
			if rerr := root.RemoveAll(f.RelPath); rerr != nil {
				out.Skipped++
				out.Results = append(out.Results, StagingCleanupItemResult{
					ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "skipped", Reason: fmt.Sprintf("delete failed: %v", rerr),
				})
				continue
			}
			out.ActedCount++
			out.FreedBytes += f.SizeBytes
			cleanedRelPaths = append(cleanedRelPaths, f.RelPath)
			out.Results = append(out.Results, StagingCleanupItemResult{
				ID: id, RelPath: f.RelPath, Kind: f.Kind, Status: "deleted", BytesFreed: f.SizeBytes,
			})
		}
	}

	if !dryRun && out.ActedCount > 0 && s.ev != nil {
		_, _ = s.ev.Publish(ctx, "staging.cleanup", map[string]any{
			"mode":        mode,
			"acted_count": out.ActedCount,
			"freed_bytes": out.FreedBytes,
			"paths":       cleanedRelPaths,
		}, "staging", "cleanup")
	}
	return out, nil
}

func (s *Service) makeFinding(
	relPath, kind, severity string,
	isDir bool,
	size int64,
	modTime, now time.Time,
	detail string,
	activeTokens map[string]bool,
	cleanupBlocked bool,
	minAge time.Duration,
	hasRecentPartial bool,
) StagingFinding {
	age := now.Sub(modTime)
	if age < 0 {
		age = 0
	}
	active := matchesActiveTokens(relPath, activeTokens)
	cleanable := true
	skipReason := ""
	switch {
	case cleanupBlocked:
		cleanable = false
		skipReason = "client poll failed; cleanup paused"
	case active:
		cleanable = false
		skipReason = "linked to an active or seeding download"
	case hasRecentPartial:
		cleanable = false
		skipReason = "contains a partial transfer file modified within 24h"
	case age < minAge:
		cleanable = false
		skipReason = fmt.Sprintf("modified recently (wait at least %dm)", int(minAge.Minutes()))
	}
	mtimeNano := modTime.UnixNano()
	return StagingFinding{
		ID:         s.computeFindingID(relPath, size, mtimeNano, kind),
		Kind:       kind,
		Severity:   severity,
		RelPath:    relPath,
		IsDir:      isDir,
		SizeBytes:  size,
		ModifiedAt: modTime.UTC().Format(time.RFC3339),
		AgeHours:   int(age.Hours()),
		Detail:     detail,
		Active:     active,
		Cleanable:  cleanable,
		SkipReason: skipReason,
		mtimeNano:  mtimeNano,
	}
}

func addActiveToken(tokens map[string]bool, raw string) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) < 3 {
		return
	}
	tokens[s] = true
	if safe := strings.ToLower(SafeName(raw)); len(safe) >= 3 {
		tokens[safe] = true
	}
}

var genericCategoryDirs = map[string]bool{
	"movies": true, "movie": true, "tv": true, "shows": true, "series": true, "anime": true,
	"complete": true, "completed": true, "incomplete": true, "downloads": true,
	"usenet": true, "torrents": true, "vibarr": true, "ondemand": true,
	"radarr": true, "sonarr": true, "tv-sonarr": true, "lidarr": true, "prowlarr": true,
	"manual": true, "sabnzbd": true, "nzbget": true, "qbittorrent": true, "transmission": true, "deluge": true,
	"4k": true, "hd": true,
}

// archiveSetKey returns a normalized grouping key for an archive filename so multi-volume
// members of the same set (.part01.rar/.part02.rar, .rar/.r00, .7z.001/.7z.002, .zip/.z01)
// collapse to one set while distinct archives in the same flat folder remain separate.
func archiveSetKey(name string) string {
	base := strings.ToLower(path.Base(name))
	if loc := rePartRAR.FindStringSubmatchIndex(base); len(loc) == 4 {
		return "partrar:" + base[:loc[0]]
	}
	if loc := reSplit7z.FindStringSubmatchIndex(base); len(loc) == 4 {
		return "7z:" + base[:loc[0]]
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if ext == ".rar" || reRARVolumeExt.MatchString(ext) {
		return "rar:" + stem
	}
	if ext == ".zip" || reZIPVolumeExt.MatchString(ext) {
		return "zip:" + stem
	}
	if loc := reSplitNumeric.FindStringSubmatchIndex(base); len(loc) == 4 {
		return "num:" + base[:loc[0]]
	}
	return "single:" + stem
}

func isProtectedCategoryDir(rel string) bool {
	clean := path.Clean(strings.TrimSpace(rel))
	if clean == "" || clean == "." || clean == ".." {
		return true
	}
	return genericCategoryDirs[strings.ToLower(path.Base(clean))]
}

func addActivePathToken(tokens map[string]bool, rawPath, rawStage, realStage string, maps []PathMap) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return
	}
	addRel := func(stageBase, cand string) {
		if stageBase == "" || cand == "" {
			return
		}
		rel, err := filepath.Rel(stageBase, cand)
		if err != nil || strings.HasPrefix(rel, "..") || rel == "." {
			return
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 1 {
			if !genericCategoryDirs[strings.ToLower(parts[0])] {
				addActiveToken(tokens, parts[0])
			}
		} else if len(parts) >= 2 {
			parent := parts[len(parts)-2]
			if !genericCategoryDirs[strings.ToLower(parent)] {
				addActiveToken(tokens, parent)
			}
		}
	}
	addOne := func(candidate string) {
		base := filepath.Base(strings.ReplaceAll(candidate, "\\", "/"))
		if !genericCategoryDirs[strings.ToLower(base)] {
			addActiveToken(tokens, base)
		}
		addRel(realStage, candidate)
		addRel(rawStage, candidate)
		if dir := filepath.Dir(candidate); dir != "" && dir != "." {
			if realDir, err := filepath.EvalSymlinks(dir); err == nil {
				addRel(realStage, filepath.Join(realDir, filepath.Base(candidate)))
			}
		}
	}
	addOne(p)
	if len(maps) > 0 {
		if mapped := ApplyPathMaps(p, maps); mapped != "" && mapped != p {
			addOne(mapped)
		}
	}
}

func matchesActiveTokens(relPath string, tokens map[string]bool) bool {
	if len(tokens) == 0 {
		return false
	}
	parts := strings.Split(strings.ToLower(relPath), "/")
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if tokens[seg] {
			return true
		}
		stripped := seg
		for _, pfx := range []string{"_unpack_", "_failed_"} {
			if strings.HasPrefix(stripped, pfx) {
				stripped = strings.TrimPrefix(stripped, pfx)
				break
			}
		}
		if len(stripped) >= 3 && tokens[stripped] {
			return true
		}
		trimmed := strings.TrimSuffix(stripped, filepath.Ext(stripped))
		if len(trimmed) >= 3 && tokens[trimmed] {
			return true
		}
	}
	return false
}

func inspectDirTree(root *os.Root, relDir string, now time.Time, maxItems int) (totalBytes int64, newest time.Time, hasRecentPartial bool, truncated bool) {
	if fi, err := root.Lstat(relDir); err == nil {
		newest = fi.ModTime()
	}
	count := 0
	var walk func(cur string, depth int)
	walk = func(cur string, depth int) {
		if count >= maxItems || depth > 5 {
			truncated = true
			return
		}
		df, err := root.Open(cur)
		if err != nil {
			return
		}
		entries, rerr := df.ReadDir(-1)
		_ = df.Close()
		if rerr != nil {
			return
		}
		for _, de := range entries {
			if count >= maxItems {
				truncated = true
				return
			}
			count++
			child := cur + "/" + de.Name()
			fi, lerr := root.Lstat(child)
			if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
			if fi.IsDir() {
				walk(child, depth+1)
			} else if fi.Mode().IsRegular() {
				totalBytes += fi.Size()
				if isPartialDownloadFile(strings.ToLower(de.Name())) {
					age := now.Sub(fi.ModTime())
					if age >= 0 && age < 24*time.Hour {
						hasRecentPartial = true
					}
				}
			}
		}
	}
	walk(relDir, 0)
	return totalBytes, newest, hasRecentPartial, truncated
}

func measureRootDirSize(root *os.Root, relDir string, maxItems int) int64 {
	sz, _, _, _ := inspectDirTree(root, relDir, time.Now().UTC(), maxItems)
	return sz
}

func purgeExpiredTrash(root *os.Root, now time.Time) {
	df, err := root.Open(stagingTrashDirName)
	if err != nil {
		return
	}
	entries, rerr := df.ReadDir(-1)
	_ = df.Close()
	if rerr != nil {
		return
	}
	for _, de := range entries {
		child := path.Join(stagingTrashDirName, de.Name())
		fi, lerr := root.Lstat(child)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if now.Sub(fi.ModTime()) > stagingTrashMaxAge {
			_ = root.RemoveAll(child)
		}
	}
}

func isFirstArchiveVolume(rel string) bool {
	return isPrimaryArchiveVolume(path.Base(rel))
}

// detectMissingArchiveVolumes checks for numbering gaps in .partNN.rar, .rNN, .7z.NNN, .zNN,
// and generic split .NNN multi-volume sets, grouped per base archive prefix so sibling archive
// sets in the same directory (e.g. season packs) never mask each other's missing volumes.
func detectMissingArchiveVolumes(files []string) string {
	detail, _ := detectMissingArchiveVolumesWithTarget(files)
	return detail
}

func detectMissingArchiveVolumesWithTarget(files []string) (string, string) {
	type partSet struct {
		vols  map[int]bool
		maxN  int
		first string
	}
	type legacySet struct {
		hasMain bool
		vols    map[int]bool
		maxN    int
		first   string
	}

	partRAR := map[string]*partSet{}
	rVols := map[string]*legacySet{}
	split7z := map[string]*partSet{}
	zVols := map[string]*legacySet{}
	splitNum := map[string]*partSet{}

	getPart := func(m map[string]*partSet, key, rel string) *partSet {
		s, ok := m[key]
		if !ok {
			s = &partSet{vols: map[int]bool{}, first: rel}
			m[key] = s
		}
		return s
	}
	getLegacy := func(m map[string]*legacySet, key, rel string) *legacySet {
		s, ok := m[key]
		if !ok {
			s = &legacySet{vols: map[int]bool{}, maxN: -1, first: rel}
			m[key] = s
		}
		return s
	}

	for _, f := range files {
		base := strings.ToLower(path.Base(f))
		if loc := rePartRAR.FindStringSubmatchIndex(base); len(loc) == 4 {
			prefix := base[:loc[0]]
			if n, err := strconv.Atoi(base[loc[2]:loc[3]]); err == nil && n > 0 {
				s := getPart(partRAR, prefix, f)
				s.vols[n] = true
				if n > s.maxN {
					s.maxN = n
				}
			}
			continue
		}
		if loc := reSplit7z.FindStringSubmatchIndex(base); len(loc) == 4 {
			prefix := base[:loc[0]]
			if n, err := strconv.Atoi(base[loc[2]:loc[3]]); err == nil && n > 0 {
				s := getPart(split7z, prefix, f)
				s.vols[n] = true
				if n > s.maxN {
					s.maxN = n
				}
			}
			continue
		}
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		if ext == ".rar" {
			s := getLegacy(rVols, stem, f)
			s.hasMain = true
			s.first = f
		} else if ext == ".zip" {
			s := getLegacy(zVols, stem, f)
			s.hasMain = true
			s.first = f
		} else if reRARVolumeExt.MatchString(ext) {
			if n, err := strconv.Atoi(ext[2:]); err == nil && n >= 0 {
				s := getLegacy(rVols, stem, f)
				s.vols[n] = true
				if n > s.maxN {
					s.maxN = n
				}
			}
		} else if reZIPVolumeExt.MatchString(ext) {
			if n, err := strconv.Atoi(ext[2:]); err == nil && n > 0 {
				s := getLegacy(zVols, stem, f)
				s.vols[n] = true
				if n > s.maxN {
					s.maxN = n
				}
			}
		} else if loc := reSplitNumeric.FindStringSubmatchIndex(base); len(loc) == 4 {
			numStr := base[loc[2]:loc[3]]
			if numStr != "000" && numStr != "264" && numStr != "265" {
				if n, err := strconv.Atoi(numStr); err == nil && n > 0 {
					prefix := base[:loc[0]]
					s := getPart(splitNum, prefix, f)
					s.vols[n] = true
					if n > s.maxN {
						s.maxN = n
					}
				}
			}
		}
	}

	sortedKeysPart := func(m map[string]*partSet) []string {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}
	sortedKeysLegacy := func(m map[string]*legacySet) []string {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}

	for _, prefix := range sortedKeysPart(partRAR) {
		s := partRAR[prefix]
		if s.maxN > 500 {
			continue
		}
		var missing []string
		for i := 1; i <= s.maxN && len(missing) < 5; i++ {
			if !s.vols[i] {
				missing = append(missing, fmt.Sprintf("part%02d.rar", i))
			}
		}
		if len(missing) > 0 {
			return fmt.Sprintf("Missing RAR archive volume(s): %s (incomplete or corrupted download)", strings.Join(missing, ", ")), s.first
		}
	}
	for _, prefix := range sortedKeysLegacy(rVols) {
		s := rVols[prefix]
		if len(s.vols) == 0 || s.maxN > 500 {
			continue
		}
		var missing []string
		if !s.hasMain {
			missing = append(missing, ".rar")
		}
		for i := 0; i <= s.maxN && len(missing) < 5; i++ {
			if !s.vols[i] {
				missing = append(missing, fmt.Sprintf(".r%02d", i))
			}
		}
		if len(missing) > 0 {
			return fmt.Sprintf("Missing legacy RAR volume(s): %s (cannot unpack)", strings.Join(missing, ", ")), s.first
		}
	}
	for _, prefix := range sortedKeysPart(split7z) {
		s := split7z[prefix]
		if s.maxN > 500 {
			continue
		}
		var missing []string
		for i := 1; i <= s.maxN && len(missing) < 5; i++ {
			if !s.vols[i] {
				missing = append(missing, fmt.Sprintf(".7z.%03d", i))
			}
		}
		if len(missing) > 0 {
			return fmt.Sprintf("Missing split 7z volume(s): %s (cannot unpack)", strings.Join(missing, ", ")), s.first
		}
	}
	for _, prefix := range sortedKeysLegacy(zVols) {
		s := zVols[prefix]
		if len(s.vols) == 0 || s.maxN > 500 {
			continue
		}
		var missing []string
		if !s.hasMain {
			missing = append(missing, ".zip")
		}
		for i := 1; i <= s.maxN && len(missing) < 5; i++ {
			if !s.vols[i] {
				missing = append(missing, fmt.Sprintf(".z%02d", i))
			}
		}
		if len(missing) > 0 {
			return fmt.Sprintf("Missing split ZIP volume(s): %s (cannot unpack)", strings.Join(missing, ", ")), s.first
		}
	}
	for _, prefix := range sortedKeysPart(splitNum) {
		s := splitNum[prefix]
		if s.maxN < 2 || s.maxN > 500 {
			continue
		}
		var missing []string
		for i := 1; i <= s.maxN && len(missing) < 5; i++ {
			if !s.vols[i] {
				missing = append(missing, fmt.Sprintf(".%03d", i))
			}
		}
		if len(missing) > 0 {
			return fmt.Sprintf("Missing split archive volume(s): %s (cannot unpack)", strings.Join(missing, ", ")), s.first
		}
	}
	return "", ""
}

// Keep unused fs import referenced cleanly if needed.
var _ fs.FileInfo

func completedKey(clientID int64, extID string) string {
	return fmt.Sprintf("%d:%s", clientID, strings.ToLower(strings.TrimSpace(extID)))
}

// importGaveUp lists the finished client jobs whose download Vibarr has marked failed or blocked:
// nothing will import their files any more, so they are not protected as live transfers.
func (s *Service) importGaveUp(ctx context.Context, completed []downloads.CompletedDownload) map[string]bool {
	out := map[string]bool{}
	if s.db == nil || len(completed) == 0 {
		return out
	}
	ids := make([]any, 0, len(completed))
	for _, c := range completed {
		if c.ClientID > 0 && strings.TrimSpace(c.ExternalID) != "" {
			ids = append(ids, strings.TrimSpace(c.ExternalID))
		}
	}
	for start := 0; start < len(ids); start += 400 {
		chunk := ids[start:min(start+400, len(ids))]
		rows, err := s.db.ReadMain().QueryContext(ctx,
			"SELECT client_id, external_id, state FROM downloads WHERE client_id IS NOT NULL AND external_id IN (?"+strings.Repeat(",?", len(chunk)-1)+")", chunk...)
		if err != nil {
			return map[string]bool{}
		}
		active := map[string]bool{}
		for rows.Next() {
			var cid int64
			var ext, state string
			if rows.Scan(&cid, &ext, &state) != nil {
				_ = rows.Close()
				return map[string]bool{}
			}
			k := completedKey(cid, ext)
			if state == "failed" || state == "blocked" {
				out[k] = true
			} else {
				active[k] = true
			}
		}
		rerr := rows.Err()
		_ = rows.Close()
		// An incomplete read may have missed an active download, so nothing is treated as given up.
		if rerr != nil {
			return map[string]bool{}
		}
		// A newer download of the same job that is still active keeps the files protected.
		for k := range active {
			delete(out, k)
		}
	}
	return out
}

// stagingTrashLeaf names a staging item inside the staging recycle bin: its path with the
// separators flattened, shortened before the extension so a long name stays recognisable.
func stagingTrashLeaf(relPath string) string {
	flat := strings.ReplaceAll(relPath, "/", "_")
	leaf := SafeName(flat)
	ext := path.Ext(flat)
	if len(ext) < 2 || len(ext) > 8 || strings.HasSuffix(leaf, ext) {
		return leaf
	}
	for _, r := range ext[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return leaf
		}
	}
	stem := SafeName(strings.TrimSuffix(flat, ext))
	if keep := safeNameBytes - len(ext); len(stem) > keep {
		for keep > 0 && !utf8.RuneStart(stem[keep]) {
			keep--
		}
		stem = strings.TrimRight(stem[:keep], ". ")
	}
	return stem + ext
}
