package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestStagedRestoreOfPre0030SnapshotWithLibraryRoots(t *testing.T) {
	ctx := context.Background()
	snapPath := filepath.Join(t.TempDir(), "pre0030.db")

	conn, err := sql.Open("sqlite", SQLiteFileURI(snapPath, false)+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)

	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithFKPaused(ctx, conn, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
			return err
		}
		for _, mig := range migs {
			if mig.Version > 29 {
				break
			}
			if _, err := tx.ExecContext(ctx, mig.SQL); err != nil {
				return fmt.Errorf("apply %04d: %w", mig.Version, err)
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-12-29T00:00:00Z', '0.0.230')",
				mig.Version, mig.Name, mig.Checksum,
			); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		_ = conn.Close()
		t.Fatalf("build schema-29 snapshot: %v", err)
	}

	const rootID = "0123456789abcdef0123456789abcdef"
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-29T00:00:00Z')"); err != nil {
		_ = conn.Close()
		t.Fatalf("insert user: %v", err)
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO library_roots (id, label, path, media_kind, is_main, revision, created_at, updated_at, mount_dev_id) VALUES (?, 'Main', '/media', 'any', 1, 1, '2026-12-29T00:00:00Z', '2026-12-29T00:00:00Z', '')",
		rootID); err != nil {
		_ = conn.Close()
		t.Fatalf("insert library_roots: %v", err)
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO library_root_config (singleton, default_movie_root_id, default_tv_root_id, revision) VALUES (1, ?, ?, 1)",
		rootID, rootID); err != nil {
		_ = conn.Close()
		t.Fatalf("insert library_root_config: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	// PrepareStagedRestoreSnapshot must pause FKs cleanly across 0030's library_roots rebuild.
	if err := PrepareStagedRestoreSnapshot(ctx, snapPath); err != nil {
		t.Fatalf("PrepareStagedRestoreSnapshot(pre-0030): %v", err)
	}

	after, err := sql.Open("sqlite", SQLiteFileURI(snapPath, false)+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	after.SetMaxOpenConns(1)

	var maxVer int
	if err := after.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&maxVer); err != nil {
		t.Fatal(err)
	}
	if maxVer < 30 {
		t.Fatalf("max migration version = %d, want >= 30", maxVer)
	}

	var keptLabel, keptPath string
	if err := after.QueryRowContext(ctx, "SELECT label, path FROM library_roots WHERE id = ?", rootID).Scan(&keptLabel, &keptPath); err != nil {
		t.Fatalf("existing library_roots row lost: %v", err)
	}
	if keptLabel != "Main" || keptPath != "/media" {
		t.Fatalf("library_roots row = (%q, %q), want (Main, /media)", keptLabel, keptPath)
	}

	const photosID = "fedcba9876543210fedcba9876543210"
	if _, err := after.ExecContext(ctx,
		"INSERT INTO library_roots (id, label, path, media_kind, is_main, revision, created_at, updated_at, mount_dev_id) VALUES (?, 'Photos', '/photos', 'photos', 0, 1, '2026-12-30T00:00:00Z', '2026-12-30T00:00:00Z', '')",
		photosID); err != nil {
		t.Fatalf("insert media_kind='photos' failed after migration 30: %v", err)
	}

	fkRows, err := after.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("PRAGMA foreign_key_check reported violations after migration 30")
	}
}

var (
	reSQLBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reSQLLineComment  = regexp.MustCompile(`(?m)--[^\n]*`)
	futureLintRules   = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"SELECT *", regexp.MustCompile(`(?i)\bSELECT\s+\*`)},
		{"CHECK (... IN (", regexp.MustCompile(`(?i)\bCHECK\s*\([^)]*\bIN\s*\(`)},
		{"DROP COLUMN", regexp.MustCompile(`(?i)\bDROP\s+COLUMN\b`)},
		{"RENAME COLUMN", regexp.MustCompile(`(?i)\bRENAME\s+COLUMN\b`)},
		{"PRAGMA", regexp.MustCompile(`(?i)\bPRAGMA\b`)},
	}
)

