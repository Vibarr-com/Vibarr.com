package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MainSchemaVersion is stamped into the main database (PRAGMA user_version) after its schema and
// migrations have been applied. A new numbered migration does not need a raise: the schema_migrations
// ledger decides both the safety copy before an upgrade and whether an older build may open the database.
const MainSchemaVersion = 16

// ActivitySchemaVersion is stamped into activity.db (PRAGMA user_version) after its schema and
// migrations have been applied, preventing an older build from opening a newer activity database.
const ActivitySchemaVersion = 1

// CacheSchemaVersion is stamped into cache.db (PRAGMA user_version) for rebuildable external caches.
const CacheSchemaVersion = 2

// preUpgradeBackupLabel names the snapshots taken before a schema upgrade (vibarr_preupgrade_*.db).
const preUpgradeBackupLabel = "preupgrade"

// preUpgradeBackupsKept is how many pre-upgrade snapshots stay in the backups folder.
const preUpgradeBackupsKept = 5

// KeptManualBackups and KeptPreRestoreBackups are how many snapshots of each on-demand kind stay in
// the backups folder; scheduled ones follow their schedule's keep_last.
const (
	KeptManualBackups     = 10
	KeptPreRestoreBackups = 5
)

var keptBackupsByLabel = map[string]int{
	"manual":      KeptManualBackups,
	"mcp":         KeptManualBackups,
	"pre_restore": KeptPreRestoreBackups,
}

// ErrDatabaseNewer is returned when the main database was last written by a build with a higher
// MainSchemaVersion. The database is left exactly as it was.
var ErrDatabaseNewer = errors.New("database was written by a newer Vibarr")

func newerDatabaseError(found int) error {
	return fmt.Errorf("%w (schema version %d, this build supports up to %d): install the newer Vibarr again, or restore a backup made by this version; nothing was changed",
		ErrDatabaseNewer, found, MainSchemaVersion)
}

func newerMainMigrationError(found, supported int) error {
	return fmt.Errorf("%w (database migration %d, this build supports up to %d): install the newer Vibarr again, or restore a backup made by this version; nothing was changed",
		ErrDatabaseNewer, found, supported)
}

func newerActivityDatabaseError(found int) error {
	return fmt.Errorf("%w (activity schema version %d, this build supports up to %d): install the newer Vibarr again; nothing was changed",
		ErrDatabaseNewer, found, ActivitySchemaVersion)
}

func newerCacheDatabaseError(found int) error {
	return fmt.Errorf("%w (cache schema version %d, this build supports up to %d): rebuild cache.db",
		ErrDatabaseNewer, found, CacheSchemaVersion)
}

func prepareCacheUpgrade(ctx context.Context, conn *sql.DB) error {
	stored, err := readUserVersion(ctx, conn)
	if err != nil {
		return err
	}
	if stored > CacheSchemaVersion {
		return newerCacheDatabaseError(stored)
	}
	return checkDBLedgerCompatible(ctx, conn, "cache")
}

func stampCacheSchemaVersion(ctx context.Context, exec sqlExecer) error {
	stored, err := readUserVersion(ctx, exec)
	if err != nil {
		return err
	}
	if stored == CacheSchemaVersion {
		return nil
	}
	if _, err := exec.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", CacheSchemaVersion)); err != nil {
		return fmt.Errorf("stamp cache schema version: %w", err)
	}
	return nil
}

func prepareActivityUpgrade(ctx context.Context, conn *sql.DB) error {
	stored, err := readUserVersion(ctx, conn)
	if err != nil {
		return err
	}
	if stored > ActivitySchemaVersion {
		return newerActivityDatabaseError(stored)
	}
	return checkDBLedgerCompatible(ctx, conn, "activity")
}

func stampActivitySchemaVersion(ctx context.Context, exec sqlExecer) error {
	stored, err := readUserVersion(ctx, exec)
	if err != nil {
		return err
	}
	if stored == ActivitySchemaVersion {
		return nil
	}
	if _, err := exec.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", ActivitySchemaVersion)); err != nil {
		return fmt.Errorf("stamp activity schema version: %w", err)
	}
	return nil
}

func readUserVersion(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int, error) {
	var v int
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return v, nil
}

