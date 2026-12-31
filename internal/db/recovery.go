package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Optional test seams invoked at recovery publication boundaries so tests can verify
// crash and interruption safety before quarantine, between quarantine and publish, and after publish.
var (
	recoveryHooksMu             sync.Mutex
	beforeRecoveryPublishHook   func(stagedPath string) error
	afterRecoveryQuarantineHook func(stagedPath string) error
	afterRecoveryPublishHook    func(mainPath string) error
	backupInfoHook              = func(de os.DirEntry) (os.FileInfo, error) { return de.Info() }
	verifyUsersQueryHook        func(ctx context.Context, conn *sql.DB) (string, error)
)

// SetRecoveryHooksForTest installs recovery boundary hooks for cross-package crash tests
// and returns a restore function. It is a no-op outside go test.
func SetRecoveryHooksForTest(beforePublish, afterQuarantine, afterPublish func(string) error) func() {
	if !testing.Testing() {
		return func() {}
	}
	recoveryHooksMu.Lock()
	prevBefore, prevAfterQ, prevAfterP := beforeRecoveryPublishHook, afterRecoveryQuarantineHook, afterRecoveryPublishHook
	beforeRecoveryPublishHook = beforePublish
	afterRecoveryQuarantineHook = afterQuarantine
	afterRecoveryPublishHook = afterPublish
	recoveryHooksMu.Unlock()
	return func() {
		recoveryHooksMu.Lock()
		beforeRecoveryPublishHook = prevBefore
		afterRecoveryQuarantineHook = prevAfterQ
		afterRecoveryPublishHook = prevAfterP
		recoveryHooksMu.Unlock()
	}
}

func currentRecoveryBoundaryHooks() (beforePublish, afterQuarantine, afterPublish func(string) error) {
	recoveryHooksMu.Lock()
	beforePublish = beforeRecoveryPublishHook
	afterQuarantine = afterRecoveryQuarantineHook
	afterPublish = afterRecoveryPublishHook
	recoveryHooksMu.Unlock()
	return beforePublish, afterQuarantine, afterPublish
}

// RecoveryReport describes any automatic boot-time SQLite corruption recovery performed by OpenWithRecovery.
type RecoveryReport struct {
	MainRecovered    bool   `json:"main_recovered"`
	MainQuarantine   string `json:"main_quarantine,omitempty"`
	MainRestoredFrom string `json:"main_restored_from,omitempty"`
	MainError        string `json:"main_error,omitempty"`
	// MainBackupTime is when the restored backup was written; MainSkippedNewer counts newer backups that failed verification.
	MainBackupTime    time.Time `json:"main_backup_time,omitempty"`
	MainSkippedNewer  int       `json:"main_skipped_newer,omitempty"`
	ActivityRecovered bool      `json:"activity_recovered"`
	ActivityQuarant   string    `json:"activity_quarantine,omitempty"`
	CacheRecovered    bool      `json:"cache_recovered"`
	CacheQuarant      string    `json:"cache_quarantine,omitempty"`
}

