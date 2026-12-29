package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !info.Mode().IsRegular() || strings.HasSuffix(p, ".lock") {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	})
	if err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
}

func openTitle(t *testing.T, configDir string) string {
	t.Helper()
	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("open after reconcile: %v", err)
	}
	defer dbm.Close()
	return titleOf(t, dbm)
}

// crashImageAtSwap runs a restore from State B archive over a live State A database and copies
// the whole config folder at the instant the live database would be swapped, as a power cut
// would leave it. The in-process restore is then failed and rolled back.
func crashImageAtSwap(t *testing.T, withFile bool) string {
	t.Helper()
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "State B Restored")
	if withFile {
		writeIPTVFile(t, configDir, "playlist-7.m3u", []byte("#EXTM3U restored"))
	}
	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "journal-test-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, _ := os.ReadFile(out)
	_ = os.Remove(out)
	_ = os.RemoveAll(filepath.Join(configDir, "iptv"))
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'State A Live'"); err != nil {
		t.Fatal(err)
	}

	image := filepath.Join(t.TempDir(), "config")
	prev := restoreMainHook
	t.Cleanup(func() { restoreMainHook = prev })
	restoreMainHook = func(ctx context.Context, m *db.Manager, src string) error {
		if !JournalPresent(configDir) {
			t.Error("journal must be on disk before the live database is touched")
		}
		copyTree(t, configDir, image)
		return errors.New("simulated failure after the crash image")
	}
	_, err = Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: "journal-test-passphrase"})
	if err == nil || !strings.Contains(err.Error(), "automatically rolled back") {
		t.Fatalf("in-process restore should roll back, got %v", err)
	}
	if JournalPresent(configDir) {
		t.Fatal("journal must be cleared after an in-process rollback")
	}
	if got := titleOf(t, dbm); got != "State A Live" {
		t.Fatalf("live database after rollback = %q", got)
	}
	_ = dbm.Close()
	if !JournalPresent(image) {
		t.Fatal("crash image has no journal")
	}
	return image
}