func lintFutureMigrationSQL(sqlText string) []string {
	stripped := reSQLBlockComment.ReplaceAllString(sqlText, " ")
	stripped = reSQLLineComment.ReplaceAllString(stripped, " ")
	var hits []string
	for _, rule := range futureLintRules {
		if rule.re.MatchString(stripped) {
			hits = append(hits, rule.name)
		}
	}
	return hits
}

func TestMigrationLintFuture(t *testing.T) {
	// Self-check that each forbidden construct is caught.
	badSamples := map[string]string{
		"SELECT *":        "INSERT INTO t_new SELECT * FROM t;",
		"CHECK (... IN (": "CREATE TABLE t (kind TEXT CHECK (kind IN ('a','b')));",
		"DROP COLUMN":     "ALTER TABLE t DROP COLUMN old_col;",
		"RENAME COLUMN":   "ALTER TABLE t RENAME COLUMN a TO b;",
		"PRAGMA":          "PRAGMA foreign_keys = OFF;",
	}
	for want, sample := range badSamples {
		hits := lintFutureMigrationSQL(sample)
		found := false
		for _, h := range hits {
			if h == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("linter failed to detect %q in %q (got %v)", want, sample, hits)
		}
	}

	for _, kind := range []string{"main", "activity", "cache"} {
		migs, err := loadEmbeddedMigrations(kind)
		if err != nil {
			t.Fatalf("load %s migrations: %v", kind, err)
		}
		for _, mig := range migs {
			if mig.Version <= 30 {
				continue
			}
			if hits := lintFutureMigrationSQL(mig.SQL); len(hits) > 0 {
				t.Errorf("%s migration %04d (%s) violates future-compatibility lint rules: %s",
					kind, mig.Version, mig.Name, strings.Join(hits, ", "))
			}
		}
	}
}

func TestDowngradeLeavesFilesByteIdentical(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	compatSnap := filepath.Join(backupsDir, "vibarr_preupgrade_20261230_100000_m0030_aaaaaaaa.db")
	rawCompat, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(compatSnap, rawCompat, 0o600); err != nil {
		t.Fatal(err)
	}

	// Stamp main DB as newer and checkpoint WAL.
	conn, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+5)); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	if _, err := conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	_ = conn.Close()

	before, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}

	got, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err == nil {
		_ = got.Close()
		t.Fatal("expected ErrDatabaseNewer on newer main DB")
	}
	if !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("got %v, want ErrDatabaseNewer", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, filepath.Base(compatSnap)) {
		t.Fatalf("error missing compatible snapshot name: %s", msg)
	}
	if !strings.Contains(msg, RollbackToCompatibleSnapshotEnv) {
		t.Fatalf("error missing rollback env hint: %s", msg)
	}

	after, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("vibarr.db was modified when refusing a newer schema version")
	}
	if m, _ := filepath.Glob(mainPath + ".newer-*"); len(m) != 0 {
		t.Fatalf("unexpected .newer-* file created without opt-in: %v", m)
	}
	if m, _ := filepath.Glob(mainPath + ".corrupt-*"); len(m) != 0 {
		t.Fatalf("unexpected .corrupt-* file created on downgrade: %v", m)
	}
}

func TestRunWithFKPausedRollsBackNewViolations(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	const rootID = "11111111111111111111111111111111"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO library_roots (id, label, path, media_kind, is_main, revision, created_at, updated_at, mount_dev_id) VALUES (?, 'Main', '/media', 'any', 1, 1, '2026-12-30T00:00:00Z', '2026-12-30T00:00:00Z', '')",
			rootID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO library_root_config (singleton, default_movie_root_id, default_tv_root_id, revision) VALUES (1, ?, ?, 1)",
			rootID, rootID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err = runWithFKPaused(ctx, dbm.Main, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM library_roots WHERE id = ?", rootID)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "foreign key check failed") {
		t.Fatalf("runWithFKPaused = %v, want foreign key check failure", err)
	}

	// Row must still exist (rolled back) and foreign_keys must be re-enabled.
	var count int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_roots WHERE id = ?", rootID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("library_roots count = %d (err=%v), want 1 after rollback", count, err)
	}
	var fkEnabled int
	if err := dbm.Main.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d (err=%v), want 1", fkEnabled, err)
	}
}