// OpenWithRecovery opens both SQLite databases and verifies each with PRAGMA quick_check.
// If activity.db is corrupt, it is quarantined and recreated cleanly (ephemeral event log).
// If main.db fails to open or fails quick_check, it is quarantined (never deleted) and
// automatically restored from the newest verified .db snapshot in backupsDir (if one exists),
// revoking all sessions and active invite links for safety.
func OpenWithRecovery(mainPath, activityPath, backupsDir string) (*Manager, *RecoveryReport, error) {
	if err := os.MkdirAll(filepath.Dir(mainPath), 0o700); err != nil {
		return nil, nil, err
	}
	if err := CheckDatabaseFilesystem(filepath.Dir(mainPath)); err != nil {
		return nil, nil, err
	}
	if warning := NetworkFilesystemWarning(filepath.Dir(mainPath)); warning != "" {
		slog.Warn(warning)
	}
	vault, err := openSecretVault(mainPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open credential vault: %w", err)
	}
	rep := &RecoveryReport{}

	// A missing or zero-length main database next to a verified backup is data loss (full disk, interrupted
	// copy, filesystem repair), not a first run: SQLite would silently create an empty database, the setup
	// wizard would reappear, and scheduled backups of the empty file would rotate the real ones out.
	var mainDB *sql.DB
	if mainDBMissingOrEmpty(mainPath) {
		best := findNewestVerifiedBackup(backupsDir)
		if best.newerErr != nil {
			rep.MainError = "main database file is missing or empty"
			return nil, rep, fmt.Errorf("%s and backup %s requires a newer Vibarr build: %w",
				rep.MainError, filepath.Base(best.newerPath), best.newerErr)
		}
		if best.ioErr != nil {
			rep.MainError = "main database file is missing or empty"
			return nil, rep, fmt.Errorf("%s and backup verification in %s encountered an I/O error: %w",
				rep.MainError, backupsDir, best.ioErr)
		}
		if best.path != "" {
			rep.MainError = "main database file is missing or empty"
			if err := refuseStaleBackup(best, backupsDir); err != nil {
				return nil, rep, fmt.Errorf("%s: %w", rep.MainError, err)
			}
			if mainDB, err = restoreMainFromBackup(mainPath, best, backupsDir, rep); err != nil {
				return nil, rep, err
			}
		} else if folderWasInUse(activityPath) && os.Getenv(StartEmptyEnv) != "1" {
			rep.MainError = "main database file is missing or empty"
			return nil, rep, fmt.Errorf("%s (%s) but this folder was used before and %s holds no backup to restore. "+
				"Nothing was changed. Put the database file or a backup back, or start once with %s=1 to begin again with an empty database",
				rep.MainError, mainPath, backupsDir, StartEmptyEnv)
		}
	}
	if mainDB == nil {
		mainDB, err = openAndQuickCheck(mainPath, mainSchema, backupsDir)
		if err != nil {
			if errors.Is(err, ErrDatabaseNewer) {
				rbEnv := strings.TrimSpace(os.Getenv(RollbackToCompatibleSnapshotEnv))
				if rbEnv != "" && rbEnv != "0" {
					snap, rbErr := resolveRollbackSnapshot(mainPath, backupsDir, rbEnv)
					if rbErr != nil {
						return nil, rep, fmt.Errorf("open main db: %w (%v)", err, rbErr)
					}
					slog.Warn("rolling back newer database to compatible pre-upgrade snapshot; changes made after the snapshot timestamp were rolled back",
						"env", RollbackToCompatibleSnapshotEnv,
						"snapshot", filepath.Base(snap.path),
						"snapshot_time", snap.modTime.UTC().Format(time.RFC3339))
					if mainDB, err = restoreMainFromBackupWithReason(mainPath, snap, backupsDir, rep, "newer"); err != nil {
						return nil, rep, fmt.Errorf("rollback to compatible snapshot %s: %w", filepath.Base(snap.path), err)
					}
				} else {
					return nil, rep, fmt.Errorf("open main db: %w%s", err, downgradeHint(mainPath, backupsDir))
				}
			} else if !looksCorruptDB(err) {
				return nil, rep, fmt.Errorf("open main db: %w", err)
			} else {
				rep.MainError = err.Error()
				best := findNewestVerifiedBackup(backupsDir)
				if best.newerErr != nil {
					return nil, rep, fmt.Errorf("open main db (backup %s requires a newer Vibarr build; original: %s): %w",
						filepath.Base(best.newerPath), rep.MainError, best.newerErr)
				}
				if best.path == "" {
					if best.ioErr != nil {
						return nil, rep, fmt.Errorf("open main db (corrupt and backup verification failed with I/O error: %v): %w", best.ioErr, err)
					}
					return nil, rep, fmt.Errorf("open main db (corrupt and no verified backup in %s): %w", backupsDir, err)
				}
				if serr := refuseStaleBackup(best, backupsDir); serr != nil {
					return nil, rep, fmt.Errorf("open main db: %w (original: %s)", serr, rep.MainError)
				}
				if mainDB, err = restoreMainFromBackup(mainPath, best, backupsDir, rep); err != nil {
					return nil, rep, fmt.Errorf("%w (original: %s)", err, rep.MainError)
				}
			}
		}
	}

	actDB, err := openAndQuickCheck(activityPath, activitySchema, "")
	if err != nil {
		// activity.db holds ephemeral event history; quarantine and recreate on corruption or schema downgrade.
		if !errors.Is(err, ErrDatabaseNewer) && !looksCorruptDB(err) {
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("open activity db: %w", err)
		}
		qPath, qErr := quarantineSQLiteFiles(activityPath)
		if qErr != nil {
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("quarantine corrupt activity db: %w (original: %v)", qErr, err)
		}
		if errors.Is(err, ErrDatabaseNewer) {
			slog.Warn("activity database was written by a newer version; quarantined and recreated", "quarantine", qPath, "error", err)
		}
		actDB, err = openAndQuickCheck(activityPath, activitySchema, "")
		if err != nil {
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("recreate activity db: %w", err)
		}
		rep.ActivityRecovered = true
		rep.ActivityQuarant = qPath
	}

	cachePath := cachePathFor(activityPath)
	cacheDB, err := openAndQuickCheck(cachePath, cacheSchema, "")
	if err != nil {
		// cache.db holds only rebuildable external caches; quarantine and recreate on corruption or schema mismatch.
		if !errors.Is(err, ErrDatabaseNewer) && !looksCorruptDB(err) {
			_ = actDB.Close()
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("open cache db: %w", err)
		}
		qPath, qErr := quarantineSQLiteFiles(cachePath)
		if qErr != nil {
			_ = actDB.Close()
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("quarantine corrupt cache db: %w (original: %v)", qErr, err)
		}
		cacheDB, err = openAndQuickCheck(cachePath, cacheSchema, "")
		if err != nil {
			_ = actDB.Close()
			_ = mainDB.Close()
			return nil, rep, fmt.Errorf("recreate cache db: %w", err)
		}
		rep.CacheRecovered = true
		rep.CacheQuarant = qPath
	}

	mainRO, err := openSQLiteReadOnly(mainPath, 2)
	if err != nil {
		_ = cacheDB.Close()
		_ = actDB.Close()
		_ = mainDB.Close()
		return nil, rep, fmt.Errorf("open main read pool: %w", err)
	}

	restrictDBFilePerms(mainPath)
	restrictDBFilePerms(activityPath)
	restrictDBFilePerms(cachePath)

	mgr := &Manager{
		Main:         mainDB,
		MainRO:       mainRO,
		Activity:     actDB,
		Cache:        cacheDB,
		mainPath:     mainPath,
		activityPath: activityPath,
		cachePath:    cachePath,
		vault:        vault,
		// All files passed quick_check a moment ago in openAndQuickCheck.
		lastIntegrityPass: time.Now(),
	}
	if err := mgr.bindVaultKey(context.Background()); err != nil {
		_ = mgr.Close()
		return nil, rep, fmt.Errorf("open credential vault: %w", err)
	}
	if err := mgr.migrateSecretsAtRest(context.Background()); err != nil {
		_ = mgr.Close()
		return nil, rep, fmt.Errorf("migrate secrets at rest: %w", err)
	}
	mgr.migrateLegacyEPGToCache(context.Background())
	return mgr, rep, nil
}

