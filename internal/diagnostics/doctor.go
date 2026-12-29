package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/fserr"
)

type CheckResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "warn" | "error"
	Detail string `json:"detail"`
	Action string `json:"action,omitempty"` // "open_roots" | "checkpoint_wal" | "open_convert"

	missing bool
}

type RuntimeVersions struct {
	GoVersion     string `json:"go_version"`
	SQLiteVersion string `json:"sqlite_version,omitempty"`
	FFmpegVersion string `json:"ffmpeg_version,omitempty"`
	Has7z         bool   `json:"has_7z"`
	HasUnar       bool   `json:"has_unar"`
	HasPar2       bool   `json:"has_par2"`
}

type DoctorReport struct {
	OS             string          `json:"os"`
	Arch           string          `json:"arch"`
	ConfigDir      string          `json:"config_dir"`
	StagingDir     string          `json:"staging_dir,omitempty"`
	MediaDir       string          `json:"media_dir,omitempty"`
	LowDiskBrakeOn bool            `json:"low_disk_brake_on"`
	FreeDiskGB     float64         `json:"free_disk_gb"`
	DiskFloorGB    float64         `json:"disk_floor_gb"`
	MemAllocMB     float64         `json:"mem_alloc_mb"`
	MemSysMB       float64         `json:"mem_sys_mb"`
	MemLimitMB     float64         `json:"mem_limit_mb"` // Go soft memory limit (0 = none)
	NumGoroutines  int             `json:"num_goroutines"`
	Runtime        RuntimeVersions `json:"runtime"`
	Checks         []CheckResult   `json:"checks"`
}

// doctorReuseWindow is how long a passed expensive check (database integrity, which reads both files
// end to end, and the hardlink probe, which writes test files) stands in for a new one in the Doctor
// report. The report is fetched on every dashboard refresh; without this each refresh would read the
// whole database and write to the staging and media disks. Failed results are never reused, and the
// databases are also verified at every start and once a day while running.
const doctorReuseWindow = 10 * time.Minute

type DoctorOptions struct {
	ConfigDir   string
	StagingDir  string
	MediaDir    string
	DiskFloorGB float64
	Pipeline    *PipelineOptions
	ExtraChecks []CheckResult
}

type PipelineOptions struct {
	MediaScope           string
	StackMode            string
	UsenetEnabled        bool
	TorrentsEnabled      bool
	ReadyUsenet          int
	ReadyTorrent         int
	EnabledIndexers      int
	HealthyIndexers      int
	IndexersCounted      bool
	VPNKillSwitchEnabled bool
	VPNHealthy           bool
	VPNStatus            string
	BackupsDir           string
	Now                  time.Time
}

// RunDoctor inspects DB integrity, hardlink capability, and disk free space (Low-Disk Safety Brake).
func RunDoctor(ctx context.Context, dbm *db.Manager, configDir string, diskFloorGB float64) DoctorReport {
	return RunDoctorWithPaths(ctx, dbm, configDir, "", "", diskFloorGB)
}

// RunDoctorWithPaths inspects both SQLite DBs (vibarr.db + activity.db), WAL size, actual staging->media
// hardlink readiness, and disk free space against the configured Low-Disk Safety Brake floor.
func RunDoctorWithPaths(ctx context.Context, dbm *db.Manager, configDir, stagingDir, mediaDir string, diskFloorGB float64) DoctorReport {
	return RunDoctorWithOptions(ctx, dbm, DoctorOptions{
		ConfigDir:   configDir,
		StagingDir:  stagingDir,
		MediaDir:    mediaDir,
		DiskFloorGB: diskFloorGB,
	})
}

