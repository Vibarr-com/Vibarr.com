package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type VerifyCounts struct {
	Users  int `json:"users"`
	Owners int `json:"owners"`
	Titles int `json:"titles"`
}

type VerifyReport struct {
	OK       bool         `json:"ok"`
	Manifest Manifest     `json:"manifest"`
	PageSize int          `json:"page_size"`
	Tables   []string     `json:"tables"`
	Counts   VerifyCounts `json:"counts"`
	Warnings []string     `json:"warnings"`
	// SignInMode is the sign-in mode saved in the backup; SignInNote is set when it is not password sign-in.
	SignInMode string `json:"sign_in_mode"`
	SignInNote string `json:"sign_in_note,omitempty"`
}

type RestoreResult struct {
	Restored           bool   `json:"restored"`
	PreRestoreSnapshot string `json:"pre_restore_snapshot"`
	ReloginRequired    bool   `json:"relogin_required"`
	// SignInMode is the mode in force after the restore. SignInModeReset is true when the backup
	// asked for another mode and the server kept password sign-in; SignInNote then says so.
	SignInMode      string `json:"sign_in_mode"`
	SignInModeReset bool   `json:"sign_in_mode_reset"`
	SignInNote      string `json:"sign_in_note,omitempty"`
	// ManagedFilesRestored counts uploaded files (such as IPTV sources) put back from the archive.
	ManagedFilesRestored int          `json:"managed_files_restored"`
	Report               VerifyReport `json:"report"`
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// InspectSQLiteSnapshot opens a decrypted SQLite file read-only with trusted_schema=0 and
// verifies integrity_check, foreign_key_check, absence of triggers/views, core Vibarr tables,
// and at least one active owner account.
func InspectSQLiteSnapshot(ctx context.Context, dbPath string) (VerifyReport, error) {
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(dbPath, true))
	if err != nil {
		return VerifyReport{}, fmt.Errorf("%w: open sqlite: %v", ErrCorrupt, err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return VerifyReport{}, fmt.Errorf("%w: PRAGMA integrity_check=%q (%v)", ErrCorrupt, integrity, err)
	}

	// Ensure zero foreign key violations
	fkRows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return VerifyReport{}, fmt.Errorf("%w: foreign_key_check: %v", ErrCorrupt, err)
	}
	hasFKViolation := fkRows.Next()
	_ = fkRows.Close()
	if hasFKViolation {
		return VerifyReport{}, fmt.Errorf("%w: foreign_key_check found violations", ErrCorrupt)
	}

	// Inspect sqlite_schema: reject triggers, views, and virtual tables; collect regular tables.
	rows, err := conn.QueryContext(ctx, "SELECT type, name, COALESCE(sql, '') FROM sqlite_master WHERE type IN ('table','trigger','view')")
	if err != nil {
		return VerifyReport{}, fmt.Errorf("%w: inspect schema: %v", ErrCorrupt, err)
	}
	tables := []string{}
	tableSet := map[string]bool{}
	var untrusted []string
	for rows.Next() {
		var typ, name, sqlText string
		if err := rows.Scan(&typ, &name, &sqlText); err != nil {
			_ = rows.Close()
			return VerifyReport{}, fmt.Errorf("%w: scan schema: %v", ErrCorrupt, err)
		}
		if typ == "trigger" || typ == "view" {
			untrusted = append(untrusted, typ+":"+name)
			continue
		}
		if strings.Contains(strings.ToUpper(sqlText), "VIRTUAL TABLE") {
			untrusted = append(untrusted, "virtual_table:"+name)
			continue
		}
		if strings.HasPrefix(name, "sqlite_") {
			continue
		}
		tables = append(tables, name)
		tableSet[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return VerifyReport{}, fmt.Errorf("%w: iterate schema: %v", ErrCorrupt, err)
	}
	_ = rows.Close()
	if len(untrusted) > 0 {
		return VerifyReport{}, fmt.Errorf("%w: %s", ErrUntrustedSchema, strings.Join(untrusted, ", "))
	}
	sort.Strings(tables)

	required := []string{"users", "settings", "titles"}
	for _, req := range required {
		if !tableSet[req] {
			return VerifyReport{}, fmt.Errorf("%w: missing required table %q", ErrCorrupt, req)
		}
	}

	if err := db.CheckSnapshotCompatibility(ctx, conn); err != nil {
		return VerifyReport{}, err
	}

	var rep VerifyReport
	rep.OK = true
	rep.Tables = tables
	rep.Warnings = []string{}
	if !tableSet["schema_meta"] {
		rep.Warnings = append(rep.Warnings, "Legacy snapshot missing schema_meta table; schema will be upgraded on restore.")
	}

	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&rep.PageSize); err != nil {
		return VerifyReport{}, fmt.Errorf("%w: read page_size: %v", ErrCorrupt, err)
	}

	_ = conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&rep.Counts.Users)
	_ = conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles").Scan(&rep.Counts.Titles)

	// Support older snapshots that may not yet have the disabled column on users
	var hasDisabled bool
	colRows, err := conn.QueryContext(ctx, "PRAGMA table_info(users)")
	if err == nil {
		for colRows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt sql.NullString
			if colRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && name == "disabled" {
				hasDisabled = true
			}
		}
		_ = colRows.Close()
	}

	if hasDisabled {
		err = conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'owner' AND disabled = 0").Scan(&rep.Counts.Owners)
	} else {
		err = conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'owner'").Scan(&rep.Counts.Owners)
	}
	if err != nil {
		return VerifyReport{}, fmt.Errorf("%w: count owners: %v", ErrCorrupt, err)
	}
	if rep.Counts.Owners == 0 {
		return VerifyReport{}, ErrNoActiveOwner
	}

	rep.SignInMode = readSignInMode(ctx, conn)
	switch rep.SignInMode {
	case passwordSignIn:
	case "proxy_auth":
		rep.SignInNote = "This backup was saved with sign-in through a reverse proxy. A restore keeps that only when the backup lists specific trusted proxies; otherwise password sign-in stays on for safety. You can change it again under Settings after you sign in."
	default:
		rep.SignInNote = fmt.Sprintf("This backup was saved with sign-in mode %q. Unless this server already uses that mode, a restore keeps password sign-in on for safety. You can change it again under Settings after you sign in.", rep.SignInMode)
	}

	return rep, nil
}