// prepareMainUpgrade runs on the main database before any schema statement. It refuses a database from
// a newer build, and when an existing database is about to be migrated it first writes a verified
// snapshot into backupsDir (skipped when backupsDir is empty).
func prepareMainUpgrade(ctx context.Context, conn *sql.DB, mainPath, backupsDir string) error {
	if err := checkMainSchemaCompatible(ctx, conn); err != nil {
		return err
	}
	stored, err := readUserVersion(ctx, conn)
	if err != nil {
		return err
	}
	if strings.TrimSpace(backupsDir) == "" {
		return nil
	}
	pending, err := pendingMainMigrations(ctx, conn)
	if err != nil {
		return err
	}
	if stored == MainSchemaVersion && pending == 0 {
		return nil
	}
	var tables int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
		return err
	}
	if tables == 0 {
		return nil
	}
	fromMig := currentMainMigrationVersion(ctx, conn)
	if reused := findReusablePreUpgradeSnapshot(backupsDir, mainPath, fromMig); reused != "" {
		slog.Info("reusing verified pre-upgrade safety copy", "backup", filepath.Base(reused), "from_migration", fromMig)
		return nil
	}
	slog.Info("upgrading the database: saving a safety copy first; on a large database this can take a few minutes before the web page answers",
		"from_schema", stored, "to_schema", MainSchemaVersion, "pending_migrations", pending)
	started := time.Now()
	snapshotter := &Manager{Main: conn}
	name, _, err := snapshotter.createVerifiedBackup(ctx, backupsDir, preUpgradeBackupLabel, fmt.Sprintf("m%04d", fromMig))
	if err != nil {
		// A snapshot that fails because the database itself is damaged must reach boot recovery as
		// corruption, not as a backup problem.
		var check string
		if qErr := conn.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); qErr != nil {
			return fmt.Errorf("quick_check: %w", qErr)
		} else if !strings.EqualFold(strings.TrimSpace(check), "ok") {
			return fmt.Errorf("database disk image is malformed: quick_check=%s", check)
		}
		return fmt.Errorf("%w: upgrading the database (%d pending migrations) was not started (free some disk space in %s and start again): %w",
			errPreUpgradeSnapshotFailed, pending, backupsDir, err)
	}
	slog.Info("safety copy saved; applying the database upgrade", "backup", name, "took", time.Since(started).Round(time.Millisecond))
	prunePreUpgradeBackups(backupsDir)
	return nil
}

// findReusablePreUpgradeSnapshot returns an existing verified pre-upgrade snapshot for fromMig
// whose modification time is at or after the latest modification time of mainPath and its WAL.
func findReusablePreUpgradeSnapshot(backupsDir, mainPath string, fromMig int) string {
	if strings.TrimSpace(backupsDir) == "" || strings.TrimSpace(mainPath) == "" {
		return ""
	}
	var dbMod time.Time
	for _, p := range []string{mainPath, mainPath + "-wal"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			if fi.ModTime().After(dbMod) {
				dbMod = fi.ModTime()
			}
		}
	}
	if dbMod.IsZero() {
		return ""
	}
	pattern := filepath.Join(backupsDir, fmt.Sprintf("vibarr_%s_*_m%04d_*.db", preUpgradeBackupLabel, fromMig))
	matches, _ := filepath.Glob(pattern)
	if len(matches) == 0 {
		return ""
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, p := range matches {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
			continue
		}
		if fi.ModTime().Before(dbMod) {
			continue
		}
		if outcome, _ := verifyBackupSnapshot(p, fi.Size()); outcome == backupVerifiedOK {
			return p
		}
	}
	return ""
}

// pendingMainMigrations counts the embedded main migrations the database has not recorded yet.
func pendingMainMigrations(ctx context.Context, conn *sql.DB) (int, error) {
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		return 0, err
	}
	pending := 0
	for _, mig := range migs {
		var applied int
		err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", mig.Version).Scan(&applied)
		if isMissingSchemaErr(err) {
			return len(migs), nil
		}
		if err != nil {
			return 0, fmt.Errorf("read schema_migrations: %w", err)
		}
		if applied == 0 {
			pending++
		}
	}
	return pending, nil
}

// stampMainSchemaVersion records MainSchemaVersion once the schema and migrations are in place.
// Refuses to stamp backwards over a database written by a newer Vibarr build.
func stampMainSchemaVersion(ctx context.Context, exec sqlExecer) error {
	stored, err := readUserVersion(ctx, exec)
	if err != nil {
		return err
	}
	if stored > MainSchemaVersion {
		return newerDatabaseError(stored)
	}
	if stored == MainSchemaVersion {
		return nil
	}
	if _, err := exec.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion)); err != nil {
		return fmt.Errorf("stamp schema version: %w", err)
	}
	return nil
}