// RunDoctorWithOptions runs all baseline Doctor checks plus optional pipeline readiness checks.
func RunDoctorWithOptions(ctx context.Context, dbm *db.Manager, opts DoctorOptions) DoctorReport {
	configDir := opts.ConfigDir
	stagingDir := strings.TrimSpace(opts.StagingDir)
	mediaDir := strings.TrimSpace(opts.MediaDir)
	diskFloorGB := opts.DiskFloorGB
	if diskFloorGB <= 0 {
		diskFloorGB = 10.0
	}
	report := DoctorReport{
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		ConfigDir:   configDir,
		StagingDir:  stagingDir,
		MediaDir:    mediaDir,
		DiskFloorGB: diskFloorGB,
		Runtime:     detectRuntimeVersions(ctx, dbm),
		Checks:      []CheckResult{},
	}

	dbStats := dbm.DBStats(ctx)

	// 1 + 2. SQLite integrity of vibarr.db and activity.db. The check reads every page of both files,
	// so a result that passed within doctorReuseWindow is reported instead of reading them again.
	integrity, _ := dbm.IntegrityWithin(ctx, doctorReuseWindow)
	if integrity.MainProblem != "" {
		report.Checks = append(report.Checks, CheckResult{
			Name:   "SQLite Main DB Integrity",
			Status: "error",
			Detail: fmt.Sprintf("vibarr.db quick_check failed: %s", integrity.MainProblem),
		})
	} else {
		walNote := walSizeSummary(filepath.Join(configDir, "vibarr.db-wal"))
		dbNote := dbSizeSummary(dbStats.Main.DBBytes)
		report.Checks = append(report.Checks, CheckResult{
			Name:   "SQLite Main DB Integrity",
			Status: "ok",
			Detail: fmt.Sprintf("PRAGMA quick_check = ok (WAL + mmap_size=0 + serialized writer%s%s)", dbNote, walNote),
		})
	}
	if dbm.Activity != nil {
		if integrity.ActivityProblem != "" {
			report.Checks = append(report.Checks, CheckResult{
				Name:   "SQLite Activity DB Integrity",
				Status: "error",
				Detail: fmt.Sprintf("activity.db quick_check failed: %s", integrity.ActivityProblem),
			})
		} else {
			walNote := walSizeSummary(filepath.Join(configDir, "activity.db-wal"))
			dbNote := dbSizeSummary(dbStats.Activity.DBBytes)
			report.Checks = append(report.Checks, CheckResult{
				Name:   "SQLite Activity DB Integrity",
				Status: "ok",
				Detail: fmt.Sprintf("PRAGMA quick_check = ok (isolated event/activity store%s%s)", dbNote, walNote),
			})
		}
	}

	// 3. Staging <-> Media Separation, Mount Writability & Hardlink Check
	if overlap := checkStagingMediaOverlap(stagingDir, mediaDir); overlap != nil {
		report.Checks = append(report.Checks, *overlap)
	}
	mw := checkMountWritable("Media Library Mount", mediaDir)
	sw := checkMountWritable("Download Staging Mount", stagingDir)
	if mw != nil && sw != nil && mw.missing && sw.missing && libraryIsEmpty(ctx, dbm) {
		mw, sw = folderNotChosenYet(mw.Name), folderNotChosenYet(sw.Name)
	}
	if mw != nil {
		report.Checks = append(report.Checks, *mw)
	}
	if sw != nil {
		report.Checks = append(report.Checks, *sw)
	}
	report.Checks = append(report.Checks, hardlinkCheck(configDir, stagingDir, mediaDir))
	report.Checks = append(report.Checks, checkSystemClock(ctx, dbm, time.Now().UTC()))

	// 4. Free disk space & Low-Disk Safety Brake (timeout-bounded so hung NAS mounts never wedge Doctor)
	// The brake covers the config, staging and media drives, exactly as the background worker applies it.
	floorRep := CheckDiskFloor(configDir, stagingDir, mediaDir, diskFloorGB)
	report.LowDiskBrakeOn = floorRep.BrakeOn
	freeGB, err := probeFreeSpace(configDir, false, "")
	if err == nil {
		report.FreeDiskGB = freeGB
	}
	if floorRep.BrakeOn {
		report.Checks = append(report.Checks, CheckResult{
			Name:   "Low-Disk Safety Brake",
			Status: "error",
			Detail: fmt.Sprintf("BRAKE ENGAGED: %s, below the %.1f GB safety floor — downloads, imports and backups are held until space is freed", lowDrives(floorRep), diskFloorGB),
		})
	} else if err != nil {
		report.Checks = append(report.Checks, CheckResult{
			Name:   "Low-Disk Safety Brake",
			Status: "warn",
			Detail: freeSpaceUnreadableDetail(configDir, err),
		})
	} else {
		report.Checks = append(report.Checks, CheckResult{
			Name:   "Low-Disk Safety Brake",
			Status: "ok",
			Detail: fmt.Sprintf("%.1f GB free (safety floor: %.1f GB)", freeGB, diskFloorGB),
		})
	}

	// 5. Media Library Volume Free Space (when media_dir exists and points to a distinct capacity/volume)
	if mediaDir != "" {
		if mediaFree, merr := probeFreeSpace(mediaDir, true, "media directory unavailable"); merr == nil {
			distinct := report.FreeDiskGB <= 0 || (mediaFree-report.FreeDiskGB > 0.5 || report.FreeDiskGB-mediaFree > 0.5)
			if distinct {
				st := "ok"
				det := fmt.Sprintf("%.1f GB free on Media Library volume (%s)", mediaFree, mediaDir)
				if mediaFree < diskFloorGB {
					st = "warn"
					det = fmt.Sprintf("LOW SPACE: %.1f GB free on %s is below %.1f GB floor — imports may fail", mediaFree, mediaDir, diskFloorGB)
				}
				report.Checks = append(report.Checks, CheckResult{
					Name:   "Media Library Volume Space",
					Status: st,
					Detail: det,
					Action: "open_roots",
				})
			}
		}
	}

	// 6. SQLite WAL Size Health Check (warn >= 64 MB, error >= 512 MB) & Freelist Fragmentation
	report.Checks = append(report.Checks, checkWALBloat(configDir))
	report.Checks = append(report.Checks, checkDBFragmentation(dbStats))

	report.Checks = append(report.Checks, checkUnpackEngines(ctx))
	report.Checks = append(report.Checks, checkScheduledBackup(ctx, dbm))
	report.Checks = append(report.Checks, checkConfigFilesystem(configDir))

	// 7. FFmpeg / FFprobe Media Pipeline Availability (cached 5m)
	report.Checks = append(report.Checks, checkMediaBinaries())

	// 8. Live Go runtime memory & goroutine telemetry
	snap := ReadRuntimeMemory()
	report.MemAllocMB, report.MemSysMB, report.MemLimitMB, report.NumGoroutines = snap.AllocMB, snap.SysMB, snap.LimitMB, snap.Goroutines
	report.Checks = append(report.Checks, checkRuntimeMemory(snap))

	if opts.Pipeline != nil {
		p := *opts.Pipeline
		if strings.TrimSpace(p.BackupsDir) == "" && strings.TrimSpace(configDir) != "" {
			p.BackupsDir = filepath.Join(configDir, "backups")
		}
		report.Checks = append(report.Checks, BuildPipelineChecks(ctx, dbm, p)...)
	}
	if len(opts.ExtraChecks) > 0 {
		report.Checks = append(report.Checks, opts.ExtraChecks...)
	}

	return report
}

