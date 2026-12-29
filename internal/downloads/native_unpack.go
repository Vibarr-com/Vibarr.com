package downloads

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/unpack"
)

// verifyAndRepairDownload is the first post-download step: it checks the
// payload against its PAR2 recovery set (or SFV list), repairs it when the
// set holds enough recovery blocks, restores file names that were scrambled,
// joins plain split files, and refuses sets whose first volume never arrived.
// Nothing is unpacked until this has succeeded. damaged names the files that have missing articles.
func verifyAndRepairDownload(ctx context.Context, dir string, missingSegs, totalSegs int, password string, reserveBytes int64, damaged []string, onNotice func(string)) error {
	// With no articles missing, matching names and sizes are proof enough;
	// with losses, every protected file is checksummed.
	parOpts := unpack.Par2Options{Repair: true, Quick: missingSegs == 0, AllowUnposted: true}
	if onNotice != nil {
		parOpts.Progress = func(phase string, frac float64) {
			pct := int(frac * 100)
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			if phase != "" {
				onNotice(fmt.Sprintf("%s PAR2 · %d%%", phase, pct))
			}
		}
	}
	unpack.NameRecoveryFiles(dir)
	report, err := unpack.CheckPar2(ctx, dir, parOpts)
	if err != nil && report.Sets > 0 && unpack.IsKind(err, unpack.KindCorrupt) {
		report, err = repairWithSalvage(ctx, dir, parOpts, report, err)
	}
	if err != nil && report.Sets > 0 && unpack.IsKind(err, unpack.KindCorrupt) {
		report, err = unpack.RepairWithPar2Tool(ctx, dir, report, err)
	}
	if err != nil {
		logRepairFailure(dir, report)
		return err
	}
	if len(report.Unposted) > 0 {
		slog.Info("usenet recovery set lists files that were not posted", "folder", filepath.Base(dir), "files", strings.Join(report.Unposted, "; "))
	}
	if report.Repaired {
		slog.Info("usenet repair done", "folder", filepath.Base(dir), "blocks_used", report.BlocksNeeded, "renamed_files", len(report.Renamed))
	}
	if report.Sets == 0 {
		if err := verifyWithoutRecoverySet(ctx, dir, report, missingSegs, totalSegs); err != nil {
			return err
		}
	} else if err := verifyUncoveredVideos(ctx, dir, report, damaged); err != nil {
		return err
	}
	if err := unpack.OrphanedSet(dir); err != nil {
		return err
	}
	joined, err := unpack.JoinSplitFiles(ctx, dir, diagnostics.FreeBytes)
	if err != nil {
		return err
	}
	for _, first := range joined.Archives {
		if err := unpackArchive(ctx, dir, first, password, reserveBytes, onNotice); err != nil {
			return err
		}
	}
	return nil
}

// repairWithSalvage retries a failed repair after taking files the recovery set protects but the
// post did not carry out of the release's own archives. The files it took out are removed again:
// the repaired archives are unpacked as usual.
func repairWithSalvage(ctx context.Context, dir string, opts unpack.Par2Options, report *unpack.Par2Report, err error) (*unpack.Par2Report, error) {
	salvaged := unpack.SalvageUnposted(ctx, dir, report)
	if len(salvaged) == 0 {
		return report, err
	}
	defer func() {
		for _, p := range salvaged {
			_ = os.Remove(p)
		}
	}()
	opts.Quick = false
	retried, rerr := unpack.CheckPar2(ctx, dir, opts)
	if rerr != nil {
		return report, err
	}
	slog.Info("usenet repair used files taken out of the release's archives", "folder", filepath.Base(dir), "files", len(salvaged))
	return retried, nil
}

// logRepairFailure records, file by file, why a recovery set could not repair the download.
func logRepairFailure(dir string, report *unpack.Par2Report) {
	if report == nil || report.BlocksNeeded == 0 {
		return
	}
	const maxListed = 20
	var files []string
	for _, f := range report.Files {
		switch {
		case f.Missing:
			files = append(files, fmt.Sprintf("%s (absent, %d blocks)", f.Name, f.Blocks))
		case f.BadBlocks > 0:
			files = append(files, fmt.Sprintf("%s (%d of %d blocks damaged)", f.Name, f.BadBlocks, f.Blocks))
		}
	}
	total := len(files)
	if total > maxListed {
		files = append(files[:maxListed], fmt.Sprintf("and %d more", total-maxListed))
	}
	slog.Warn("usenet repair impossible", "folder", filepath.Base(dir),
		"blocks_needed", report.BlocksNeeded, "blocks_available", report.BlocksAvailable,
		"damaged_files", total, "files", strings.Join(files, "; "))
}

// verifyWithoutRecoverySet handles a download with no usable PAR2 set: an
// SFV list can still prove the payload intact, and missing articles with
// nothing to check or repair them against fail the job.
func verifyWithoutRecoverySet(ctx context.Context, dir string, report *unpack.Par2Report, missingSegs, totalSegs int) error {
	if missingSegs > 0 && unpack.RepairUnreadableWithPar2Tool(ctx, report) {
		return nil
	}
	sfv, err := unpack.CheckSFV(ctx, dir)
	if err != nil {
		return err
	}
	if missingSegs == 0 || sfv.Checked > 0 {
		return nil
	}
	healthPct := 0.0
	if totalSegs > 0 {
		// Rounded down so a download with missing articles never reads as 100.0%.
		healthPct = math.Floor(float64(totalSegs-missingSegs)*1000/float64(totalSegs)) / 10
	}
	return fmt.Errorf("incomplete Usenet download (%d/%d missing articles, health %.1f%%, no PAR2 recovery blocks)", missingSegs, totalSegs, healthPct)
}