const passwordSignIn = "login"

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readSignInMode returns the saved sign-in mode; a database without one uses password sign-in.
func readSignInMode(ctx context.Context, q rowQuerier) string {
	var raw, mode string
	if err := q.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'auth_mode'").Scan(&raw); err != nil {
		return passwordSignIn
	}
	if json.Unmarshal([]byte(raw), &mode) != nil || mode == "" {
		return passwordSignIn
	}
	return mode
}

// setPasswordSignIn turns password sign-in on in the staged database copy at dbPath.
func setPasswordSignIn(ctx context.Context, dbPath string) error {
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(dbPath, false)+"?_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)")
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.ExecContext(ctx,
		"UPDATE settings SET value_json = ?, updated_at = ? WHERE namespace = 'general' AND key = 'auth_mode'",
		`"`+passwordSignIn+`"`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return conn.Close()
}

// NormalizePageSize rewrites dbPath's SQLite page_size to targetPageSize via VACUUM when needed,
// because SQLite's online backup API cannot change the destination's page_size in WAL mode.
func NormalizePageSize(ctx context.Context, dbPath string, targetPageSize int) error {
	if targetPageSize < 512 || targetPageSize > 65536 || (targetPageSize&(targetPageSize-1)) != 0 {
		return fmt.Errorf("invalid target page_size %d", targetPageSize)
	}
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(dbPath, false)+"?_pragma=trusted_schema(0)")
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	var cur int
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&cur); err != nil {
		return err
	}
	if cur == targetPageSize {
		return nil
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode = DELETE"); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size = %d", targetPageSize)); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
		return err
	}
	return nil
}

// ExportToFile creates a fresh verified SQLite snapshot of dbm and encrypts it into a .vbrbak file in tmpDir.
// Caller is responsible for removing the returned outPath when done serving/copying it.
func ExportToFile(ctx context.Context, dbm *db.Manager, tmpDir, appVersion, pass string, kdf KDFParams) (string, Manifest, int64, error) {
	return ExportArchive(ctx, dbm, "", tmpDir, appVersion, pass, kdf)
}