// lowDrives names every folder whose drive is below the safety floor.
func lowDrives(rep DiskFloorReport) string {
	var low []string
	add := func(label string, v VolumeFree) {
		if v.Below {
			low = append(low, fmt.Sprintf("%.1f GB free on the %s drive (%s)", v.FreeGB, label, v.Path))
		}
	}
	add("config", rep.Config)
	add("download staging", rep.Staging)
	if rep.Media != nil {
		add("Media Library", *rep.Media)
	}
	return strings.Join(low, ", ")
}

// BuildPipelineChecks evaluates operational readiness for indexers, downloaders, VPN guard,
// backup freshness, and stuck or failed downloads.
func BuildPipelineChecks(ctx context.Context, dbm *db.Manager, p PipelineOptions) []CheckResult {
	now := p.Now.UTC()
	if p.Now.IsZero() {
		now = time.Now().UTC()
	}
	scope := strings.ToLower(strings.TrimSpace(p.MediaScope))
	if scope == "" {
		scope = "both"
	}
	stack := strings.ToLower(strings.TrimSpace(p.StackMode))
	if stack == "" {
		stack = "vibarr"
	}

	enabledIdx, healthyIdx := p.EnabledIndexers, p.HealthyIndexers
	if !p.IndexersCounted && dbm != nil && dbm.Main != nil {
		enabledIdx, healthyIdx = countEnabledIndexers(ctx, dbm, now)
	}

	return []CheckResult{
		checkIndexersReadiness(scope, stack, enabledIdx, healthyIdx),
		checkDownloaderReadiness(scope, stack, p.UsenetEnabled, p.TorrentsEnabled, p.ReadyUsenet, p.ReadyTorrent),
		checkTorrentVPNGuard(p.TorrentsEnabled, p.VPNKillSwitchEnabled, p.VPNHealthy, p.VPNStatus),
		checkBackupFreshness(ctx, dbm, p.BackupsDir, now),
		checkStuckOrFailedDownloads(ctx, dbm, now),
	}
}

func countEnabledIndexers(ctx context.Context, dbm *db.Manager, now time.Time) (enabled int, healthy int) {
	rows, err := dbm.ReadMain().QueryContext(ctx, "SELECT COALESCE(cooldown_until, '') FROM indexers WHERE enabled = 1")
	if err != nil {
		return 0, 0
	}
	defer rows.Close()
	for rows.Next() {
		var cd string
		if rows.Scan(&cd) != nil {
			continue
		}
		enabled++
		if ts, err := parseTimestamp(strings.TrimSpace(cd)); err != nil || !ts.After(now) {
			healthy++
		}
	}
	return enabled, healthy
}

func checkIndexersReadiness(scope, stack string, enabled, healthy int) CheckResult {
	if scope == "none" || stack == "apps_only" {
		return CheckResult{
			Name:   "Indexers Readiness",
			Status: "ok",
			Detail: "Native indexer searches are not required in the active workspace mode",
		}
	}
	if enabled <= 0 {
		return CheckResult{
			Name:   "Indexers Readiness",
			Status: "warn",
			Detail: "No indexer is added and enabled — add one in Indexers (its address and API key) so searches can find releases",
			Action: "open_indexers",
		}
	}
	if healthy <= 0 {
		return CheckResult{
			Name:   "Indexers Readiness",
			Status: "error",
			Detail: fmt.Sprintf("All %d enabled indexer(s) failed their recent searches and are paused for a short cooldown — open Indexers and press Test on each one; a wrong API key or address is the usual cause", enabled),
			Action: "open_indexers",
		}
	}
	if healthy < enabled {
		return CheckResult{
			Name:   "Indexers Readiness",
			Status: "ok",
			Detail: fmt.Sprintf("%d of %d enabled indexer(s) ready (%d paused after failed searches — press Test in Indexers to see why)", healthy, enabled, enabled-healthy),
			Action: "open_indexers",
		}
	}
	return CheckResult{
		Name:   "Indexers Readiness",
		Status: "ok",
		Detail: fmt.Sprintf("%d enabled indexer(s) ready", healthy),
	}
}

func checkDownloaderReadiness(scope, stack string, usenetOn, torrentOn bool, readyUsenet, readyTorrent int) CheckResult {
	if scope == "none" || stack == "apps_only" {
		return CheckResult{
			Name:   "Downloader Readiness",
			Status: "ok",
			Detail: "Native downloaders are not required in the active workspace mode",
		}
	}
	ready := 0
	if usenetOn && readyUsenet > 0 {
		ready += readyUsenet
	}
	if torrentOn && readyTorrent > 0 {
		ready += readyTorrent
	}
	usenetMissing := usenetOn && readyUsenet <= 0
	torrentMissing := torrentOn && readyTorrent <= 0
	if ready <= 0 {
		detail := "Neither Usenet nor torrents is turned on — turn one on in Downloaders so Vibarr can download releases"
		switch {
		case usenetMissing && torrentMissing:
			detail = "Usenet is turned on but no Usenet provider is added and enabled, and the built-in torrent client is turned off — add your provider's server address, username and password, or turn the torrent client on, in Downloaders"
		case usenetMissing:
			detail = "Usenet is turned on but no Usenet provider is added and enabled — add your provider's server address, username and password in Downloaders"
		case torrentMissing:
			detail = "Torrents are turned on but the built-in torrent client is turned off — turn it on in Downloaders"
		}
		return CheckResult{
			Name:   "Downloader Readiness",
			Status: "warn",
			Detail: detail,
			Action: "open_clients",
		}
	}
	res := CheckResult{
		Name:   "Downloader Readiness",
		Status: "ok",
		Detail: fmt.Sprintf("%d ready downloader(s) active", ready),
	}
	switch {
	case usenetMissing:
		res.Detail += ". Usenet is turned on but has no enabled provider — add one in Downloaders or turn Usenet off"
		res.Action = "open_clients"
	case torrentMissing:
		res.Detail += ". Torrents are turned on but the built-in torrent client is turned off — turn it on in Downloaders or turn torrents off"
		res.Action = "open_clients"
	}
	return res
}