// mainDBMissingOrEmpty reports whether the main database file does not exist or has no content.
// StartEmptyEnv, set to 1, lets a server start with a new empty database in a folder that was in use
// but has lost its main database and has no backup to restore.
const StartEmptyEnv = "VIBARR_START_WITH_EMPTY_DATABASE"

// folderWasInUse reports whether the activity or cache database next to the main one already holds data.
func folderWasInUse(activityPath string) bool {
	for _, p := range []string{activityPath, cachePathFor(activityPath)} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return true
		}
	}
	return false
}

func mainDBMissingOrEmpty(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	return fi.Mode().IsRegular() && fi.Size() == 0
}

// closeOpenSignIn turns password sign-in on in the staged copy when the backup was saved with sign-in
// switched off: the damaged database can no longer say whether the owner has changed that since.
func closeOpenSignIn(ctx context.Context, stagedPath string) error {
	conn, err := sql.Open("sqlite", SQLiteFileURI(stagedPath, false)+"?_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)")
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	res, err := conn.ExecContext(ctx,
		`UPDATE settings SET value_json = '"login"', updated_at = ? WHERE namespace = 'general' AND key = 'auth_mode' AND TRIM(value_json) IN ('"no_auth"', '"local_bypass"')`,
		time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		slog.Warn("the recovered backup had sign-in switched off; password sign-in is now on")
	}
	return conn.Close()
}