// ExportArchive is ExportToFile that also carries the managed files under configDir (uploaded
// IPTV sources). An empty configDir exports the database only.
func ExportArchive(ctx context.Context, dbm *db.Manager, configDir, tmpDir, appVersion, pass string, kdf KDFParams) (string, Manifest, int64, error) {
	if err := ValidatePassphrase(pass); err != nil {
		return "", Manifest{}, 0, err
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", Manifest{}, 0, err
	}
	installationID, err := EnsureInstallationID(ctx, dbm)
	if err != nil {
		return "", Manifest{}, 0, fmt.Errorf("installation identity: %w", err)
	}

	snapName, snapSize, err := dbm.CreateVerifiedBackup(ctx, tmpDir, "export")
	if err != nil {
		return "", Manifest{}, 0, err
	}
	snapPath := filepath.Join(tmpDir, snapName)
	defer os.Remove(snapPath)

	if snapSize > MaxSnapshotBytes {
		return "", Manifest{}, 0, fmt.Errorf("%w (%d bytes; max %d bytes)", ErrArchiveTooLarge, snapSize, int64(MaxSnapshotBytes))
	}

	rep, err := InspectSQLiteSnapshot(ctx, snapPath)
	if err != nil {
		return "", Manifest{}, 0, fmt.Errorf("inspect export snapshot: %w", err)
	}
	files, err := collectManagedFiles(configDir)
	if err != nil {
		return "", Manifest{}, 0, err
	}

	manifest := Manifest{
		AppVersion:     appVersion,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		Source:         "vibarr",
		PageSize:       rep.PageSize,
		Tables:         rep.Tables,
		VaultKey:       dbm.ExportVaultKeyForBackup(),
		InstallationID: installationID,
	}

	outPath := filepath.Join(tmpDir, "export_"+randomHex(8)+".vbrbak")
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", Manifest{}, 0, err
	}
	if err := encryptArchive(outFile, snapPath, files, pass, kdf, &manifest); err != nil {
		_ = outFile.Close()
		_ = os.Remove(outPath)
		return "", Manifest{}, 0, err
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(outPath)
		return "", Manifest{}, 0, err
	}
	info, err := os.Stat(outPath)
	if err != nil {
		_ = os.Remove(outPath)
		return "", Manifest{}, 0, err
	}
	manifest.VaultKey = ""
	return outPath, manifest, info.Size(), nil
}

// VerifyArchive performs a dry-run decryption + SQLite integrity/schema check without touching the live DB.
func VerifyArchive(ctx context.Context, r io.Reader, tmpDir, pass string) (VerifyReport, error) {
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return VerifyReport{}, err
	}
	tmpDB := filepath.Join(tmpDir, "vfy_"+randomHex(8)+".db")
	defer func() {
		_ = os.Remove(tmpDB)
		_ = os.Remove(tmpDB + "-wal")
		_ = os.Remove(tmpDB + "-shm")
	}()

	manifest, err := DecryptToFile(r, pass, tmpDB)
	if err != nil {
		return VerifyReport{}, err
	}
	sourceVaultKey := manifest.VaultKey
	manifest.VaultKey = ""
	rep, err := InspectSQLiteSnapshot(ctx, tmpDB)
	if err != nil {
		return VerifyReport{}, err
	}
	unreadable, err := db.VerifySnapshotVaultReadable(ctx, tmpDB, sourceVaultKey)
	if err != nil {
		return VerifyReport{}, err
	}
	if unreadable > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d saved credentials in this backup could not be decrypted with the archive key.", unreadable))
	}
	rep.Manifest = manifest
	return rep, nil
}