func checkTorrentVPNGuard(torrentsOn, killSwitchOn, vpnHealthy bool, vpnStatus string) CheckResult {
	if !torrentsOn {
		return CheckResult{
			Name:   "Torrent VPN Guard",
			Status: "ok",
			Detail: "Torrent downloads are turned off in the active workspace",
		}
	}
	if !killSwitchOn {
		return CheckResult{
			Name:   "Torrent VPN Guard",
			Status: "ok",
			Detail: "Torrents enabled without VPN kill-switch",
		}
	}
	if !vpnHealthy {
		why, next := vpnDownCause(vpnStatus)
		return CheckResult{
			Name:   "Torrent VPN Guard",
			Status: "error",
			Detail: fmt.Sprintf("The VPN kill-switch is on and %s, so torrents are paused to keep your address private — open VPN settings and %s", why, next),
			Action: "open_vpn",
		}
	}
	return CheckResult{
		Name:   "Torrent VPN Guard",
		Status: "ok",
		Detail: "VPN kill-switch is enabled and tunnel is connected",
	}
}

const backupFreshnessMaxAge = 7 * 24 * time.Hour

func checkBackupFreshness(ctx context.Context, dbm *db.Manager, backupsDir string, now time.Time) CheckResult {
	var newestFile string
	var newestAt time.Time
	if dir := strings.TrimSpace(backupsDir); dir != "" {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".db") {
					continue
				}
				info, ierr := e.Info()
				if ierr != nil || info.Size() <= 0 {
					continue
				}
				mt := info.ModTime().UTC()
				if newestAt.IsZero() || mt.After(newestAt) {
					newestAt = mt
					newestFile = name
				}
			}
		}
	}

	var schedRun, schedStatus string
	if dbm != nil && dbm.Main != nil {
		_ = dbm.ReadMain().QueryRowContext(ctx,
			"SELECT last_run_at, last_status FROM schedules WHERE task = 'verified_backup'",
		).Scan(&schedRun, &schedStatus)
	}
	schedNote := ""
	if strings.TrimSpace(schedRun) != "" {
		schedNote = fmt.Sprintf(" (scheduled backup last ran %s)", strings.TrimSpace(schedRun))
	}

	if newestAt.IsZero() {
		return CheckResult{
			Name:   "Backup Freshness",
			Status: "warn",
			Detail: "No verified database backup (.db) exists yet" + schedNote + " — create a backup to protect your library",
			Action: "open_backups",
		}
	}
	age := now.Sub(newestAt)
	if age > backupFreshnessMaxAge {
		days := int(age.Hours() / 24)
		return CheckResult{
			Name:   "Backup Freshness",
			Status: "warn",
			Detail: fmt.Sprintf("Newest backup (%s) is %d days old%s — create a fresh backup", newestFile, days, schedNote),
			Action: "open_backups",
		}
	}
	days := int(age.Hours() / 24)
	ageLabel := "less than 1 day old"
	if days == 1 {
		ageLabel = "1 day old"
	} else if days > 1 {
		ageLabel = fmt.Sprintf("%d days old", days)
	}
	return CheckResult{
		Name:   "Backup Freshness",
		Status: "ok",
		Detail: fmt.Sprintf("Newest backup (%s) is %s%s", newestFile, ageLabel, schedNote),
	}
}

const (
	stuckDownloadThreshold    = 24 * time.Hour
	failedDownloadAlertWindow = 7 * 24 * time.Hour
)

// stuckDownloadsSQL lists unfinished downloads. A failed one is left out once it is settled: the owner
// removed it, a newer download took over the same slot or episode, or that slot or episode has a file.
// The two texts match downloads.RemovedByOwner, which cannot be imported here.
const stuckDownloadsSQL = `
	SELECT d.state, d.updated_at, d.created_at
	FROM downloads d
	LEFT JOIN slots s ON s.id = d.slot_id
	LEFT JOIN episodes e ON e.id = d.episode_id
	LEFT JOIN (
		SELECT COALESCE(slot_id, 0) AS slot, COALESCE(episode_id, 0) AS episode, MAX(id) AS id
		FROM downloads
		WHERE state <> 'blocked' AND (slot_id IS NOT NULL OR episode_id IS NOT NULL)
		GROUP BY 1, 2
	) newest ON newest.slot = COALESCE(d.slot_id, 0) AND newest.episode = COALESCE(d.episode_id, 0)
	WHERE d.state IN ('completed', 'stable', 'unpacked')
	   OR (d.state = 'failed'
	       AND d.last_error NOT IN ('Removed from Download Manager', 'Removed from Vibarr Built-In Torrent')
	       AND COALESCE(newest.id, 0) <= d.id
	       AND COALESCE(e.file_path, s.file_path, '') = '')`