// RollbackToCompatibleSnapshotEnv, set to 1, opts into moving a newer main database aside as
// vibarr.db.newer-<ts> and restoring the newest compatible pre-upgrade snapshot on downgrade.
const RollbackToCompatibleSnapshotEnv = "VIBARR_ROLLBACK_TO_COMPATIBLE_SNAPSHOT"

// restoreMainFromBackup prepares a staged copy of the verified backup (applying migrations and
// revoking all sessions, API keys, invites, device and peer credentials BEFORE publication),
// then quarantines whatever is at mainPath and atomically renames the sanitized copy into place.
// Because revocation happens on the staged file prior to os.Rename, a crash before or after
// publication can never resurrect historical credentials.
func restoreMainFromBackup(mainPath string, best verifiedBackup, backupsDir string, rep *RecoveryReport) (*sql.DB, error) {
	return restoreMainFromBackupWithReason(mainPath, best, backupsDir, rep, "corrupt")
}

func restoreMainFromBackupWithReason(mainPath string, best verifiedBackup, backupsDir string, rep *RecoveryReport, reason string) (*sql.DB, error) {
	bestBackup := best.path
	staged := mainPath + ".recovering.tmp"
	_ = os.Remove(staged)
	_ = os.Remove(staged + "-wal")
	_ = os.Remove(staged + "-shm")
	_ = os.Remove(staged + "-journal")
	if cpErr := copyFileSynced(bestBackup, staged); cpErr != nil {
		return nil, fmt.Errorf("stage recovery db from %s: %w", filepath.Base(bestBackup), cpErr)
	}
	cleanupStaged := func() {
		_ = os.Remove(staged)
		_ = os.Remove(staged + "-wal")
		_ = os.Remove(staged + "-shm")
		_ = os.Remove(staged + "-journal")
	}
	if err := PrepareStagedRestoreSnapshot(context.Background(), staged); err != nil {
		cleanupStaged()
		return nil, fmt.Errorf("prepare staged recovery db: %w", err)
	}
	if err := closeOpenSignIn(context.Background(), staged); err != nil {
		cleanupStaged()
		return nil, fmt.Errorf("turn password sign-in on in the recovery db: %w", err)
	}
	if err := syncFilePath(staged); err != nil {
		cleanupStaged()
		return nil, fmt.Errorf("sync staged recovery db: %w", err)
	}
	beforePubHook, afterQHook, afterPubHook := currentRecoveryBoundaryHooks()
	if beforePubHook != nil {
		if err := beforePubHook(staged); err != nil {
			cleanupStaged()
			return nil, err
		}
	}
	qPath, qErr := moveAsideSQLiteFiles(mainPath, reason)
	if qErr != nil {
		cleanupStaged()
		return nil, fmt.Errorf("quarantine main db: %w", qErr)
	}
	restoreQuarantined := func() {
		if qPath == "" {
			return
		}
		for _, suf := range []string{"", "-journal", "-shm", "-wal"} {
			src := qPath + suf
			dst := mainPath + suf
			if _, err := os.Stat(src); err == nil {
				if rerr := quarantineRename(src, dst); rerr != nil {
					slog.Error("failed to restore quarantined sqlite file after publish failure", "src", src, "dst", dst, "err", rerr)
				}
			}
		}
		_ = syncDirHook(filepath.Dir(mainPath))
	}
	if afterQHook != nil {
		if err := afterQHook(staged); err != nil {
			restoreQuarantined()
			cleanupStaged()
			return nil, err
		}
	}
	if err := os.Rename(staged, mainPath); err != nil {
		restoreQuarantined()
		cleanupStaged()
		return nil, fmt.Errorf("publish recovery db from %s: %w", filepath.Base(bestBackup), err)
	}
	if err := syncDirHook(filepath.Dir(mainPath)); err != nil {
		return nil, fmt.Errorf("sync recovery directory: %w", err)
	}
	if afterPubHook != nil {
		if err := afterPubHook(mainPath); err != nil {
			return nil, err
		}
	}
	mainDB, err := openAndQuickCheck(mainPath, mainSchema, backupsDir)
	if err != nil {
		return nil, fmt.Errorf("re-open restored main db: %w", err)
	}
	rep.MainRecovered = true
	rep.MainQuarantine = qPath
	rep.MainRestoredFrom = filepath.Base(bestBackup)
	rep.MainBackupTime = best.modTime.UTC()
	rep.MainSkippedNewer = best.skippedNewer
	return mainDB, nil
}

