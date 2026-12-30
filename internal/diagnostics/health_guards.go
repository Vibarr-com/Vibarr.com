package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

var resolveSymlinksFn = filepath.EvalSymlinks

// checkStagingMediaOverlap detects when download staging and the media library overlap
// (identical paths or one nested inside the other), which causes partial-file scans,
// import loops, and accidental cleanup of active downloads.
func checkStagingMediaOverlap(stagingDir, mediaDir string) *CheckResult {
	stagingDir = strings.TrimSpace(stagingDir)
	mediaDir = strings.TrimSpace(mediaDir)
	if stagingDir == "" || mediaDir == "" {
		return nil
	}
	absS, err1 := filepath.Abs(stagingDir)
	absM, err2 := filepath.Abs(mediaDir)
	if err1 != nil || err2 != nil {
		return nil
	}
	cleanS, cleanM, resolved := resolveFolderPair(absS, absM)
	if cleanS == cleanM {
		return &CheckResult{
			Name:   "Staging / Library Folder Separation",
			Status: "error",
			Detail: fmt.Sprintf("Staging folder and Media Library point to the same directory (%s) — separate them (e.g. /data/downloads and /data/media) so active downloads are never scanned or cleaned as library media", cleanM),
			Action: "open_roots",
		}
	}
	if isSubpath(cleanM, cleanS) {
		return &CheckResult{
			Name:   "Staging / Library Folder Separation",
			Status: "error",
			Detail: fmt.Sprintf("Download staging (%s) is nested inside Media Library (%s) — move staging to a sibling folder so incomplete downloads are never indexed as movies or TV", cleanS, cleanM),
			Action: "open_roots",
		}
	}
	if isSubpath(cleanS, cleanM) {
		return &CheckResult{
			Name:   "Staging / Library Folder Separation",
			Status: "error",
			Detail: fmt.Sprintf("Media Library (%s) is nested inside download staging (%s) — separate them into sibling folders under the same parent volume", cleanM, cleanS),
			Action: "open_roots",
		}
	}
	if !resolved {
		return &CheckResult{
			Name:   "Staging / Library Folder Separation",
			Status: "warn",
			Detail: fmt.Sprintf("Could not check that staging (%s) and Media Library (%s) are separate: a folder did not respond in time — check NAS/network mount health", cleanS, cleanM),
			Action: "open_roots",
		}
	}
	return &CheckResult{
		Name:   "Staging / Library Folder Separation",
		Status: "ok",
		Detail: "Download staging and Media Library are cleanly separated",
	}
}

type folderPairFlight struct {
	done           chan struct{}
	staging, media string
}

// resolveFolderPair follows symlinks in both folders, waiting at most volumeProbeTimeout. When a
// folder does not answer it returns the paths as configured and false. Callers asking about the same
// folders share one lookup, so an unresponsive share holds a single goroutine.
func resolveFolderPair(staging, media string) (string, string, bool) {
	key := "resolve\x00" + staging + "\x00" + media
	flight := &folderPairFlight{done: make(chan struct{})}
	actual, loaded := probesInFlight.LoadOrStore(key, flight)
	if loaded {
		flight = actual.(*folderPairFlight)
	} else {
		resolve := resolveSymlinksFn
		go func() {
			flight.staging, flight.media = staging, media
			if p, err := resolve(staging); err == nil {
				flight.staging = filepath.Clean(p)
			}
			if p, err := resolve(media); err == nil {
				flight.media = filepath.Clean(p)
			}
			probesInFlight.Delete(key)
			close(flight.done)
		}()
	}
	timer := time.NewTimer(volumeProbeTimeout)
	defer timer.Stop()
	select {
	case <-flight.done:
		return flight.staging, flight.media, true
	case <-timer.C:
		return staging, media, false
	}
}

func isSubpath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." || rel == "" {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

type checkProbeFlight struct {
	done chan struct{}
	res  *CheckResult
}

var mountWritableSyncFn = checkMountWritableSync

// checkMountWritable verifies that a configured media or staging mount exists, is a directory,
// and accepts atomic writes (catching unmounted or read-only NAS shares before jobs fail).
// Bounded by volumeProbeTimeout so an unresponsive network mount cannot stall Doctor calls;
// concurrent callers probing the same path share one in-flight probe instead of falsely failing.
func checkMountWritable(name, dir string) *CheckResult {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	probeKey := "mount_rw\x00" + dir
	flight := &checkProbeFlight{done: make(chan struct{})}
	actual, loaded := probesInFlight.LoadOrStore(probeKey, flight)
	if loaded {
		flight = actual.(*checkProbeFlight)
	} else {
		probeFn := mountWritableSyncFn
		go func() {
			flight.res = probeFn(name, dir)
			probesInFlight.Delete(probeKey)
			close(flight.done)
		}()
	}
	timer := time.NewTimer(volumeProbeTimeout)
	defer timer.Stop()
	select {
	case <-flight.done:
		if flight.res == nil {
			return nil
		}
		out := *flight.res
		out.Name = name
		return &out
	case <-timer.C:
		return &CheckResult{
			Name:   name,
			Status: "error",
			Detail: fmt.Sprintf("Configured folder %q timed out — check NAS/network mount health", dir),
			Action: "open_roots",
		}
	}
}