// currentMainMigrationVersion returns the highest migration version recorded in schema_migrations,
// or 0 when the ledger does not exist yet.
func currentMainMigrationVersion(ctx context.Context, conn *sql.DB) int {
	var v int
	if err := conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&v); err != nil {
		return 0
	}
	return v
}

// preUpgradeMigrationTag extracts the migration level tag (e.g. "m0029") from a pre-upgrade
// snapshot filename when present.
func preUpgradeMigrationTag(name string) string {
	base := strings.TrimSuffix(name, ".db")
	for _, part := range strings.Split(base, "_") {
		if len(part) >= 2 && part[0] == 'm' {
			allDigits := true
			for i := 1; i < len(part); i++ {
				if part[i] < '0' || part[i] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return part
			}
		}
	}
	return ""
}

// prunePreUpgradeBackups keeps up to preUpgradeBackupsKept snapshots, prioritizing the newest
// snapshot for each distinct migration level so multi-version downgrades remain covered.
func prunePreUpgradeBackups(backupsDir string) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return
	}
	prefix := "vibarr_" + preUpgradeBackupLabel + "_"
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".db") {
			names = append(names, name)
		}
	}
	if len(names) <= preUpgradeBackupsKept {
		return
	}
	// Names embed a UTC timestamp, so reverse lexical order is newest-first.
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	keep := make(map[string]bool, preUpgradeBackupsKept)
	seenLevel := make(map[string]bool, preUpgradeBackupsKept)
	for _, name := range names {
		if len(keep) >= preUpgradeBackupsKept {
			break
		}
		if tag := preUpgradeMigrationTag(name); tag != "" && !seenLevel[tag] {
			seenLevel[tag] = true
			keep[name] = true
		}
	}
	for _, name := range names {
		if len(keep) >= preUpgradeBackupsKept {
			break
		}
		if !keep[name] {
			keep[name] = true
		}
	}
	for _, name := range names {
		if !keep[name] {
			_ = os.Remove(filepath.Join(backupsDir, name))
		}
	}
}

// pruneLabeledBackups keeps the newest keep snapshots named vibarr_<label>_*.db and never removes keepName.
func pruneLabeledBackups(backupsDir, label string, keep int, keepName string) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && name != keepName && strings.HasPrefix(name, "vibarr_"+label+"_") && strings.HasSuffix(name, ".db") {
			names = append(names, name)
		}
	}
	if keepName != "" {
		keep--
	}
	// Names embed a UTC timestamp, so lexical order is chronological.
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for i, name := range names {
		if i >= keep {
			_ = os.Remove(filepath.Join(backupsDir, name))
		}
	}
}

// backupSchemaVersion reads the schema version stamped in a snapshot file without modifying it, and
// refuses a snapshot this build cannot open.
func backupSchemaVersion(ctx context.Context, path string) (int, error) {
	src, err := sql.Open("sqlite", SQLiteFileURI(path, true))
	if err != nil {
		return 0, err
	}
	defer src.Close()
	src.SetMaxOpenConns(1)
	if err := checkMainSchemaCompatible(ctx, src); err != nil {
		return 0, err
	}
	return readUserVersion(ctx, src)
}

// downgradeHint names the newest pre-upgrade snapshot this build can open, so someone who went back to
// an older version knows which file to put back. It returns "" when there is none.
func downgradeHint(mainPath, backupsDir string) string {
	if strings.TrimSpace(backupsDir) == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(backupsDir, "vibarr_"+preUpgradeBackupLabel+"_*.db"))
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, p := range matches {
		conn, err := sql.Open("sqlite", SQLiteFileURI(p, true))
		if err != nil {
			continue
		}
		cerr := checkMainSchemaCompatible(context.Background(), conn)
		_ = conn.Close()
		if cerr != nil {
			continue
		}
		dir := filepath.Dir(mainPath)
		return fmt.Sprintf(". The newest copy this version can open, saved before an upgrade, is %s. To use it: stop Vibarr, move "+
			"vibarr.db, vibarr.db-wal and vibarr.db-shm out of %s, copy that file in as vibarr.db and start again (or start once with "+
			"%s=1 to roll back automatically). Changes made after that upgrade are not in that copy", p, dir, RollbackToCompatibleSnapshotEnv)
	}
	return ""
}