// CleanStaleTempFiles removes orphaned crash-leftover files older than olderThan: everything inside
// backups/.tmp, plus unpublished "<name>.db.partial" snapshots (and their "-journal") left directly in
// backups/ when the process died while a backup was being written.
// olderThan <= 0 removes every such file (used at startup, when no backup operation can be in flight).
// Prepared restore copies are kept while a restore journal still points at them.
func CleanStaleTempFiles(backupsDir string, olderThan time.Duration) int {
	cutoff := time.Now().Add(-olderThan)
	keepRestore := restoreInProgress(backupsDir)
	removed := 0
	sweep := func(dir string, match func(name string) bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if !match(ent.Name()) {
				continue
			}
			fi, err := ent.Info()
			if err != nil || !(olderThan <= 0 || fi.ModTime().Before(cutoff)) {
				continue
			}
			p := filepath.Join(dir, ent.Name())
			switch {
			case fi.Mode().IsRegular():
				if os.Remove(p) == nil {
					removed++
				}
			case fi.IsDir() && isStagedFilesDirName(ent.Name()):
				if os.RemoveAll(p) == nil {
					removed++
				}
			}
		}
	}
	sweep(filepath.Join(backupsDir, ".tmp"), func(name string) bool {
		return !(keepRestore && strings.HasPrefix(name, "rst_"))
	})
	sweep(backupsDir, isPartialSnapshotName)
	return removed
}

// isStagedFilesDirName matches the folders Restore stages managed files in.
func isStagedFilesDirName(name string) bool {
	return strings.HasPrefix(name, "rst_") && strings.HasSuffix(name, ".db.files")
}

// isPartialSnapshotName matches the unpublished snapshot files db.CreateVerifiedBackup writes before its
// atomic rename: "<name>.db.partial" and SQLite's "<name>.db.partial-journal".
func isPartialSnapshotName(name string) bool {
	return strings.HasSuffix(name, ".db.partial") || strings.HasSuffix(name, ".db.partial-journal")
}

// RestoreOptions configures Restore.
type RestoreOptions struct {
	BackupsDir string
	// ConfigDir holds the restore journal and receives managed files; defaults to BackupsDir's parent.
	ConfigDir string
	// MainDBPath is the live database file; defaults to ConfigDir/vibarr.db.
	MainDBPath string
	Passphrase string
	// Exclusive is entered right before the live database is touched. It must stop every other
	// writer and return a release func; an error aborts the restore with nothing changed.
	Exclusive func(ctx context.Context) (release func(), err error)
	// AfterRestore runs after a successful swap, before Exclusive is released.
	AfterRestore func(ctx context.Context)
	// OnPostSwapFailure runs when restoration fails after the live database has already been
	// swapped (or rollback failed), allowing the server to keep writes locked until restart.
	OnPostSwapFailure func(err error)
}

// RestoreArchive decrypts, verifies, pauses background workers, snapshots pre-restore backup, and restores atomically.
func RestoreArchive(ctx context.Context, dbm *db.Manager, r io.Reader, backupsDir, pass string, onPause, onResume func()) (RestoreResult, error) {
	return Restore(ctx, dbm, r, RestoreOptions{
		BackupsDir: backupsDir,
		Passphrase: pass,
		Exclusive: func(context.Context) (func(), error) {
			if onPause != nil {
				onPause()
			}
			return func() {
				if onResume != nil {
					onResume()
				}
			}, nil
		},
	})
}