func checkStuckOrFailedDownloads(ctx context.Context, dbm *db.Manager, now time.Time) CheckResult {
	if dbm == nil || dbm.Main == nil {
		return CheckResult{
			Name:   "Stuck & Failed Downloads",
			Status: "ok",
			Detail: "No stuck or recent failed downloads older than 24 hours",
		}
	}
	rows, err := dbm.ReadMain().QueryContext(ctx, stuckDownloadsSQL)
	if err != nil {
		return CheckResult{
			Name:   "Stuck & Failed Downloads",
			Status: "ok",
			Detail: "No stuck or recent failed downloads older than 24 hours",
		}
	}
	defer rows.Close()

	stuckImport := 0
	stuckFailed := 0
	for rows.Next() {
		var state, updatedAt, createdAt string
		if rows.Scan(&state, &updatedAt, &createdAt) != nil {
			continue
		}
		ts, err := parseTimestamp(strings.TrimSpace(updatedAt))
		if err != nil {
			ts, err = parseTimestamp(strings.TrimSpace(createdAt))
		}
		if err != nil {
			continue
		}
		age := now.Sub(ts)
		if age <= stuckDownloadThreshold {
			continue
		}
		if state == "failed" {
			if age <= failedDownloadAlertWindow {
				stuckFailed++
			}
		} else {
			stuckImport++
		}
	}
	total := stuckImport + stuckFailed
	if total > 0 {
		return CheckResult{
			Name:   "Stuck & Failed Downloads",
			Status: "warn",
			Detail: fmt.Sprintf("%d download(s) stuck for over 24h (%d awaiting import, %d failed) — inspect queue", total, stuckImport, stuckFailed),
			Action: "open_queue",
		}
	}
	return CheckResult{
		Name:   "Stuck & Failed Downloads",
		Status: "ok",
		Detail: "No stuck or recent failed downloads older than 24 hours",
	}
}

var networkFilesystemWarning = db.NetworkFilesystemWarning

// checkConfigFilesystem warns when the databases live on a network share or FUSE mount.
func checkConfigFilesystem(configDir string) CheckResult {
	if InsideContainerLayer(configDir) {
		return CheckResult{
			Name:   "Config Folder Filesystem",
			Status: "error",
			Detail: "The config folder (" + configDir + ") is inside the container, not on a mapped volume: the database and settings are erased when the container is updated or re-created. Map a folder from your server to /config, then restart Vibarr.",
		}
	}
	if warning := networkFilesystemWarning(configDir); warning != "" {
		return CheckResult{Name: "Config Folder Filesystem", Status: "warn", Detail: warning}
	}
	detail := "Config folder is on a local filesystem"
	if fs := db.DetectFilesystem(configDir); fs.Type != "" {
		detail += " (" + fs.Type + ")"
	}
	return CheckResult{Name: "Config Folder Filesystem", Status: "ok", Detail: detail}
}

// checkScheduledBackup reports how the last scheduled database backup ended: a failed run is an error,
// a skipped run or a switched-off schedule is a warning.
func checkScheduledBackup(ctx context.Context, dbm *db.Manager) CheckResult {
	res := CheckResult{Name: "Scheduled Backup", Status: "ok"}
	var enabled int
	var lastRun, status, lastErr, summary string
	err := dbm.Main.QueryRowContext(ctx,
		"SELECT enabled, last_run_at, last_status, last_error, last_summary FROM schedules WHERE task = 'verified_backup'",
	).Scan(&enabled, &lastRun, &status, &lastErr, &summary)
	switch {
	case err != nil:
		res.Detail = "No scheduled backup has run yet"
	case status == "error":
		res.Status = "error"
		res.Detail = fmt.Sprintf("The last scheduled backup failed (%s): %s", lastRun, lastErr)
	case enabled == 0:
		res.Status = "warn"
		res.Detail = "Scheduled backups are turned off, so no automatic snapshot of the database is being taken"
	case status == "skipped":
		res.Status = "warn"
		res.Detail = fmt.Sprintf("The last scheduled backup did not run (%s): %s", lastRun, summary)
	case status == "ok":
		res.Detail = fmt.Sprintf("Last scheduled backup succeeded (%s)", lastRun)
	default:
		res.Detail = "No scheduled backup has run yet"
	}
	return res
}

// RuntimeMemory is a point-in-time view of the Go runtime's memory and goroutine usage.
type RuntimeMemory struct {
	AllocMB    float64 // live heap
	SysMB      float64 // total memory obtained from the OS
	LimitMB    float64 // soft memory limit, 0 when unlimited
	Goroutines int
}

const (
	goroutineWarn = 5000
	mib           = 1024 * 1024
)

func roundMB(b uint64) float64 { return math.Round(float64(b)/mib*10) / 10 }

// ReadRuntimeMemory samples heap, OS-reserved memory, the soft limit and goroutine count.
func ReadRuntimeMemory() RuntimeMemory {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	out := RuntimeMemory{AllocMB: roundMB(ms.HeapAlloc), SysMB: roundMB(ms.Sys), Goroutines: runtime.NumGoroutine()}
	if lim := debug.SetMemoryLimit(-1); lim > 0 && lim < math.MaxInt64 {
		out.LimitMB = roundMB(uint64(lim))
	}
	return out
}