// verifyUncoveredVideos fails a download with a damaged video that no checked recovery set lists,
// unless the par2 tool or an SFV list proves it whole. Archives carry checksums of their own.
func verifyUncoveredVideos(ctx context.Context, dir string, report *unpack.Par2Report, damaged []string) error {
	var open []string
	onlyUnreadable := true
	for _, name := range damaged {
		if to := report.Renamed[name]; to != "" {
			name = to
		}
		if !isPlainVideo(dir, name) || report.Covers(dir, name) {
			continue
		}
		open = append(open, name)
		onlyUnreadable = onlyUnreadable && report.UnreadableCovers(dir, name)
	}
	if len(open) == 0 || onlyUnreadable && unpack.RepairUnreadableWithPar2Tool(ctx, report) {
		return nil
	}
	sfv, err := unpack.CheckSFV(ctx, dir)
	if err != nil && !unpack.IsKind(err, unpack.KindCorrupt) {
		return err
	}
	for _, name := range open {
		if !sfv.Intact(dir, name) {
			return fmt.Errorf("incomplete Usenet download: %q has missing articles and no recovery data covers it", name)
		}
	}
	return nil
}

var reSplitPart = regexp.MustCompile(`\.\d{3}$`)

// isPlainVideo reports whether the file name in dir is a video, or a part of one, that would be
// imported as it is. Samples and extras are not.
func isPlainVideo(dir, name string) bool {
	path := filepath.Join(dir, name)
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return false
	}
	whole := reSplitPart.ReplaceAllString(name, "")
	if skip, _ := scanner.IsSampleOrExtraPath(whole, true); skip {
		return false
	}
	ext := strings.ToLower(filepath.Ext(whole))
	if hidden, _ := isObfuscatedCandidateExt(name); hidden {
		ext = sniffMagicExt(path, "videos")
	}
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".webm", ".mov", ".avi":
		return true
	}
	return false
}

// unpackArchive extracts the archive set archivePath belongs to into destDir
// and removes its volumes once that succeeded. The built-in readers do the
// work; an installed command-line tool is only tried for an archive they
// report as unsupported. Damage found while unpacking triggers one PAR2
// repair and a second attempt.
func unpackArchive(ctx context.Context, destDir, archivePath, password string, reserveBytes int64, onNotice func(string)) error {
	return unpackArchiveWithFilter(ctx, destDir, archivePath, password, reserveBytes, onNotice, IsMalwareFilename)
}

func unpackArchiveWithFilter(ctx context.Context, destDir, archivePath, password string, reserveBytes int64, onNotice func(string), blockedFn func(string) bool) error {
	if _, err := os.Lstat(archivePath); os.IsNotExist(err) {
		// Already consumed together with the rest of its set.
		return nil
	}
	if done := unpack.UnpackedVolumes(archivePath); done != nil {
		// Extracted by an earlier run that stopped before all of its volumes were deleted.
		removeVolumes(done)
		return nil
	}
	if blockedFn == nil {
		blockedFn = IsMalwareFilename
	}
	blocked := func(name string) bool { return blockedFn(name) || unpack.IsUnpackedMarkerName(name) }
	opts := unpack.Options{Dest: destDir, FreeBytes: diagnostics.FreeBytes, ReserveBytes: reserveBytes, Blocked: blocked, ToolTimeout: nativeUnpackTimeout}
	if onNotice != nil {
		opts.Progress = func(p unpack.Progress) {
			if p.BytesTotal > 0 {
				pct := int((float64(p.BytesDone) / float64(p.BytesTotal)) * 100)
				if pct < 0 {
					pct = 0
				} else if pct > 100 {
					pct = 100
				}
				onNotice(fmt.Sprintf("%d%% (%.1f / %.1f GB)", pct, float64(p.BytesDone)/(1<<30), float64(p.BytesTotal)/(1<<30)))
			}
		}
	}
	if password != "" {
		opts.Passwords = []string{password}
	}
	res, err := unpack.ExtractWithFallback(ctx, archivePath, opts)
	if unpack.IsKind(err, unpack.KindCorrupt) || unpack.IsKind(err, unpack.KindMissingVolume) {
		report, repairErr := unpack.CheckPar2(ctx, filepath.Dir(archivePath), unpack.Par2Options{Repair: true})
		switch {
		case repairErr != nil && report.Sets > 0:
			err = repairErr
		case report.Repaired || len(report.Renamed) > 0:
			res, err = unpack.ExtractWithFallback(ctx, archivePath, opts)
		}
	}
	if err != nil {
		return err
	}
	// Recorded first, so a run interrupted while deleting resumes without counting the
	// deleted volumes as damage.
	if err := unpack.RecordUnpacked(archivePath, res.Volumes); err != nil {
		return err
	}
	removeVolumes(res.Volumes)
	return nil
}

func removeVolumes(volumes []string) {
	for _, volume := range volumes {
		_ = os.Remove(volume)
	}
}

// rejectUnsafeEntries removes every symbolic link and special file (device, pipe, socket) below
// dir and reports the first one found. A release has no use for them, and a link created while
// unpacking could point the importer at files outside the download.
func rejectUnsafeEntries(dir string) error {
	var first string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || d.Type().IsRegular() {
			return nil
		}
		if first == "" {
			first = d.Name()
		}
		_ = os.Remove(p)
		return nil
	})
	if first != "" {
		return fmt.Errorf("blocked symbolic link or special file %q inside Usenet release", first)
	}
	return nil
}
