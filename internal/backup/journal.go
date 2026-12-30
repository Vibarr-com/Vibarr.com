package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// JournalFileName is the restore journal kept in the config folder while a restore swaps files.
const JournalFileName = ".vibarr-restore.journal"

const journalVersion = 1

const (
	phaseSwapping     = "swapping"
	phasePlacingFiles = "placing_files"
	phaseRollingBack  = "rolling_back"
)

type restoreJournal struct {
	Version        int    `json:"version"`
	Phase          string `json:"phase"`
	MainDB         string `json:"main_db"`
	Staged         string `json:"staged"`
	StagedFiles    string `json:"staged_files,omitempty"`
	SafetySnapshot string `json:"safety_snapshot"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// ReconcileResult reports what startup did with a restore journal left by an interrupted restore.
type ReconcileResult struct {
	Found  bool   `json:"found"`
	Phase  string `json:"phase,omitempty"`
	Action string `json:"action,omitempty"` // completed | rolled_back | set_aside
	Detail string `json:"detail,omitempty"`
}

func journalPath(configDir string) string { return filepath.Join(configDir, JournalFileName) }

// relToConfig stores paths inside the config folder relative to it, so a moved folder still resolves.
func relToConfig(configDir, p string) string {
	if p == "" {
		return ""
	}
	if rel, err := filepath.Rel(configDir, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return p
}

func resolveInConfig(configDir, p string) (string, error) {
	if p == "" {
		return "", nil
	}
	full := filepath.FromSlash(p)
	if !filepath.IsAbs(full) {
		full = filepath.Join(configDir, full)
	}
	rel, err := filepath.Rel(configDir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("restore journal path %q is outside the config folder", p)
	}
	return full, nil
}

func writeJournal(configDir string, j restoreJournal) error {
	j.Version = journalVersion
	j.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if j.CreatedAt == "" {
		j.CreatedAt = j.UpdatedAt
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	final := journalPath(configDir)
	tmp := final + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDirHook(configDir)
}

var (
	// ErrRestoreJournalUnreadable is returned when a pending restore journal cannot be read or
	// parsed at startup. Startup fails closed and preserves the journal and staged files intact
	// so an interrupted database swap or partial managed-file placement is never silently skipped.
	ErrRestoreJournalUnreadable = errors.New("pending restore journal is unreadable")
	errRestoreJournalMalformed  = errors.New("malformed restore journal JSON")
	journalReadHook             = os.ReadFile
)

// AcknowledgeUnreadableJournalEnv lets an operator explicitly set aside a genuinely corrupt
// (malformed JSON) restore journal after verifying database and managed-file state.
// Transient I/O read failures are still refused even when this variable is set.
const AcknowledgeUnreadableJournalEnv = "VIBARR_ACKNOWLEDGE_UNREADABLE_JOURNAL"

func readJournal(configDir string) (restoreJournal, bool, error) {
	raw, err := journalReadHook(journalPath(configDir))
	if errors.Is(err, os.ErrNotExist) {
		return restoreJournal{}, false, nil
	}
	if err != nil {
		return restoreJournal{}, true, err
	}
	var j restoreJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return restoreJournal{}, true, fmt.Errorf("%w: %v", errRestoreJournalMalformed, err)
	}
	return j, true, nil
}

var journalRemoveHook = os.Remove

func clearJournal(configDir string) error {
	_ = os.Remove(journalPath(configDir) + ".tmp")
	if err := journalRemoveHook(journalPath(configDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirHook(configDir)
}

// JournalPresent reports whether configDir holds a restore journal that still has to be reconciled.
func JournalPresent(configDir string) bool {
	_, err := os.Stat(journalPath(configDir))
	return err == nil
}

// restoreInProgress reports whether a journal exists in the config folder above backupsDir.
func restoreInProgress(backupsDir string) bool {
	return JournalPresent(filepath.Dir(backupsDir))
}

// sqliteFileHealthy opens path read-only and runs quick_check.
func sqliteFileHealthy(path string) error {
	if path == "" {
		return errors.New("no file recorded")
	}
	if fi, err := os.Stat(path); err != nil {
		return err
	} else if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return errors.New("not a database file")
	}
	conn, err := sql.Open("sqlite", db.SQLiteFileURI(path, true))
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	var res string
	if err := conn.QueryRowContext(context.Background(), "PRAGMA quick_check").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("quick_check: %s", res)
	}
	return nil
}

// replaceDatabaseFile installs src as the database at dst while nothing has dst open. Leftover
// -wal/-shm files belong to the replaced database and are removed so SQLite cannot replay them.
func replaceDatabaseFile(src, dst string) error {
	tmp := dst + ".restore-tmp"
	_ = os.Remove(tmp)
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		if err := os.Remove(dst + sfx); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDirHook(filepath.Dir(dst))
}

func removeStaged(staged, stagedFiles string) {
	if staged != "" {
		for _, p := range []string{staged, staged + "-wal", staged + "-shm", staged + "-journal"} {
			_ = os.Remove(p)
		}
	}
	if stagedFiles != "" {
		_ = os.RemoveAll(stagedFiles)
	}
}

// ReconcileInterruptedRestore finishes or undoes a restore that was interrupted (crash, power
// loss, kill) while it was swapping files. It must run before the database is opened. A restore
// that was swapping is completed from the prepared copy when that copy is intact, and otherwise
// rolled back from its safety snapshot; an interrupted rollback is finished.
func ReconcileInterruptedRestore(configDir string) (ReconcileResult, error) {
	j, found, err := readJournal(configDir)
	if !found {
		return ReconcileResult{}, nil
	}
	res := ReconcileResult{Found: true}
	if err != nil {
		// Fail closed: an unreadable pending journal could belong to an interrupted database swap
		// or incomplete managed-file placement. Never silently set it aside on ordinary startup.
		// Only when the operator explicitly acknowledges a genuinely malformed JSON journal (never
		// a transient I/O read error) do we move it aside durably for forensics.
		if errors.Is(err, errRestoreJournalMalformed) && strings.TrimSpace(os.Getenv(AcknowledgeUnreadableJournalEnv)) == "1" {
			aside := journalPath(configDir) + ".unreadable"
			if rerr := os.Rename(journalPath(configDir), aside); rerr != nil {
				return res, fmt.Errorf("%w (%v) and could not be set aside: %v", ErrRestoreJournalUnreadable, err, rerr)
			}
			if serr := syncDirHook(configDir); serr != nil {
				return res, fmt.Errorf("%w: set aside to %s but directory sync failed: %v", ErrRestoreJournalUnreadable, aside, serr)
			}
			res.Action = "set_aside"
			res.Detail = "malformed restore journal moved to " + aside
			return res, nil
		}
		return res, fmt.Errorf("%w (%v): refusing ordinary startup while restore state is ambiguous; inspect %s, staged files, and backups/ (resolve storage/permission errors if unreadable, or set %s=1 only after verifying database and managed files to set aside a malformed journal)",
			ErrRestoreJournalUnreadable, err, journalPath(configDir), AcknowledgeUnreadableJournalEnv)
	}
	res.Phase = j.Phase
	if j.Version > journalVersion {
		return res, fmt.Errorf("restore journal %s was written by a newer version; start that version again to finish the restore", journalPath(configDir))
	}
	mainDB, err := resolveInConfig(configDir, j.MainDB)
	if err != nil {
		return res, err
	}
	if mainDB == "" {
		return res, errors.New("restore journal does not name the database")
	}
	staged, err := resolveInConfig(configDir, j.Staged)
	if err != nil {
		return res, err
	}
	stagedFiles, err := resolveInConfig(configDir, j.StagedFiles)
	if err != nil {
		return res, err
	}
	safety, err := resolveInConfig(configDir, j.SafetySnapshot)
	if err != nil {
		return res, err
	}

	rollBack := func() error {
		if herr := sqliteFileHealthy(safety); herr != nil {
			return fmt.Errorf("an interrupted restore could not be rolled back: safety snapshot %s is not usable (%v); nothing was changed", safety, herr)
		}
		if err := replaceDatabaseFile(safety, mainDB); err != nil {
			return fmt.Errorf("roll back interrupted restore from %s: %w", safety, err)
		}
		res.Action = "rolled_back"
		res.Detail = "database returned to the safety snapshot " + filepath.Base(safety)
		return nil
	}

	switch j.Phase {
	case phaseSwapping:
		if sqliteFileHealthy(staged) == nil {
			if err := replaceDatabaseFile(staged, mainDB); err != nil {
				return res, fmt.Errorf("finish interrupted restore: %w", err)
			}
			if _, err := placeManagedFiles(stagedFiles, configDir); err != nil {
				return res, fmt.Errorf("finish interrupted restore: %w", err)
			}
			res.Action = "completed"
			res.Detail = "restored database installed from the prepared copy"
		} else if err := rollBack(); err != nil {
			return res, err
		}
	case phasePlacingFiles:
		if _, err := placeManagedFiles(stagedFiles, configDir); err != nil {
			return res, fmt.Errorf("finish interrupted restore: %w", err)
		}
		res.Action = "completed"
		res.Detail = "restored uploaded files put in place"
	case phaseRollingBack:
		if err := rollBack(); err != nil {
			return res, err
		}
	default:
		return res, fmt.Errorf("restore journal %s has an unknown phase %q; nothing was changed", journalPath(configDir), j.Phase)
	}
	// Clear the journal before deleting the prepared copy: a crash in between must not turn a
	// finished restore into a rollback.
	if err := clearJournal(configDir); err != nil {
		return res, err
	}
	removeStaged(staged, stagedFiles)
	return res, nil
}