// checkRuntimeMemory turns a snapshot into the plain-English "Memory & Runtime" Doctor line.
func checkRuntimeMemory(m RuntimeMemory) CheckResult {
	limit := "no soft limit"
	if m.LimitMB > 0 {
		limit = fmt.Sprintf("soft limit %.0f MB", m.LimitMB)
	}
	detail := fmt.Sprintf("Heap %.1f MB in use · %.1f MB reserved from the OS · %d goroutines (%s)", m.AllocMB, m.SysMB, m.Goroutines, limit)
	switch {
	case m.Goroutines >= goroutineWarn:
		return CheckResult{Name: "Memory & Runtime", Status: "warn", Detail: detail + " — unusually many goroutines; a restart will clear stuck work"}
	case m.LimitMB > 0 && m.AllocMB > m.LimitMB:
		return CheckResult{Name: "Memory & Runtime", Status: "warn", Detail: detail + " — live heap is above the soft limit; consider raising GOMEMLIMIT"}
	default:
		return CheckResult{Name: "Memory & Runtime", Status: "ok", Detail: detail}
	}
}

const (
	walWarnBytes      = 64 << 20  // 64 MiB
	walErrorBytes     = 512 << 20 // 512 MiB
	freelistWarnBytes = 32 << 20  // 32 MiB reclaimable free pages
	freelistWarnRatio = 0.35      // 35% of total pages unused
)

func checkDBFragmentation(stats db.DBStatsReport) CheckResult {
	totalDB := stats.Main.DBBytes + stats.Activity.DBBytes + stats.Cache.DBBytes
	totalFree := stats.Main.ReclaimableBytes + stats.Activity.ReclaimableBytes + stats.Cache.ReclaimableBytes
	worstName := ""
	var worstStats db.DBFileStats
	for _, entry := range []struct {
		name string
		st   db.DBFileStats
	}{
		{"vibarr.db", stats.Main},
		{"activity.db", stats.Activity},
		{"cache.db", stats.Cache},
	} {
		if entry.st.ReclaimableBytes >= freelistWarnBytes && entry.st.FreelistRatio >= freelistWarnRatio {
			if entry.st.ReclaimableBytes > worstStats.ReclaimableBytes {
				worstName = entry.name
				worstStats = entry.st
			}
		}
	}
	if worstName != "" {
		return CheckResult{
			Name:   "SQLite Storage & Fragmentation",
			Status: "warn",
			Detail: fmt.Sprintf("%s has %s of unused free pages (%.0f%% of %s) — click Checkpoint WAL to compact and reclaim disk space",
				worstName, formatBytesCompact(worstStats.ReclaimableBytes), worstStats.FreelistRatio*100, formatBytesCompact(worstStats.DBBytes)),
			Action: "checkpoint_wal",
		}
	}
	return CheckResult{
		Name:   "SQLite Storage & Fragmentation",
		Status: "ok",
		Detail: fmt.Sprintf("Total SQLite footprint %s (%s reclaimable free pages)",
			formatBytesCompact(totalDB), formatBytesCompact(totalFree)),
	}
}

func formatBytesCompact(b int64) string {
	if b <= 0 {
		return "0 KB"
	}
	if b >= 1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
	}
	return fmt.Sprintf("%d KB", (b+1023)/1024)
}

func dbSizeSummary(dbBytes int64) string {
	if dbBytes <= 0 {
		return ""
	}
	return ", DB " + formatBytesCompact(dbBytes)
}

func checkWALBloat(configDir string) CheckResult {
	var maxBytes int64
	var worstName string
	for _, name := range []string{"vibarr.db-wal", "activity.db-wal", "cache.db-wal"} {
		if fi, err := os.Stat(filepath.Join(configDir, name)); err == nil && fi.Size() > maxBytes {
			maxBytes = fi.Size()
			worstName = name
		}
	}
	mb := float64(maxBytes) / (1024 * 1024)
	switch {
	case maxBytes >= walErrorBytes:
		return CheckResult{
			Name:   "SQLite WAL Checkpoint Health",
			Status: "error",
			Detail: fmt.Sprintf("%s is %.1f MB (above 512 MB ceiling) — run Checkpoint WAL to reclaim space", worstName, mb),
			Action: "checkpoint_wal",
		}
	case maxBytes >= walWarnBytes:
		return CheckResult{
			Name:   "SQLite WAL Checkpoint Health",
			Status: "warn",
			Detail: fmt.Sprintf("%s is %.1f MB (above 64 MB threshold) — click Checkpoint WAL to compact", worstName, mb),
			Action: "checkpoint_wal",
		}
	default:
		return CheckResult{
			Name:   "SQLite WAL Checkpoint Health",
			Status: "ok",
			Detail: fmt.Sprintf("WAL journals healthy (largest: %.1f MB)", mb),
		}
	}
}

// CheckpointWAL runs a mutex-synchronized TRUNCATE WAL checkpoint, PRAGMA optimize,
// PRAGMA shrink_memory, and automatic VACUUM (if heavily fragmented) on both SQLite DBs.
func CheckpointWAL(ctx context.Context, dbm *db.Manager) map[string]any {
	if dbm == nil {
		return map[string]any{"ok": true}
	}
	rep := dbm.CheckpointAndOptimize(ctx)
	out := map[string]any{"ok": rep.OK}
	if rep.Main != nil {
		out["main"] = rep.Main
	}
	if rep.Activity != nil {
		out["activity"] = rep.Activity
	}
	return out
}

var (
	mediaBinMu    sync.Mutex
	mediaBinAt    time.Time
	mediaBinCache CheckResult
)