// Restore decrypts and verifies the archive, prepares a staged copy (credentials re-sealed for this
// server, schema migrated, sessions revoked), then enters exclusive maintenance, takes a safety
// snapshot, records a restore journal and swaps the live database. A failed swap is rolled back;
// an interrupted one is finished or rolled back by ReconcileInterruptedRestore on the next start.
func Restore(ctx context.Context, dbm *db.Manager, r io.Reader, opts RestoreOptions) (RestoreResult, error) {
	backupsDir := opts.BackupsDir
	configDir := opts.ConfigDir
	if configDir == "" {
		configDir = filepath.Dir(backupsDir)
	}
	mainDBPath := opts.MainDBPath
	if mainDBPath == "" {
		mainDBPath = filepath.Join(configDir, "vibarr.db")
	}
	if _, found, _ := readJournal(configDir); found {
		return RestoreResult{}, errors.New("an earlier restore was interrupted; restart Vibarr so it can finish or roll it back first")
	}

	CleanStaleTempFiles(backupsDir, time.Hour)
	tmpDir := filepath.Join(backupsDir, ".tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return RestoreResult{}, err
	}

	// Pre-decrypt free-space guard using the live database footprint so a multi-GB upload
	// cannot fill the config volume while live writers are still active.
	var liveDBBytes int64
	if st, serr := os.Stat(mainDBPath); serr == nil {
		liveDBBytes += st.Size()
	}
	if st, serr := os.Stat(mainDBPath + "-wal"); serr == nil {
		liveDBBytes += st.Size()
	}
	if freeGB, derr := freeSpaceGB(backupsDir); derr == nil && freeGB >= 0 {
		minHeadroom := float64(liveDBBytes*2 + (64 << 20))
		freeBytes := freeGB * (1024 * 1024 * 1024)
		if freeBytes < minHeadroom {
			return RestoreResult{}, fmt.Errorf("insufficient free disk space to stage restore safely (need at least %.1f MB free, have %.1f MB)", minHeadroom/(1024*1024), freeBytes/(1024*1024))
		}
	}

	tmpDB := filepath.Join(tmpDir, "rst_"+randomHex(8)+".db")
	stagedFiles := tmpDB + ".files"
	keepStaged := false
	defer func() {
		if !keepStaged {
			removeStaged(tmpDB, stagedFiles)
		}
	}()

	manifest, err := DecryptArchive(r, opts.Passphrase, tmpDB, stagedFiles)
	if err != nil {
		return RestoreResult{}, err
	}
	sourceVaultKey := manifest.VaultKey
	manifest.VaultKey = ""

	// Free disk pre-check using actual decrypted file size + live safety snapshot size
	// (do not trust untrusted archive manifest size alone).
	if st, serr := os.Stat(tmpDB); serr == nil {
		if freeGB, derr := freeSpaceGB(backupsDir); derr == nil && freeGB >= 0 {
			needBytes := float64(st.Size()*2 + liveDBBytes + (16 << 20))
			freeBytes := freeGB * (1024 * 1024 * 1024)
			if freeBytes < needBytes {
				return RestoreResult{}, fmt.Errorf("insufficient free disk space for safe restore (need %.1f MB, free %.1f MB)", needBytes/(1024*1024), freeBytes/(1024*1024))
			}
		}
	}

	rep, err := InspectSQLiteSnapshot(ctx, tmpDB)
	if err != nil {
		return RestoreResult{}, err
	}
	rep.Manifest = manifest
	skipped := 0
	for _, f := range manifest.ManagedFiles {
		if root, _, _ := splitManagedPath(f.Path); !managedRoots[root] {
			skipped++
		}
	}
	if skipped > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d files from a newer version were verified but not restored.", skipped))
	}

	// Re-seal the staged copy's credentials with this server's vault key before the live database
	// is touched, so an interrupted or failed restore can never leave secrets under a foreign key.
	unreadable, err := dbm.RekeySnapshotSecrets(ctx, tmpDB, sourceVaultKey)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("prepare saved credentials for this server: %w", err)
	}
	if unreadable > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d saved credentials in this backup could not be decrypted and must be entered again.", unreadable))
	}

	// Normalize page_size if it differs from the live WAL database
	livePageSize, err := dbm.MainPageSize(ctx)
	if err == nil && livePageSize > 0 && rep.PageSize != livePageSize {
		if err := NormalizePageSize(ctx, tmpDB, livePageSize); err != nil {
			return RestoreResult{}, fmt.Errorf("normalize page size (%d -> %d): %w", rep.PageSize, livePageSize, err)
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("Normalized SQLite page_size from %d to %d before restore.", rep.PageSize, livePageSize))
		rep.PageSize = livePageSize
	}

	// Run schema migrations and revoke sessions/invites on the staged copy BEFORE swapping live DB pages.
	if err := db.PrepareStagedRestoreSnapshot(ctx, tmpDB); err != nil {
		return RestoreResult{}, fmt.Errorf("prepare staged snapshot: %w", err)
	}

	// Once committed to the swap, a dropped browser tab must not abort it halfway.
	restoreCtx := context.WithoutCancel(ctx)
	if opts.Exclusive != nil {
		release, err := opts.Exclusive(ctx)
		if err != nil {
			return RestoreResult{}, err
		}
		defer release()
	}

	// Changed on the staged copy, so it also holds when the restore is finished at the next start.
	if (rep.SignInMode == "no_auth" || rep.SignInMode == "local_bypass") && rep.SignInMode != readSignInMode(restoreCtx, dbm.Main) {
		if err := setPasswordSignIn(restoreCtx, tmpDB); err != nil {
			return RestoreResult{}, fmt.Errorf("keep password sign-in on (restore aborted, nothing changed): %w", err)
		}
	}

	preSnap, _, err := dbm.CreateVerifiedBackup(restoreCtx, backupsDir, "pre_restore")
	if err != nil {
		return RestoreResult{}, fmt.Errorf("pre-restore safety snapshot failed (restore aborted): %w", err)
	}
	prePath := filepath.Join(backupsDir, preSnap)

	journal := restoreJournal{
		Phase:          phaseSwapping,
		MainDB:         relToConfig(configDir, mainDBPath),
		Staged:         relToConfig(configDir, tmpDB),
		StagedFiles:    relToConfig(configDir, stagedFiles),
		SafetySnapshot: relToConfig(configDir, prePath),
	}
	if err := writeJournal(configDir, journal); err != nil {
		// Never trust a stat check to decide whether the journal was published before an error:
		// always attempt a checked durable removal. Only confirmed absence + durable directory sync
		// allows ordinary writes to resume; any ambiguous removal/sync error locks for recovery
		// and preserves staged files so subsequent writes can never be rolled back on restart.
		if cerr := clearJournalHook(configDir); cerr != nil {
			keepStaged = true
			outErr := fmt.Errorf("record restore journal failed (%v), and clearing the resulting journal failed (restart Vibarr before making changes): %w", err, cerr)
			if opts.OnPostSwapFailure != nil {
				opts.OnPostSwapFailure(outErr)
			}
			return RestoreResult{}, outErr
		}
		return RestoreResult{}, fmt.Errorf("record restore journal (restore aborted, nothing changed): %w", err)
	}

	if err := restoreMainHook(restoreCtx, dbm, tmpDB); err != nil {
		if errors.Is(err, db.ErrDatabaseNewer) || errors.Is(err, db.ErrReadPoolBusy) {
			if errors.Is(err, db.ErrDatabaseNewer) {
				// Live DB is on a newer schema: never allow startup reconciliation to install the older staged DB.
				journal.Phase = phaseRollingBack
				_ = writeJournal(configDir, journal)
				removeStaged(tmpDB, stagedFiles)
			}
			if jerr := clearJournalHook(configDir); jerr != nil {
				if !errors.Is(err, db.ErrDatabaseNewer) {
					keepStaged = true
				}
				outErr := fmt.Errorf("restore aborted (%v), and clearing the restore journal failed (restart Vibarr before making changes): %w", err, jerr)
				if opts.OnPostSwapFailure != nil {
					opts.OnPostSwapFailure(outErr)
				}
				return RestoreResult{}, outErr
			}
			return RestoreResult{}, err
		}
		journal.Phase = phaseRollingBack
		if jerr := writeJournal(configDir, journal); jerr != nil {
			keepStaged = true
			outErr := fmt.Errorf("restore main database failed (%v) and updating rollback journal failed (safety snapshot: %s): %w", err, preSnap, jerr)
			if opts.OnPostSwapFailure != nil {
				opts.OnPostSwapFailure(outErr)
			}
			return RestoreResult{}, outErr
		}
		if rbErr := dbm.RestoreMain(restoreCtx, prePath); rbErr != nil {
			keepStaged = true
			outErr := fmt.Errorf("restore main database failed (%v) AND rollback to %s failed; restart Vibarr to finish the rollback: %w", err, preSnap, rbErr)
			if opts.OnPostSwapFailure != nil {
				opts.OnPostSwapFailure(outErr)
			}
			return RestoreResult{}, outErr
		}
		if jerr := clearJournalHook(configDir); jerr != nil {
			keepStaged = true
			outErr := fmt.Errorf("restore failed (%v), rollback to %s succeeded, but clearing the rollback journal failed (restart Vibarr before making changes): %w", err, preSnap, jerr)
			if opts.OnPostSwapFailure != nil {
				opts.OnPostSwapFailure(outErr)
			}
			return RestoreResult{}, outErr
		}
		return RestoreResult{}, fmt.Errorf("restore main database failed (automatically rolled back to %s): %w", preSnap, err)
	}

	journal.Phase = phasePlacingFiles
	if jerr := writeJournal(configDir, journal); jerr != nil {
		keepStaged = true
		outErr := fmt.Errorf("database restored but recording managed-file journal phase failed (restart Vibarr to reconcile): %w", jerr)
		if opts.OnPostSwapFailure != nil {
			opts.OnPostSwapFailure(outErr)
		}
		return RestoreResult{}, outErr
	}
	placed, perr := placeManagedFilesHook(stagedFiles, configDir)
	if perr != nil {
		// Keep journal and staged files intact so startup ReconcileInterruptedRestore retries placement cleanly.
		keepStaged = true
		outErr := fmt.Errorf("database restored, but placing managed IPTV files failed (staged files preserved; restart Vibarr to finish): %w", perr)
		if opts.OnPostSwapFailure != nil {
			opts.OnPostSwapFailure(outErr)
		}
		return RestoreResult{}, outErr
	}
	if jerr := clearJournalHook(configDir); jerr != nil {
		// Keep staged files and engage recovery lock so unresolved durable journal state is
		// reconciled deterministically on restart instead of reporting silent success.
		keepStaged = true
		outErr := fmt.Errorf("database and files restored, but clearing the restore journal failed (restart Vibarr before making changes): %w", jerr)
		if opts.OnPostSwapFailure != nil {
			opts.OnPostSwapFailure(outErr)
		}
		return RestoreResult{}, outErr
	}
	if opts.AfterRestore != nil {
		opts.AfterRestore(restoreCtx)
	}
	res := RestoreResult{
		Restored:             true,
		PreRestoreSnapshot:   preSnap,
		ReloginRequired:      true,
		ManagedFilesRestored: placed,
		Report:               rep,
		SignInMode:           readSignInMode(restoreCtx, dbm.Main),
	}
	if res.SignInMode == passwordSignIn && rep.SignInMode != passwordSignIn {
		res.SignInModeReset = true
		res.SignInNote = fmt.Sprintf("Sign-in was set back to password sign-in for safety: the backup was saved with sign-in mode %q. You can change it again under Settings after you sign in.", rep.SignInMode)
	}
	return res, nil
}