func TestOptInDowngradeRollbackToCompatibleSnapshot(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 1, 'Before Upgrade', 2026, '2026-12-30T00:00:00Z', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	snapName, _, err := dbm.createVerifiedBackup(context.Background(), backupsDir, preUpgradeBackupLabel, "m0030")
	if err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	// Add a post-upgrade title and bump both main and activity DBs to newer versions.
	if _, err := dbm.Main.Exec("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 2, 'After Upgrade', 2026, '2026-12-30T01:00:00Z', '2026-12-30T01:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec(fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+2)); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if _, err := dbm.Activity.Exec(fmt.Sprintf("PRAGMA user_version = %d", ActivitySchemaVersion+2)); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	newerBytes, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(RollbackToCompatibleSnapshotEnv, "1")
	rolledBack, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("OpenWithRecovery with %s=1 failed: %v", RollbackToCompatibleSnapshotEnv, err)
	}
	defer rolledBack.Close()

	if !rep.MainRecovered || rep.MainRestoredFrom != snapName {
		t.Fatalf("unexpected recovery report: %+v (want MainRestoredFrom=%s)", rep, snapName)
	}
	if !strings.Contains(filepath.Base(rep.MainQuarantine), "vibarr.db.newer-") {
		t.Fatalf("expected newer DB moved aside as vibarr.db.newer-<ts>, got %q", rep.MainQuarantine)
	}
	savedNewer, err := os.ReadFile(rep.MainQuarantine)
	if err != nil || !bytes.Equal(newerBytes, savedNewer) {
		t.Fatalf("moved-aside newer DB mismatch (err=%v)", err)
	}
	if !rep.ActivityRecovered {
		t.Fatalf("expected newer activity.db to be quarantined and recreated, got %+v", rep)
	}

	var count int
	if err := rolledBack.Main.QueryRow("SELECT COUNT(*) FROM titles").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("titles count after rollback = %d, want 1", count)
	}
}