func checkMediaBinaries() CheckResult {
	mediaBinMu.Lock()
	defer mediaBinMu.Unlock()
	if !mediaBinAt.IsZero() && time.Since(mediaBinAt) < 5*time.Minute {
		return mediaBinCache
	}
	ffmpegPath, errFF := exec.LookPath("ffmpeg")
	ffprobePath, errFP := exec.LookPath("ffprobe")
	var res CheckResult
	switch {
	case errFF == nil && errFP == nil:
		res = CheckResult{
			Name:   "FFmpeg & FFprobe Media Engine",
			Status: "ok",
			Detail: fmt.Sprintf("Ready for Media Convert & stream inspection (%s, %s)", filepath.Base(ffmpegPath), filepath.Base(ffprobePath)),
		}
	case errFP != nil && errFF != nil:
		res = CheckResult{
			Name:   "FFmpeg & FFprobe Media Engine",
			Status: "warn",
			Detail: "ffmpeg and ffprobe not found on PATH — Media Convert is disabled; Web Player limited to browser-native MP4/WebM",
			Action: "open_convert",
		}
	case errFP != nil:
		res = CheckResult{
			Name:   "FFmpeg & FFprobe Media Engine",
			Status: "warn",
			Detail: "ffprobe missing on PATH — stream inspection and post-transcode verification require ffprobe",
			Action: "open_convert",
		}
	default:
		res = CheckResult{
			Name:   "FFmpeg & FFprobe Media Engine",
			Status: "warn",
			Detail: "ffmpeg missing on PATH — stream inspection works, but Media Convert GPU transcoding is unavailable",
			Action: "open_convert",
		}
	}
	mediaBinCache = res
	mediaBinAt = time.Now()
	return res
}

func walSizeSummary(walPath string) string {
	fi, err := os.Stat(walPath)
	if err != nil {
		return ""
	}
	mb := float64(fi.Size()) / (1024 * 1024)
	if mb >= 1.0 {
		return fmt.Sprintf(", WAL %.1f MB", mb)
	}
	return fmt.Sprintf(", WAL %d KB", (fi.Size()+1023)/1024)
}

var (
	hardlinkMu    sync.Mutex
	hardlinkKey   string
	hardlinkAt    time.Time
	hardlinkCache CheckResult
)

// hardlinkCheck probes whether staging and media (or, before they are configured, the config folder)
// support hardlinks. The probe creates and removes files, so a passing result for the same folders is
// reused for doctorReuseWindow; any other result, or a change of folders, probes again.
// The filesystem probe runs without holding hardlinkMu and is bounded by volumeProbeTimeout so an
// unresponsive network share can never pile up Doctor callers.
func hardlinkCheck(configDir, stagingDir, mediaDir string) CheckResult {
	key := configDir + "\x00" + stagingDir + "\x00" + mediaDir
	hardlinkMu.Lock()
	if key == hardlinkKey && hardlinkCache.Status == "ok" && time.Since(hardlinkAt) < doctorReuseWindow {
		cached := hardlinkCache
		hardlinkMu.Unlock()
		return cached
	}
	hardlinkMu.Unlock()

	probeKey := "hardlink\x00" + key
	flight := &checkProbeFlight{done: make(chan struct{})}
	actual, loaded := probesInFlight.LoadOrStore(probeKey, flight)
	if loaded {
		flight = actual.(*checkProbeFlight)
	} else {
		go func() {
			var res CheckResult
			if stagingDir != "" && mediaDir != "" {
				res = checkStagingToMediaHardlink(stagingDir, mediaDir)
			} else {
				res = checkSingleDirHardlink(configDir)
			}
			hardlinkMu.Lock()
			hardlinkKey, hardlinkAt, hardlinkCache = key, time.Now(), res
			hardlinkMu.Unlock()
			flight.res = &res
			probesInFlight.Delete(probeKey)
			close(flight.done)
		}()
	}
	timer := time.NewTimer(volumeProbeTimeout)
	defer timer.Stop()
	select {
	case <-flight.done:
		return *flight.res
	case <-timer.C:
		return CheckResult{
			Name:   hardlinkCheckName(stagingDir, mediaDir),
			Status: "warn",
			Detail: "Hardlink check timed out — storage volume did not respond in time",
			Action: "open_roots",
		}
	}
}

func hardlinkCheckName(stagingDir, mediaDir string) string {
	if stagingDir != "" && mediaDir != "" {
		return "Staging → Media Hardlink Check"
	}
	return "Hardlink & Atomic Move Check"
}

func checkSingleDirHardlink(dir string) CheckResult {
	srcFile, err := os.CreateTemp(dir, ".vibarr_hl_src_*")
	if err != nil {
		return CheckResult{
			Name:   "Hardlink & Atomic Move Check",
			Status: "error",
			Detail: folderNotWritableDetail(dir, err),
		}
	}
	src := srcFile.Name()
	_, _ = srcFile.WriteString("ok")
	_ = srcFile.Close()
	dst := filepath.Join(dir, ".vibarr_hl_dst_"+filepath.Base(src))
	defer os.Remove(src)
	defer os.Remove(dst)
	if err := os.Link(src, dst); err != nil {
		return CheckResult{
			Name:   "Hardlink & Atomic Move Check",
			Status: "warn",
			Detail: fmt.Sprintf("The disk holding %q does not support hardlinks — imports will copy files instead, which is slower and uses more space; keep downloads and media on one disk that supports hardlinks to avoid that", dir),
			Action: "open_roots",
		}
	}
	return CheckResult{
		Name:   "Hardlink & Atomic Move Check",
		Status: "ok",
		Detail: "Atomic hardlinks verified on config filesystem (configure Staging & Media paths in Media Hunt → Root Folders to test cross-folder hardlinks)",
		Action: "open_roots",
	}
}