func TestRestoreInterruptedDuringSwapIsCompletedOnNextStart(t *testing.T) {
	image := crashImageAtSwap(t, true)
	res, err := ReconcileInterruptedRestore(image)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !res.Found || res.Phase != phaseSwapping || res.Action != "completed" {
		t.Fatalf("reconcile result: %+v", res)
	}
	if JournalPresent(image) {
		t.Fatal("journal left after reconcile")
	}
	if got := openTitle(t, image); got != "State B Restored" {
		t.Fatalf("title after completing restore = %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(image, "iptv", "playlist-7.m3u")); err != nil || string(b) != "#EXTM3U restored" {
		t.Fatalf("managed file not put in place: %q %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(image, "backups", ".tmp", "rst_*")); len(left) != 0 {
		t.Fatalf("prepared copy left behind: %v", left)
	}
	again, err := ReconcileInterruptedRestore(image)
	if err != nil || again.Found {
		t.Fatalf("second reconcile must be a no-op: %+v %v", again, err)
	}
}

func TestRestoreInterruptedWithDamagedCopyRollsBackToSafetySnapshot(t *testing.T) {
	image := crashImageAtSwap(t, false)
	j, _, err := readJournal(image)
	if err != nil {
		t.Fatal(err)
	}
	staged, _ := resolveInConfig(image, j.Staged)
	if err := os.WriteFile(staged, []byte("torn write"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := ReconcileInterruptedRestore(image)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.Action != "rolled_back" {
		t.Fatalf("reconcile result: %+v", res)
	}
	if got := openTitle(t, image); got != "State A Live" {
		t.Fatalf("title after rollback = %q", got)
	}
}

func TestRestoreInterruptedRollbackIsFinishedOnNextStart(t *testing.T) {
	image := crashImageAtSwap(t, false)
	j, _, _ := readJournal(image)
	j.Phase = phaseRollingBack
	if err := writeJournal(image, j); err != nil {
		t.Fatal(err)
	}
	res, err := ReconcileInterruptedRestore(image)
	if err != nil || res.Action != "rolled_back" {
		t.Fatalf("reconcile: %+v %v", res, err)
	}
	if got := openTitle(t, image); got != "State A Live" {
		t.Fatalf("title after finished rollback = %q", got)
	}
}

func TestRestoreJournalRefusesUnsafeStates(t *testing.T) {
	image := crashImageAtSwap(t, false)
	j, _, _ := readJournal(image)

	escaped := j
	escaped.Staged = "../../outside.db"
	if err := writeJournal(image, escaped); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileInterruptedRestore(image); err == nil {
		t.Fatal("a journal path outside the config folder must be refused")
	}

	noSafety := j
	noSafety.Phase = phaseRollingBack
	noSafety.SafetySnapshot = "backups/missing.db"
	if err := writeJournal(image, noSafety); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileInterruptedRestore(image); err == nil {
		t.Fatal("rollback without a usable safety snapshot must stop instead of guessing")
	}
	if got := openTitle(t, image); got != "State A Live" {
		t.Fatalf("live database must be untouched, got %q", got)
	}

	// An unreadable/malformed pending journal must fail closed by default, preserving the journal.
	if err := os.WriteFile(journalPath(image), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileInterruptedRestore(image); !errors.Is(err, ErrRestoreJournalUnreadable) {
		t.Fatalf("unreadable journal default = %v, want ErrRestoreJournalUnreadable", err)
	}
	if !JournalPresent(image) {
		t.Fatal("unreadable journal was removed without explicit operator acknowledgement")
	}
	// Only with explicit operator acknowledgement is a malformed JSON journal moved aside durably.
	t.Setenv(AcknowledgeUnreadableJournalEnv, "1")
	res, err := ReconcileInterruptedRestore(image)
	if err != nil || res.Action != "set_aside" || JournalPresent(image) {
		t.Fatalf("acknowledged malformed journal: %+v %v", res, err)
	}
}

func TestUnreadableStartupJournalRefusesOrdinaryStartDuringSwappingAndPlacingFiles(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []string{phaseSwapping, phasePlacingFiles} {
		t.Run(phase, func(t *testing.T) {
			dbm, backupsDir := openTestDB(t)
			configDir := filepath.Dir(backupsDir)
			seedOwnerAndTitle(t, dbm, "Live Before Interruption")
			if err := dbm.Close(); err != nil {
				t.Fatal(err)
			}
			liveManaged := filepath.Join(configDir, "iptv", "pl_1.m3u")
			if err := os.MkdirAll(filepath.Dir(liveManaged), 0o700); err != nil {
				t.Fatal(err)
			}
			livePayload := []byte("#EXTM3U\n#EXTINF:-1,Live Pre-Restore\n")
			if err := os.WriteFile(liveManaged, livePayload, 0o600); err != nil {
				t.Fatal(err)
			}
			stagedFile := filepath.Join(backupsDir, ".tmp", "staged-preserved.db")
			stagedFilesDir := filepath.Join(backupsDir, ".tmp", "staged-preserved.db.files")
			stagedManaged := filepath.Join(stagedFilesDir, "iptv", "pl_1.m3u")
			if err := os.MkdirAll(filepath.Dir(stagedManaged), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stagedFile, []byte("staged-recovery-evidence"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stagedManaged, []byte("#EXTM3U\n#EXTINF:-1,Staged Pending Placement\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeJournal(configDir, restoreJournal{
				Phase:       phase,
				MainDB:      "vibarr.db",
				Staged:      relToConfig(configDir, stagedFile),
				StagedFiles: relToConfig(configDir, stagedFilesDir),
			}); err != nil {
				t.Fatal(err)
			}

			// 1. Transient I/O read failure on the journal MUST fail closed even when
			// VIBARR_ACKNOWLEDGE_UNREADABLE_JOURNAL=1 is set, preserving journal, staging, live DB, and live files.
			prevRead := journalReadHook
			t.Cleanup(func() { journalReadHook = prevRead })
			journalReadHook = func(p string) ([]byte, error) {
				if p == journalPath(configDir) {
					return nil, errors.New("simulated EIO reading restore journal")
				}
				return prevRead(p)
			}
			t.Setenv(AcknowledgeUnreadableJournalEnv, "1")
			if _, err := ReconcileInterruptedRestore(configDir); !errors.Is(err, ErrRestoreJournalUnreadable) {
				t.Fatalf("phase=%s I/O read error = %v, want ErrRestoreJournalUnreadable", phase, err)
			}
			if !JournalPresent(configDir) {
				t.Fatalf("phase=%s journal must remain intact on I/O error", phase)
			}
			if _, err := os.Stat(stagedFile); err != nil {
				t.Fatalf("phase=%s staged evidence lost on I/O error: %v", phase, err)
			}
			if _, err := os.Stat(stagedManaged); err != nil {
				t.Fatalf("phase=%s staged managed file lost on I/O error: %v", phase, err)
			}
			if gotLive, err := os.ReadFile(liveManaged); err != nil || !bytes.Equal(gotLive, livePayload) {
				t.Fatalf("phase=%s live managed file mutated on I/O error: got=%q err=%v", phase, string(gotLive), err)
			}
			if gotTitle := openTitle(t, configDir); gotTitle != "Live Before Interruption" {
				t.Fatalf("phase=%s live database mutated on I/O error: got=%q", phase, gotTitle)
			}
			journalReadHook = prevRead

			// 2. Malformed JSON without operator acknowledgement MUST also fail closed and keep staging, live DB, and live files untouched.
			t.Setenv(AcknowledgeUnreadableJournalEnv, "")
			if err := os.WriteFile(journalPath(configDir), []byte("{corrupt-"+phase), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReconcileInterruptedRestore(configDir); !errors.Is(err, ErrRestoreJournalUnreadable) {
				t.Fatalf("phase=%s malformed journal = %v, want ErrRestoreJournalUnreadable", phase, err)
			}
			if !JournalPresent(configDir) {
				t.Fatalf("phase=%s malformed journal must remain intact without acknowledgement", phase)
			}
			if _, err := os.Stat(stagedFile); err != nil {
				t.Fatalf("phase=%s staged evidence lost on malformed journal: %v", phase, err)
			}
			if _, err := os.Stat(stagedManaged); err != nil {
				t.Fatalf("phase=%s staged managed file lost on malformed journal: %v", phase, err)
			}
			if gotLive, err := os.ReadFile(liveManaged); err != nil || !bytes.Equal(gotLive, livePayload) {
				t.Fatalf("phase=%s live managed file mutated on malformed journal: got=%q err=%v", phase, string(gotLive), err)
			}
			if gotTitle := openTitle(t, configDir); gotTitle != "Live Before Interruption" {
				t.Fatalf("phase=%s live database mutated on malformed journal: got=%q", phase, gotTitle)
			}
			_ = ctx
		})
	}
}

func TestRestoreRefusedWhileJournalPending(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "Pending")
	if err := writeJournal(filepath.Dir(backupsDir), restoreJournal{Phase: phaseRollingBack, MainDB: "vibarr.db"}); err != nil {
		t.Fatal(err)
	}
	_, err := Restore(ctx, dbm, bytes.NewReader(nil), RestoreOptions{BackupsDir: backupsDir, Passphrase: "irrelevant-passphrase"})
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("restore with pending journal: %v", err)
	}
}

func TestRestoreSweepKeepsPreparedCopyWhileJournalPending(t *testing.T) {
	dir := t.TempDir()
	backupsDir := filepath.Join(dir, "backups")
	tmp := filepath.Join(backupsDir, ".tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "rst_abc.db.files", "iptv"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tmp, "rst_abc.db"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, "vfy_abc.db"), []byte("x"), 0o600)
	if err := writeJournal(dir, restoreJournal{Phase: phaseSwapping, MainDB: "vibarr.db"}); err != nil {
		t.Fatal(err)
	}
	if n := CleanStaleTempFiles(backupsDir, 0); n != 1 {
		t.Fatalf("removed %d, want only the unrelated temp file", n)
	}
	_ = clearJournal(dir)
	if n := CleanStaleTempFiles(backupsDir, 0); n != 2 {
		t.Fatalf("removed %d, want the prepared copy and its files folder", n)
	}
}

func TestRestorePreservesJournalAndStagedFilesWhenPlacementFails(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "State B Restored")
	wantPayload := []byte("#EXTM3U\n#EXTINF:-1,News\nhttps://example.invalid/live.m3u8\n")
	writeIPTVFile(t, configDir, "pl_1.m3u", wantPayload)

	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "journal-test-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)
	_ = os.RemoveAll(filepath.Join(configDir, "iptv"))
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'State A Live'"); err != nil {
		t.Fatal(err)
	}

	prevPlace := placeManagedFilesHook
	t.Cleanup(func() { placeManagedFilesHook = prevPlace })
	placeManagedFilesHook = func(stagedDir, cfgDir string) (int, error) {
		return 0, errors.New("injected managed-file placement disk failure")
	}

	postSwapFailed := false
	_, err = Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "journal-test-passphrase",
		OnPostSwapFailure: func(ferr error) {
			postSwapFailed = ferr != nil
		},
	})
	if err == nil {
		t.Fatal("expected Restore to fail when managed-file placement fails")
	}
	if !postSwapFailed {
		t.Fatal("expected OnPostSwapFailure to run after post-swap placement failure")
	}
	if !JournalPresent(configDir) {
		t.Fatal("expected restore journal to remain on disk after placement failure")
	}
	j, found, jerr := readJournal(configDir)
	if jerr != nil || !found || j.Phase != phasePlacingFiles {
		t.Fatalf("expected placing_files journal, got found=%v phase=%q err=%v", found, j.Phase, jerr)
	}
	stagedPath := filepath.Join(configDir, j.StagedFiles, "iptv", "pl_1.m3u")
	if gotStaged, serr := os.ReadFile(stagedPath); serr != nil || !bytes.Equal(gotStaged, wantPayload) {
		t.Fatalf("staged managed IPTV file was not preserved: err=%v got=%q", serr, string(gotStaged))
	}
	// Restore the real placement hook and simulate startup reconciliation after restart.
	placeManagedFilesHook = prevPlace
	_ = dbm.Close()

	res, err := ReconcileInterruptedRestore(configDir)
	if err != nil {
		t.Fatalf("ReconcileInterruptedRestore(placing_files): %v", err)
	}
	if res.Action != "completed" || JournalPresent(configDir) {
		t.Fatalf("expected completed reconciliation and cleared journal, got %+v pending=%v", res, JournalPresent(configDir))
	}
	got, err := os.ReadFile(filepath.Join(configDir, "iptv", "pl_1.m3u"))
	if err != nil || !bytes.Equal(got, wantPayload) {
		t.Fatalf("restored managed IPTV file mismatch: got=%q err=%v", string(got), err)
	}
	if title := openTitle(t, configDir); title != "State B Restored" {
		t.Fatalf("restored title after reconciliation = %q, want State B Restored", title)
	}
}

func TestRestoreLocksRecoveryWhenRollbackJournalClearFails(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "State B Archive")

	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "journal-test-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'State A Live'"); err != nil {
		t.Fatal(err)
	}

	prevRestore := restoreMainHook
	prevClear := clearJournalHook
	t.Cleanup(func() {
		restoreMainHook = prevRestore
		clearJournalHook = prevClear
	})
	restoreMainHook = func(context.Context, *db.Manager, string) error {
		return errors.New("injected live swap failure")
	}
	clearJournalHook = func(string) error {
		return errors.New("injected rollback journal clear failure")
	}

	postSwapLocked := false
	_, err = Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "journal-test-passphrase",
		OnPostSwapFailure: func(ferr error) {
			postSwapLocked = ferr != nil
		},
	})
	if err == nil {
		t.Fatal("expected Restore to fail when clearing rollback journal fails")
	}
	if !postSwapLocked {
		t.Fatal("expected OnPostSwapFailure to engage recovery lock when rollback journal cannot be cleared")
	}
	if !JournalPresent(configDir) {
		t.Fatal("expected rollback journal to remain present")
	}
}