func TestSchemaCompatAdditiveDowngrade(t *testing.T) {
	ctx := context.Background()
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatal(err)
	}
	maxKnown := migs[len(migs)-1].Version

	t.Run("additive_main_opens_and_preserves_ledger", func(t *testing.T) {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "vibarr.db")
		actPath := filepath.Join(dir, "activity.db")
		backupsDir := filepath.Join(dir, "backups")

		dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, 'future_additive', 'deadbeef', '2026-12-30T00:00:00Z', '9.9.9')",
			maxKnown+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('min_reader', ?), ('last_writer', ?)",
			maxKnown, maxKnown+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if err := dbm.Close(); err != nil {
			t.Fatal(err)
		}

		reopened, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatalf("expected additive newer migration to open cleanly, got: %v", err)
		}
		defer reopened.Close()
		if rep.MainRecovered {
			t.Fatalf("additive downgrade should not trigger recovery: %+v", rep)
		}

		var futureName string
		if err := reopened.Main.QueryRowContext(ctx, "SELECT name FROM schema_migrations WHERE version = ?", maxKnown+1).Scan(&futureName); err != nil || futureName != "future_additive" {
			t.Fatalf("future ledger row = (%q, %v), want (future_additive, nil)", futureName, err)
		}
		var minReader, lastWriter int
		if err := reopened.Main.QueryRowContext(ctx, "SELECT value FROM schema_compat WHERE key = 'min_reader'").Scan(&minReader); err != nil || minReader != maxKnown {
			t.Fatalf("min_reader = (%d, %v), want (%d, nil)", minReader, err, maxKnown)
		}
		if err := reopened.Main.QueryRowContext(ctx, "SELECT value FROM schema_compat WHERE key = 'last_writer'").Scan(&lastWriter); err != nil || lastWriter != maxKnown {
			t.Fatalf("last_writer = (%d, %v), want (%d, nil)", lastWriter, err, maxKnown)
		}
	})

	t.Run("breaking_min_reader_refused", func(t *testing.T) {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "vibarr.db")
		actPath := filepath.Join(dir, "activity.db")
		backupsDir := filepath.Join(dir, "backups")

		dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, 'future_breaking', 'deadbeef', '2026-12-30T00:00:00Z', '9.9.9')",
			maxKnown+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('min_reader', ?)",
			maxKnown+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if err := dbm.Close(); err != nil {
			t.Fatal(err)
		}

		got, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err == nil {
			_ = got.Close()
			t.Fatal("expected ErrDatabaseNewer when min_reader > maxKnown")
		}
		if !errors.Is(err, ErrDatabaseNewer) {
			t.Fatalf("got %v, want ErrDatabaseNewer", err)
		}
	})

	t.Run("missing_min_reader_fails_closed", func(t *testing.T) {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "vibarr.db")
		actPath := filepath.Join(dir, "activity.db")
		backupsDir := filepath.Join(dir, "backups")

		dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, 'future_unknown', 'deadbeef', '2026-12-30T00:00:00Z', '9.9.9')",
			maxKnown+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Main.ExecContext(ctx, "DELETE FROM schema_compat WHERE key = 'min_reader'"); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if err := dbm.Close(); err != nil {
			t.Fatal(err)
		}

		got, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err == nil {
			_ = got.Close()
			t.Fatal("expected ErrDatabaseNewer when schema_compat.min_reader is missing")
		}
		if !errors.Is(err, ErrDatabaseNewer) {
			t.Fatalf("got %v, want ErrDatabaseNewer", err)
		}
	})

	t.Run("additive_activity_and_cache_open_cleanly", func(t *testing.T) {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "vibarr.db")
		actPath := filepath.Join(dir, "activity.db")
		backupsDir := filepath.Join(dir, "backups")

		actMigs, err := loadEmbeddedMigrations("activity")
		if err != nil {
			t.Fatal(err)
		}
		cacheMigs, err := loadEmbeddedMigrations("cache")
		if err != nil {
			t.Fatal(err)
		}
		actMax := actMigs[len(actMigs)-1].Version
		cacheMax := cacheMigs[len(cacheMigs)-1].Version

		dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dbm.Activity.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, 'future_act', 'deadbeef', '2026-12-30T00:00:00Z', '9.9.9')",
			actMax+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Activity.ExecContext(ctx,
			"INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('min_reader', ?)", actMax); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Cache.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, 'future_cache', 'deadbeef', '2026-12-30T00:00:00Z', '9.9.9')",
			cacheMax+1); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if _, err := dbm.Cache.ExecContext(ctx,
			"INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('min_reader', ?)", cacheMax); err != nil {
			_ = dbm.Close()
			t.Fatal(err)
		}
		if err := dbm.Close(); err != nil {
			t.Fatal(err)
		}

		reopened, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
		if err != nil {
			t.Fatalf("expected additive activity/cache to open cleanly: %v", err)
		}
		defer reopened.Close()
		if rep.ActivityRecovered || rep.CacheRecovered {
			t.Fatalf("additive activity/cache should not be quarantined: %+v", rep)
		}
	})
}

var additiveLintForbidden = []struct {
	name string
	re   *regexp.Regexp
}{
	{"DROP TABLE", regexp.MustCompile(`(?i)\bDROP\s+TABLE\b`)},
	{"DROP INDEX", regexp.MustCompile(`(?i)\bDROP\s+INDEX\b`)},
	{"DROP TRIGGER", regexp.MustCompile(`(?i)\bDROP\s+TRIGGER\b`)},
	{"DROP COLUMN", regexp.MustCompile(`(?i)\bDROP\s+COLUMN\b`)},
	{"RENAME COLUMN", regexp.MustCompile(`(?i)\bRENAME\s+COLUMN\b`)},
	{"RENAME TO", regexp.MustCompile(`(?i)\bRENAME\s+TO\b`)},
	{"DELETE", regexp.MustCompile(`(?i)\bDELETE\s+FROM\b`)},
	{"UPDATE", regexp.MustCompile(`(?i)\bUPDATE\s+[a-zA-Z_"\[]`)},
	{"PRAGMA", regexp.MustCompile(`(?i)\bPRAGMA\b`)},
}