func checkMountWritableSync(name, dir string) *CheckResult {
	info, err := os.Stat(dir)
	if err != nil {
		detail := fmt.Sprintf("Folder %q could not be opened: %s — check that the disk or network share is connected, then pick the folder again in Root Folders & Paths", dir, folderProblem(err))
		switch {
		case os.IsNotExist(err):
			detail = fmt.Sprintf("Folder %q does not exist. If it is on a NAS or external disk, mount that disk (in Docker, add it as a volume) — otherwise create the folder or pick another one in Root Folders & Paths", dir)
		case os.IsPermission(err):
			detail = fmt.Sprintf("Vibarr is not allowed to open folder %q — give the user Vibarr runs as (PUID/PGID in Docker) access to it and to the folders above it", dir)
		}
		return &CheckResult{
			Name:    name,
			Status:  "error",
			Detail:  detail,
			Action:  "open_roots",
			missing: os.IsNotExist(err),
		}
	}
	if !info.IsDir() {
		return &CheckResult{
			Name:   name,
			Status: "error",
			Detail: fmt.Sprintf("%q is a file, not a folder — pick the folder that contains it in Root Folders & Paths", dir),
			Action: "open_roots",
		}
	}
	probe, err := os.CreateTemp(dir, ".vibarr_rw_probe_*")
	if err != nil {
		return &CheckResult{
			Name:   name,
			Status: "error",
			Detail: folderNotWritableDetail(dir, err),
			Action: "open_roots",
		}
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	if InsideContainerLayer(dir) {
		return &CheckResult{Name: name, Status: "error", Detail: ContainerLayerMessage(dir), Action: "open_roots"}
	}
	return &CheckResult{
		Name:   name,
		Status: "ok",
		Detail: fmt.Sprintf("Mounted and writable (%s)", dir),
	}
}

// folderProblem names why a folder operation failed without quoting the system error.
func folderProblem(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "the folder does not exist"
	case errors.Is(err, syscall.EROFS):
		return "the disk is mounted read-only"
	case errors.Is(err, fs.ErrPermission):
		return "the user Vibarr runs as has no permission"
	case errors.Is(err, syscall.ENOSPC):
		return "the disk is full"
	case errors.Is(err, syscall.ENOTDIR):
		return "part of the path is a file, not a folder"
	}
	return "the disk did not respond normally"
}

func folderNotWritableDetail(dir string, err error) string {
	switch {
	case errors.Is(err, syscall.EROFS):
		return fmt.Sprintf("Folder %q is on a disk mounted read-only — remount it read-write (in Docker, remove \":ro\" from the volume)", dir)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Sprintf("Vibarr is not allowed to write to folder %q — make the user Vibarr runs as (PUID/PGID in Docker) the owner of the folder, or give it write permission", dir)
	case errors.Is(err, syscall.ENOSPC):
		return fmt.Sprintf("The disk holding folder %q is full — free up space on it", dir)
	}
	return fmt.Sprintf("Vibarr could not write to folder %q: %s — check that the disk or network share is healthy and mounted read-write", dir, folderProblem(err))
}

// checkSystemClock flags obvious container/NAS clock skew (which silently breaks TOTP 2FA,
// passkeys, TLS verification, and Exchange Passes).
func checkSystemClock(ctx context.Context, dbm *db.Manager, now time.Time) CheckResult {
	nowUTC := now.UTC()
	if nowUTC.Year() < 2025 {
		return CheckResult{
			Name:   "System Clock Sanity",
			Status: "error",
			Detail: fmt.Sprintf("Server clock reads %s (before 2025) — sync NTP on the host so TLS, 2FA, passkeys, and scheduled tasks work properly", nowUTC.Format(time.RFC3339)),
		}
	}
	if dbm != nil && dbm.ReadMain() != nil {
		var latest string
		_ = dbm.ReadMain().QueryRowContext(ctx, `
			SELECT COALESCE(MAX(ts), '') FROM (
				SELECT updated_at AS ts FROM settings WHERE updated_at != ''
				UNION ALL
				SELECT last_run_at AS ts FROM schedules WHERE last_run_at != ''
			)`).Scan(&latest)
		if latest != "" {
			if parsed, err := parseTimestamp(latest); err == nil {
				if parsed.Sub(nowUTC) > 10*time.Minute {
					return CheckResult{
						Name:   "System Clock Sanity",
						Status: "warn",
						Detail: fmt.Sprintf("Server clock (%s) is behind previously recorded activity (%s) — check host NTP / RTC sync", nowUTC.Format(time.RFC3339), parsed.UTC().Format(time.RFC3339)),
					}
				}
			}
		}
	}
	return CheckResult{
		Name:   "System Clock Sanity",
		Status: "ok",
		Detail: fmt.Sprintf("UTC clock synchronized (%s)", nowUTC.Format("2006-01-02 15:04 UTC")),
	}
}

func parseTimestamp(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}