func TestRestoreLocksRecoveryWhenPreSwapAbortJournalClearFails(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "State B Archive")

	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "journal-test-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'State A Live'"); err != nil {
		t.Fatal(err)
	}

	prevRestore := restoreMainHook
	prevClear := clearJournalHook
	t.Cleanup(func() {
		restoreMainHook = prevRestore
		clearJournalHook = prevClear
	})
	restoreMainHook = func(context.Context, *db.Manager, string) error {
		return db.ErrReadPoolBusy
	}
	clearJournalHook = func(string) error {
		return errors.New("injected pre-swap journal clear failure")
	}

	postSwapLocked := false
	_, err = Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "journal-test-passphrase",
		OnPostSwapFailure: func(ferr error) {
			postSwapLocked = ferr != nil
		},
	})
	if err == nil {
		t.Fatal("expected Restore to fail on pre-swap abort when journal clear fails")
	}
	if !postSwapLocked {
		t.Fatal("expected OnPostSwapFailure to engage recovery lock when pre-swap journal cannot be cleared")
	}
	if !JournalPresent(configDir) {
		t.Fatal("expected journal to remain present when pre-swap journal clear fails")
	}
	// Restore the real clearJournalHook and simulate startup reconciliation on restart.
	clearJournalHook = prevClear
	_ = dbm.Close()

	res, err := ReconcileInterruptedRestore(configDir)
	if err != nil {
		t.Fatalf("ReconcileInterruptedRestore after pre-swap abort journal failure: %v", err)
	}
	if !res.Found || JournalPresent(configDir) {
		t.Fatalf("expected deterministic reconciliation and cleared journal, got %+v pending=%v", res, JournalPresent(configDir))
	}
	if got := openTitle(t, configDir); got != "State B Archive" {
		t.Fatalf("reconciled title = %q, want State B Archive", got)
	}
}