func lintAdditiveMinReaderSQL(sqlText string) []string {
	stripped := reSQLBlockComment.ReplaceAllString(sqlText, " ")
	stripped = reSQLLineComment.ReplaceAllString(stripped, " ")
	var hits []string
	for _, rule := range additiveLintForbidden {
		if rule.re.MatchString(stripped) {
			hits = append(hits, rule.name)
		}
	}
	return hits
}

func TestMinReaderAdditiveLint(t *testing.T) {
	if mr, err := parseMinReaderHeader("CREATE TABLE x (id INT);", 31); err != nil || mr != 31 {
		t.Fatalf("default parseMinReaderHeader = (%d, %v), want (31, nil)", mr, err)
	}
	if mr, err := parseMinReaderHeader("-- vibarr:min-reader 0030\nCREATE INDEX idx_x ON x(id);", 31); err != nil || mr != 30 {
		t.Fatalf("directive parseMinReaderHeader = (%d, %v), want (30, nil)", mr, err)
	}
	if _, err := parseMinReaderHeader("-- vibarr:min-reader 0099\nCREATE INDEX idx_x ON x(id);", 31); err == nil {
		t.Fatal("expected error when min-reader > migration version")
	}

	if hits := lintAdditiveMinReaderSQL("CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY); ALTER TABLE t ADD COLUMN c TEXT NOT NULL DEFAULT '';"); len(hits) != 0 {
		t.Fatalf("additive SQL unexpectedly flagged: %v", hits)
	}
	for want, sample := range map[string]string{
		"DROP TABLE":  "DROP TABLE old_t;",
		"DROP COLUMN": "ALTER TABLE t DROP COLUMN c;",
		"RENAME TO":   "ALTER TABLE t RENAME TO t2;",
		"DELETE":      "DELETE FROM t WHERE id = 1;",
		"UPDATE":      "UPDATE t SET c = 'x';",
		"PRAGMA":      "PRAGMA foreign_keys = OFF;",
	} {
		hits := lintAdditiveMinReaderSQL(sample)
		found := false
		for _, h := range hits {
			if h == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("additive linter failed to detect %q in %q (got %v)", want, sample, hits)
		}
	}

	for _, kind := range []string{"main", "activity", "cache"} {
		migs, err := loadEmbeddedMigrations(kind)
		if err != nil {
			t.Fatalf("load %s migrations: %v", kind, err)
		}
		for _, mig := range migs {
			if mig.MinReader >= mig.Version {
				continue
			}
			if hits := lintAdditiveMinReaderSQL(mig.SQL); len(hits) > 0 {
				t.Errorf("%s migration %04d (%s) declares min-reader %04d < %04d but violates additive rules: %s",
					kind, mig.Version, mig.Name, mig.MinReader, mig.Version, strings.Join(hits, ", "))
			}
		}
	}
}