func checkStagingToMediaHardlink(stagingDir, mediaDir string) CheckResult {
	stInfo, err := os.Stat(stagingDir)
	if err != nil || !stInfo.IsDir() {
		// Neither folder exists yet (a fresh install): nothing has been chosen, so there is nothing to warn about.
		if _, mdErr := os.Stat(mediaDir); os.IsNotExist(err) && os.IsNotExist(mdErr) {
			return CheckResult{
				Name:   "Staging → Media Hardlink Check",
				Status: "info",
				Detail: "Download and media folders are not set up yet — add them in Media Hunt → Root Folders",
				Action: "open_roots",
			}
		}
		return CheckResult{
			Name:   "Staging → Media Hardlink Check",
			Status: "warn",
			Detail: fmt.Sprintf("Staging path %q is missing or not a directory — update in Media Hunt → Root Folders", stagingDir),
			Action: "open_roots",
		}
	}
	mdInfo, err := os.Stat(mediaDir)
	if err != nil || !mdInfo.IsDir() {
		return CheckResult{
			Name:   "Staging → Media Hardlink Check",
			Status: "warn",
			Detail: fmt.Sprintf("Media library path %q is missing or not a directory — update in Media Hunt → Root Folders", mediaDir),
			Action: "open_roots",
		}
	}
	srcFile, err := os.CreateTemp(stagingDir, ".vibarr_hl_probe_*")
	if err != nil {
		return CheckResult{
			Name:   "Staging → Media Hardlink Check",
			Status: "error",
			Detail: folderNotWritableDetail(stagingDir, err),
			Action: "open_roots",
		}
	}
	src := srcFile.Name()
	_, _ = srcFile.WriteString("ok")
	_ = srcFile.Close()
	dst := filepath.Join(mediaDir, ".vibarr_hl_dst_"+filepath.Base(src))
	defer os.Remove(src)
	defer os.Remove(dst)
	if err := os.Link(src, dst); err != nil {
		switch {
		case fserr.IsCrossDevice(err):
			return CheckResult{
				Name:   "Staging → Media Hardlink Check",
				Status: "warn",
				Detail: fmt.Sprintf("Cross-filesystem mount detected between %q and %q — imports will safely fall back to atomic copy; mount both under one parent volume for instant zero-copy hardlinks", stagingDir, mediaDir),
				Action: "open_roots",
			}
		case errors.Is(err, syscall.EACCES) || os.IsPermission(err):
			return CheckResult{
				Name:   "Staging → Media Hardlink Check",
				Status: "error",
				Detail: folderNotWritableDetail(mediaDir, err),
				Action: "open_roots",
			}
		case errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP):
			return CheckResult{
				Name:   "Staging → Media Hardlink Check",
				Status: "warn",
				Detail: fmt.Sprintf("Filesystem does not support hardlinks (e.g. SMB/exFAT/FUSE) between %q and %q — imports will safely fall back to atomic copy", stagingDir, mediaDir),
				Action: "open_roots",
			}
		default:
			return CheckResult{
				Name:   "Staging → Media Hardlink Check",
				Status: "warn",
				Detail: hardlinkFailedDetail(stagingDir, mediaDir, err),
				Action: "open_roots",
			}
		}
	}
	return CheckResult{
		Name:   "Staging → Media Hardlink Check",
		Status: "ok",
		Detail: fmt.Sprintf("Instant zero-copy hardlinks verified between %s and %s", stagingDir, mediaDir),
	}
}

// vpnDownCause turns the stored VPN status into the cause and the next step in plain words.
func vpnDownCause(status string) (why, next string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "auth_failed":
		return "the VPN container refused Vibarr's login", "enter the API key or the username and password of the VPN container again"
	case "unreachable":
		return "Vibarr cannot reach the VPN container", "check that the VPN container is running and its address is correct"
	case "unconfigured":
		return "no VPN container address is set", "enter the address of your VPN container, or turn the kill-switch off"
	}
	return "the VPN is disconnected", "check that the VPN container is running and connected to your VPN provider"
}

func freeSpaceUnreadableDetail(dir string, err error) string {
	if errors.Is(err, errVolumeUnresponsive) {
		return fmt.Sprintf("Could not read free space for %q: the disk did not answer in time — check that the disk or network share is connected", dir)
	}
	return fmt.Sprintf("Could not read free space for %q: %s — check that the disk or network share is connected", dir, folderProblem(err))
}

func hardlinkFailedDetail(stagingDir, mediaDir string, err error) string {
	why := "the disk refused the link"
	switch {
	case errors.Is(err, syscall.EROFS):
		why = "the media disk is mounted read-only"
	case errors.Is(err, syscall.ENOSPC):
		why = "the media disk is full"
	}
	return fmt.Sprintf("Could not hardlink from %q to %q: %s — imports will copy files instead, which is slower and uses more space", stagingDir, mediaDir, why)
}

// libraryIsEmpty reports whether no title has ever been added; any doubt counts as not empty.
func libraryIsEmpty(ctx context.Context, dbm *db.Manager) bool {
	if dbm == nil || dbm.Main == nil {
		return false
	}
	var exists int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM titles)").Scan(&exists); err != nil {
		return false
	}
	return exists == 0
}

func folderNotChosenYet(name string) *CheckResult {
	return &CheckResult{
		Name:   name,
		Status: "info",
		Detail: "Folder not chosen yet — pick or create it in Root Folders & Paths (the Home walkthrough takes you there)",
		Action: "open_roots",
	}
}