func TestRestoreRevokesAPIKeys(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "API Key Snapshot")

	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO api_keys (user_id, name, prefix, key_hash, scopes, created_at)
		 VALUES ((SELECT id FROM users WHERE role = 'owner' LIMIT 1), 'Legacy Script', 'vbr_test', 'deadbeef', 'read,write', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "apikey-restore-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)

	res, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "apikey-restore-passphrase",
	})
	if err != nil || !res.Restored {
		t.Fatalf("restore failed: %+v %v", res, err)
	}
	var keyCount int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys").Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if keyCount != 0 {
		t.Fatalf("restored api_keys count = %d, want 0 (revoked on restore)", keyCount)
	}
}

func TestRestoreInitialJournalSyncFailurePreventsRollbackOfSubsequentWrites(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	configDir := filepath.Dir(backupsDir)
	seedOwnerAndTitle(t, dbm, "Archive State B")

	out, _, _, err := ExportArchive(ctx, dbm, configDir, filepath.Join(backupsDir, ".tmp"), "test", "journal-sync-passphrase", testKDF)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'Live State A'"); err != nil {
		t.Fatal(err)
	}

	// Case 1: initial writeJournal's os.Rename succeeds, then syncDir fails, then cleanup succeeds.
	// Journal must be removed so subsequent legitimate writes survive a restart!
	prevSync := syncDirHook
	t.Cleanup(func() { syncDirHook = prevSync })
	syncCalls := 0
	syncDirHook = func(dir string) error {
		syncCalls++
		if syncCalls == 1 && dir == configDir {
			return errors.New("injected initial journal syncDir I/O error")
		}
		return prevSync(dir)
	}
	if _, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "journal-sync-passphrase",
	}); err == nil {
		t.Fatal("expected Restore to fail when initial journal syncDir fails")
	}
	if JournalPresent(configDir) {
		t.Fatal("journal must be cleared after initial journal sync failure when cleanup succeeds")
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET title = 'Post Abort Legitimate Write'"); err != nil {
		t.Fatal(err)
	}
	res, err := ReconcileInterruptedRestore(configDir)
	if err != nil || res.Found {
		t.Fatalf("restart reconciliation after cleaned journal abort should be a no-op: %+v %v", res, err)
	}
	if got := titleOf(t, dbm); got != "Post Abort Legitimate Write" {
		t.Fatalf("post-abort legitimate write lost: got %q", got)
	}

	// Case 2: initial writeJournal's syncDir fails AND removing the journal ALSO fails (e.g. filesystem
	// I/O error where even stat/remove cannot confirm journal absence) -> must unconditionally engage
	// recovery lock and preserve staged recovery files so no post-abort writes are admitted.
	prevRemove := journalRemoveHook
	t.Cleanup(func() { journalRemoveHook = prevRemove })
	syncDirHook = func(dir string) error {
		if dir == configDir {
			return errors.New("injected persistent configDir sync I/O error")
		}
		return prevSync(dir)
	}
	journalRemoveHook = func(p string) error {
		if p == journalPath(configDir) {
			return errors.New("injected journal remove I/O error")
		}
		return prevRemove(p)
	}
	recoveryLocked := false
	if _, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		ConfigDir:  configDir,
		MainDBPath: filepath.Join(configDir, "vibarr.db"),
		Passphrase: "journal-sync-passphrase",
		OnPostSwapFailure: func(ferr error) {
			recoveryLocked = ferr != nil
		},
	}); err == nil {
		t.Fatal("expected Restore to fail when journal sync and remove both fail")
	}
	if !recoveryLocked {
		t.Fatal("expected OnPostSwapFailure to engage recovery lock when journal removal fails")
	}
	j, found, jerr := readJournal(configDir)
	if jerr != nil || !found {
		t.Fatalf("expected surviving journal to remain present: found=%v err=%v", found, jerr)
	}
	stagedPath := filepath.Join(configDir, j.Staged)
	if _, serr := os.Stat(stagedPath); serr != nil {
		t.Fatalf("expected staged recovery database to be preserved at %s: %v", stagedPath, serr)
	}
	// Restore normal I/O hooks, close the DB cleanly, and verify cold reconciliation rolls back cleanly.
	syncDirHook = prevSync
	journalRemoveHook = prevRemove
	if err := dbm.Close(); err != nil {
		t.Fatal(err)
	}
	recRes, err := ReconcileInterruptedRestore(configDir)
	if err != nil || !recRes.Found {
		t.Fatalf("cold ReconcileInterruptedRestore after recovery lock: %+v %v", recRes, err)
	}
	if JournalPresent(configDir) {
		t.Fatal("journal should be cleared after cold reconciliation")
	}
}