func TestOptInDowngradeRollbackOneShotGuard(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	snapName, _, err := dbm.createVerifiedBackup(context.Background(), backupsDir, preUpgradeBackupLabel, "m0030")
	if err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec(fmt.Sprintf("PRAGMA user_version = %d", MainSchemaVersion+2)); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Pre-create a vibarr.db.newer-* file simulating a previous rollback.
	if err := os.WriteFile(mainPath+".newer-20261230_000000", []byte("prev"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(RollbackToCompatibleSnapshotEnv, "1")
	if got, _, err := OpenWithRecovery(mainPath, actPath, backupsDir); err == nil {
		_ = got.Close()
		t.Fatal("expected VIBARR_ROLLBACK_TO_COMPATIBLE_SNAPSHOT=1 to refuse when .newer-* already exists")
	} else if !errors.Is(err, ErrDatabaseNewer) || !strings.Contains(err.Error(), snapName) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Passing the exact snapshot filename explicitly authorizes the rollback.
	t.Setenv(RollbackToCompatibleSnapshotEnv, snapName)
	rolledBack, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatalf("explicit snapshot rollback failed: %v", err)
	}
	defer rolledBack.Close()
	if !rep.MainRecovered || rep.MainRestoredFrom != snapName {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}
}

func TestFailedPublishRestoresQuarantinedMain(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	snapName, _, err := dbm.CreateVerifiedBackup(context.Background(), backupsDir, "auto")
	if err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	origBytes := []byte("corrupt-db-bytes")
	walBytes := []byte("corrupt-wal-bytes")
	shmBytes := []byte("corrupt-shm-bytes")
	if err := os.WriteFile(mainPath, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath+"-wal", walBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath+"-shm", shmBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	restoreHooks := SetRecoveryHooksForTest(nil, func(string) error {
		return errors.New("injected post-quarantine failure")
	}, nil)
	defer restoreHooks()

	best := verifiedBackup{path: filepath.Join(backupsDir, snapName), modTime: time.Now()}
	if got, err := restoreMainFromBackup(mainPath, best, backupsDir, &RecoveryReport{}); err == nil {
		_ = got.Close()
		t.Fatal("expected injected post-quarantine failure")
	}

	gotMain, err := os.ReadFile(mainPath)
	if err != nil || !bytes.Equal(gotMain, origBytes) {
		t.Fatalf("mainPath not restored after failed publish: err=%v bytes=%q", err, string(gotMain))
	}
	gotWal, err := os.ReadFile(mainPath + "-wal")
	if err != nil || !bytes.Equal(gotWal, walBytes) {
		t.Fatalf("mainPath-wal not restored after failed publish: err=%v bytes=%q", err, string(gotWal))
	}
	gotShm, err := os.ReadFile(mainPath + "-shm")
	if err != nil || !bytes.Equal(gotShm, shmBytes) {
		t.Fatalf("mainPath-shm not restored after failed publish: err=%v bytes=%q", err, string(gotShm))
	}
	if m, _ := filepath.Glob(mainPath + ".corrupt-*"); len(m) != 0 {
		t.Fatalf("quarantined files should have been moved back, found %v", m)
	}
}

func TestRunWithFKPausedWithoutRowidCountIncrease(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	if _, err := dbm.Main.ExecContext(ctx, `
		CREATE TABLE wr_parent (id TEXT PRIMARY KEY) WITHOUT ROWID;
		CREATE TABLE wr_child (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES wr_parent(id)) WITHOUT ROWID;
	`); err != nil {
		t.Fatal(err)
	}
	// Seed one pre-existing violation (rowid is NULL for WITHOUT ROWID tables).
	c, err := dbm.Main.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "INSERT INTO wr_child (id, parent_id) VALUES ('c1', 'missing1')"); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	_ = c.Close()

	// Adding a second violation to the same WITHOUT ROWID table/fkid must be caught by count increase.
	err = runWithFKPaused(ctx, dbm.Main, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO wr_child (id, parent_id) VALUES ('c2', 'missing2')")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "foreign key check failed") {
		t.Fatalf("expected foreign key check failure on WITHOUT ROWID count increase, got: %v", err)
	}
}

func TestPreUpgradeSnapshotReusedOnRestartLoop(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	dbm, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-12-30T00:00:00Z')"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	fromMig := currentMainMigrationVersion(context.Background(), dbm.Main)
	// Set user_version = 0 so next open enters prepareMainUpgrade, then save a matching pre-upgrade snapshot.
	if _, err := dbm.Main.Exec("PRAGMA user_version = 0"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	snapName, _, err := dbm.createVerifiedBackup(context.Background(), backupsDir, preUpgradeBackupLabel, fmt.Sprintf("m%04d", fromMig))
	if err != nil {
		_ = dbm.Close()
		t.Fatal(err)
	}
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}

	// Ensure snapshot mtime is >= vibarr.db mtime (dbm.Close may have touched vibarr.db).
	dbFi, err := os.Stat(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(backupsDir, snapName)
	future := dbFi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(snapPath, future, future); err != nil {
		t.Fatal(err)
	}

	reopened, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = reopened.Close()

	matches, _ := filepath.Glob(filepath.Join(backupsDir, "vibarr_preupgrade_*.db"))
	if len(matches) != 1 || filepath.Base(matches[0]) != snapName {
		t.Fatalf("expected existing pre-upgrade snapshot %s to be reused, got %v", snapName, matches)
	}
}