// resolveRollbackSnapshot validates VIBARR_ROLLBACK_TO_COMPATIBLE_SNAPSHOT. When set to "1",
// it refuses if a vibarr.db.newer-* file already exists so a leftover env var never loops or piles
// up copies; setting it to the exact snapshot filename explicitly authorizes that snapshot.
func resolveRollbackSnapshot(mainPath, backupsDir, envVal string) (verifiedBackup, error) {
	if envVal == "1" {
		if existing, _ := filepath.Glob(mainPath + ".newer-*"); len(existing) > 0 {
			sort.Strings(existing)
			snap := findCompatiblePreUpgradeSnapshot(backupsDir)
			hint := ""
			if snap.path != "" {
				hint = fmt.Sprintf("; set %s=%s to explicitly roll back again", RollbackToCompatibleSnapshotEnv, filepath.Base(snap.path))
			}
			return verifiedBackup{}, fmt.Errorf("refusing %s=1 because %s already exists%s",
				RollbackToCompatibleSnapshotEnv, filepath.Base(existing[0]), hint)
		}
		snap := findCompatiblePreUpgradeSnapshot(backupsDir)
		if snap.path == "" {
			return verifiedBackup{}, fmt.Errorf("rollback requested via %s=1, but no compatible pre-upgrade snapshot was found in %s",
				RollbackToCompatibleSnapshotEnv, backupsDir)
		}
		return snap, nil
	}
	if filepath.Base(envVal) != envVal || strings.ContainsAny(envVal, `/\`) {
		return verifiedBackup{}, fmt.Errorf("invalid %s value %q: expected 1 or an exact snapshot filename in %s",
			RollbackToCompatibleSnapshotEnv, envVal, backupsDir)
	}
	if strings.TrimSpace(backupsDir) == "" {
		return verifiedBackup{}, fmt.Errorf("rollback requested via %s=%s, but backups directory is empty",
			RollbackToCompatibleSnapshotEnv, envVal)
	}
	p := filepath.Join(backupsDir, envVal)
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return verifiedBackup{}, fmt.Errorf("rollback snapshot %s was not found in %s", envVal, backupsDir)
	}
	outcome, verr := verifyBackupSnapshot(p, fi.Size())
	if outcome != backupVerifiedOK {
		return verifiedBackup{}, fmt.Errorf("rollback snapshot %s is not compatible or failed verification: %v", envVal, verr)
	}
	return verifiedBackup{path: p, modTime: fi.ModTime(), newest: fi.ModTime()}, nil
}

// findCompatiblePreUpgradeSnapshot returns the newest verified pre-upgrade snapshot in backupsDir
// that this build's schema can open.
func findCompatiblePreUpgradeSnapshot(backupsDir string) verifiedBackup {
	if strings.TrimSpace(backupsDir) == "" {
		return verifiedBackup{}
	}
	matches, _ := filepath.Glob(filepath.Join(backupsDir, "vibarr_"+preUpgradeBackupLabel+"_*.db"))
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, p := range matches {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
			continue
		}
		if outcome, _ := verifyBackupSnapshot(p, fi.Size()); outcome == backupVerifiedOK {
			return verifiedBackup{path: p, modTime: fi.ModTime(), newest: fi.ModTime()}
		}
	}
	return verifiedBackup{}
}

// openAndQuickCheck opens a database for a server start and verifies it. preUpgradeBackupsDir is where
// the main database is snapshotted before a schema upgrade; pass "" for the activity database.
func openAndQuickCheck(path, schema, preUpgradeBackupsDir string) (*sql.DB, error) {
	conn, err := openSQLiteForUpgrade(path, schema, preUpgradeBackupsDir)
	if err != nil {
		return nil, err
	}
	var res string
	if err := conn.QueryRow("PRAGMA quick_check").Scan(&res); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("quick_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(res), "ok") {
		_ = conn.Close()
		return nil, fmt.Errorf("database disk image is malformed: quick_check=%s", res)
	}
	return conn, nil
}

var errPreUpgradeSnapshotFailed = errors.New("snapshot before upgrading the database failed")

// LooksCorruptDB reports whether err indicates SQLite file corruption rather than a
// permission, schema-version, vault-key, or I/O error.
func LooksCorruptDB(err error) bool {
	return looksCorruptDB(err)
}

func looksCorruptDB(err error) bool {
	if err == nil || errors.Is(err, errPreUpgradeSnapshotFailed) {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"malformed",
		"not a database",
		"corrupt",
		"sqlite_corrupt",
		"sqlite_notadb",
		"quick_check=",
		"file is encrypted",
		"page ",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// quarantineRename is a package-level seam for os.Rename so tests can verify
// sidecar quarantine failure handling deterministically.
var quarantineRename = os.Rename

// quarantineSQLiteFiles renames path (plus any -wal/-shm sidecars) to <path>.corrupt-<timestamp>
// so corrupted data is preserved for manual forensics and never silently deleted.
func quarantineSQLiteFiles(dbPath string) (string, error) {
	return moveAsideSQLiteFiles(dbPath, "corrupt")
}

// moveAsideSQLiteFiles renames dbPath (plus any -wal/-shm/-journal sidecars) to <dbPath>.<reason>-<timestamp>.
func moveAsideSQLiteFiles(dbPath, reason string) (string, error) {
	ts := time.Now().UTC().Format("20060102_150405")
	qBase := fmt.Sprintf("%s.%s-%s", dbPath, reason, ts)
	type movedFile struct{ src, dst string }
	var moved []movedFile
	rollback := func() error {
		var rbErrs []error
		for i := len(moved) - 1; i >= 0; i-- {
			if rerr := quarantineRename(moved[i].dst, moved[i].src); rerr != nil {
				rbErrs = append(rbErrs, fmt.Errorf("restore %s: %w", filepath.Base(moved[i].src), rerr))
			}
		}
		return errors.Join(rbErrs...)
	}
	// Move sidecars first (including rollback -journal) so a locked sidecar fails before touching the main file.
	for _, suf := range []string{"-wal", "-shm", "-journal", ""} {
		src := dbPath + suf
		dst := qBase + suf
		if _, err := os.Stat(src); err == nil {
			if err := quarantineRename(src, dst); err != nil {
				rbErr := rollback()
				if suf != "" {
					if rbErr != nil {
						return "", fmt.Errorf("quarantine sqlite sidecar %s: %w (rollback failed: %v)", filepath.Base(src), err, rbErr)
					}
					return "", fmt.Errorf("quarantine sqlite sidecar %s: %w", filepath.Base(src), err)
				}
				if rbErr != nil {
					return "", fmt.Errorf("quarantine sqlite db: %w (rollback failed: %v)", err, rbErr)
				}
				return "", err
			}
			moved = append(moved, movedFile{src: src, dst: dst})
		} else if !errors.Is(err, os.ErrNotExist) {
			rbErr := rollback()
			if suf != "" {
				if rbErr != nil {
					return "", fmt.Errorf("stat sqlite sidecar %s: %w (rollback failed: %v)", filepath.Base(src), err, rbErr)
				}
				return "", fmt.Errorf("stat sqlite sidecar %s: %w", filepath.Base(src), err)
			}
			if rbErr != nil {
				return "", fmt.Errorf("stat sqlite db: %w (rollback failed: %v)", err, rbErr)
			}
			return "", err
		}
	}
	if len(moved) == 0 {
		return "", nil // nothing existed to preserve (database file was missing)
	}
	if err := syncDirHook(filepath.Dir(dbPath)); err != nil {
		return "", fmt.Errorf("sync quarantine directory: %w", err)
	}
	return qBase, nil
}

// staleBackupGap is how much older than the newest backup file an automatic restore may be.
const staleBackupGap = 24 * time.Hour

// AllowOlderBackupEnv lets boot recovery restore a backup much older than the newest one in backups/.
const AllowOlderBackupEnv = "VIBARR_RESTORE_OLDER_BACKUP"

type backupVerifyOutcome int

const (
	backupVerifiedOK backupVerifyOutcome = iota
	backupVerifiedCorrupt
	backupVerifiedNewer
	backupVerifiedIOError
)

type verifiedBackup struct {
	path         string
	modTime      time.Time
	newest       time.Time
	skippedNewer int
	newerPath    string
	newerErr     error
	ioErr        error
}

// refuseStaleBackup stops boot recovery from silently replacing the database with a backup that is much
// older than newer backups that failed verification.
func refuseStaleBackup(best verifiedBackup, backupsDir string) error {
	if best.skippedNewer == 0 || best.newest.Sub(best.modTime) <= staleBackupGap {
		return nil
	}
	if strings.TrimSpace(os.Getenv(AllowOlderBackupEnv)) == "1" {
		slog.Warn("restoring an older backup because newer ones failed verification",
			"backup", filepath.Base(best.path), "backup_time", best.modTime.UTC().Format(time.RFC3339),
			"newer_backups_failed", best.skippedNewer)
		return nil
	}
	return fmt.Errorf("the newest %d backup(s) in %s failed verification and the newest good one, %s, is from %s "+
		"(%s older); nothing was changed. Copy a backup you trust over the database, or start once with %s=1 to restore %s",
		best.skippedNewer, backupsDir, filepath.Base(best.path), best.modTime.UTC().Format("2006-01-02 15:04 MST"),
		best.newest.Sub(best.modTime).Round(time.Hour), AllowOlderBackupEnv, filepath.Base(best.path))
}

// findNewestVerifiedBackup scans backupsDir newest-first for a readable .db snapshot
// whose PRAGMA integrity_check passes and that contains Vibarr's core users table.
func findNewestVerifiedBackup(backupsDir string) verifiedBackup {
	if strings.TrimSpace(backupsDir) == "" {
		return verifiedBackup{}
	}
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return verifiedBackup{}
		}
		return verifiedBackup{ioErr: fmt.Errorf("read backups directory %s: %w", backupsDir, err)}
	}
	type cand struct {
		path    string
		modTime time.Time
		size    int64
	}
	var cands []cand
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".db") {
			continue
		}
		fi, ierr := backupInfoHook(de)
		if ierr != nil {
			if errors.Is(ierr, os.ErrNotExist) {
				continue
			}
			// Fail closed on unexpected candidate metadata errors so a valid or newer backup
			// is never silently skipped into fresh initialization or an older downgrade.
			return verifiedBackup{ioErr: fmt.Errorf("stat backup %s: %w", name, ierr)}
		}
		if fi.Mode().IsRegular() && fi.Size() > 0 {
			cands = append(cands, cand{
				path:    filepath.Join(backupsDir, name),
				modTime: fi.ModTime(),
				size:    fi.Size(),
			})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].modTime.Equal(cands[j].modTime) {
			return cands[i].modTime.After(cands[j].modTime)
		}
		return cands[i].path > cands[j].path
	})
	for i, c := range cands {
		outcome, verr := verifyBackupSnapshot(c.path, c.size)
		switch outcome {
		case backupVerifiedOK:
			return verifiedBackup{path: c.path, modTime: c.modTime, newest: cands[0].modTime, skippedNewer: i}
		case backupVerifiedNewer:
			// A valid backup created by a newer Vibarr build must stop boot recovery rather than
			// silently initializing an empty database or downgrading to an older snapshot.
			slog.Warn("backup requires a newer Vibarr build during boot recovery", "backup", filepath.Base(c.path), "error", verr)
			return verifiedBackup{newerPath: c.path, newerErr: verr, newest: cands[0].modTime, skippedNewer: i}
		case backupVerifiedIOError:
			// Fail closed on transient I/O or verification timeout on a newer candidate instead of
			// silently skipping it to restore an older snapshot.
			slog.Warn("backup verification encountered I/O error during boot recovery", "backup", filepath.Base(c.path), "error", verr)
			return verifiedBackup{ioErr: fmt.Errorf("%s: %w", filepath.Base(c.path), verr), newest: cands[0].modTime, skippedNewer: i}
		default:
			slog.Warn("backup failed verification during boot recovery", "backup", filepath.Base(c.path))
		}
	}
	return verifiedBackup{}
}

// verifyBackupSnapshot runs a full integrity check; the time limit grows with the file so a large
// backup on a slow disk is not skipped in favour of an older, smaller one.
func verifyBackupSnapshot(path string, size int64) (backupVerifyOutcome, error) {
	// Confirm the file can actually be opened before handing it to SQLite so permission/I/O errors
	// are distinguished from corrupt SQLite contents.
	if f, err := os.Open(path); err != nil {
		return backupVerifiedIOError, err
	} else {
		_ = f.Close()
	}
	limit := 30*time.Second + time.Duration(size/(1<<20))*2*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	conn, err := sql.Open("sqlite", SQLiteFileURI(path, true))
	if err != nil {
		return backupVerifiedIOError, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil {
		if looksCorruptDB(err) {
			return backupVerifiedCorrupt, err
		}
		return backupVerifiedIOError, err
	}
	if check != "ok" {
		return backupVerifiedCorrupt, fmt.Errorf("integrity_check: %s", check)
	}
	// Check future schema compatibility BEFORE probing current-schema table names so a valid
	// future Vibarr schema that renames tables is never misclassified as corrupt.
	if err := checkMainSchemaCompatible(ctx, conn); err != nil {
		if errors.Is(err, ErrDatabaseNewer) {
			return backupVerifiedNewer, err
		}
		if looksCorruptDB(err) {
			return backupVerifiedCorrupt, err
		}
		return backupVerifiedIOError, err
	}
	var tbl string
	if verifyUsersQueryHook != nil {
		tbl, err = verifyUsersQueryHook(ctx, conn)
	} else {
		err = conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name='users'").Scan(&tbl)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return backupVerifiedCorrupt, errors.New("missing users table")
		}
		if looksCorruptDB(err) {
			return backupVerifiedCorrupt, err
		}
		return backupVerifiedIOError, fmt.Errorf("probe users table: %w", err)
	}
	if tbl != "users" {
		return backupVerifiedCorrupt, fmt.Errorf("unexpected users table probe result %q", tbl)
	}
	return backupVerifiedOK, nil
}

func copyFileSynced(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func syncFilePath(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := f.Sync()
	cerr := f.Close()
	if serr != nil {
		return serr
	}
	return cerr
}