// restoreMainHook swaps the live database; tests replace it to simulate a failed swap.
var restoreMainHook = func(ctx context.Context, dbm *db.Manager, src string) error {
	return dbm.RestoreMain(ctx, src)
}

// placeManagedFilesHook installs staged managed files; tests replace it to simulate placement failure.
var placeManagedFilesHook = placeManagedFiles

// clearJournalHook removes the restore journal; tests replace it to simulate rollback cleanup failure.
var clearJournalHook = clearJournal

// ErrorCode maps sentinel errors to stable API error codes.
func ErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotVbrbak):
		return "not_vbrbak"
	case errors.Is(err, ErrUnsupportedVersion):
		return "unsupported_version"
	case errors.Is(err, ErrBadHeader):
		return "bad_header"
	case errors.Is(err, ErrAuthFailed):
		return "bad_passphrase_or_tampered"
	case errors.Is(err, ErrTruncated):
		return "truncated"
	case errors.Is(err, ErrTrailingData):
		return "trailing_data"
	case errors.Is(err, ErrDecompressedTooLarge):
		return "decompressed_too_large"
	case errors.Is(err, ErrArchiveTooLarge):
		return "archive_too_large"
	case errors.Is(err, ErrUntrustedSchema):
		return "untrusted_schema"
	case errors.Is(err, ErrNoActiveOwner):
		return "no_owner"
	case errors.Is(err, ErrWeakPassphrase):
		return "weak_passphrase"
	case errors.Is(err, ErrCorrupt):
		return "corrupt"
	case errors.Is(err, ErrMaintenanceBusy):
		return "maintenance_busy"
	case errors.Is(err, db.ErrVaultKeyMismatch):
		return "vault_key_mismatch"
	case errors.Is(err, db.ErrDatabaseNewer):
		return "database_newer"
	case errors.Is(err, db.ErrUnsupportedVaultVersion):
		return "unsupported_vault_version"
	default:
		return "restore_error"
	}
}
