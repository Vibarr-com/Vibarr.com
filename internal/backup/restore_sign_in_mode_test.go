package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func setSignInMode(t *testing.T, dbm *db.Manager, mode string) {
	t.Helper()
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'auth_mode', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			`"`+mode+`"`, time.Now().UTC().Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func exportForSignInTest(t *testing.T, dbm *db.Manager, backupsDir, pass string) []byte {
	t.Helper()
	archivePath, _, _, err := ExportToFile(context.Background(), dbm, filepath.Join(backupsDir, ".tmp"), "0.0.26", pass, testKDF)
	if err != nil {
		t.Fatalf("ExportToFile: %v", err)
	}
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(archivePath)
	return data
}

// A backup saved with sign-in turned off says so when it is checked, and the restore answer says
// plainly when the server kept password sign-in instead.
func TestRestoreSaysWhenPasswordSignInWasKept(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "Sign-in mode")
	pass := "offsite-backup-passphrase-2026"

	setSignInMode(t, dbm, "local_bypass")
	archive := exportForSignInTest(t, dbm, backupsDir, pass)
	setSignInMode(t, dbm, "login")

	rep, err := VerifyArchive(ctx, bytes.NewReader(archive), filepath.Join(backupsDir, ".tmp"), pass)
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if rep.SignInMode != "local_bypass" {
		t.Errorf("verify sign_in_mode = %q, want local_bypass", rep.SignInMode)
	}
	if !strings.Contains(rep.SignInNote, "password") {
		t.Errorf("verify gives no plain note about sign-in: %q", rep.SignInNote)
	}

	res, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{
		BackupsDir: backupsDir,
		Passphrase: pass,
		// The server keeps password sign-in when a restore would turn sign-in off.
		AfterRestore: func(context.Context) { setSignInMode(t, dbm, "login") },
	})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !res.SignInModeReset || res.SignInMode != "login" {
		t.Errorf("restore answer: sign_in_mode = %q, reset = %v; want login, true", res.SignInMode, res.SignInModeReset)
	}
	if !strings.Contains(res.SignInNote, "password") || !strings.Contains(res.SignInNote, "Settings") {
		t.Errorf("restore answer gives no plain note about sign-in: %q", res.SignInNote)
	}
}

func TestRestoreSignInNoteIsAbsentWhenNothingChanged(t *testing.T) {
	ctx := context.Background()
	pass := "offsite-backup-passphrase-2026"

	t.Run("password sign-in in the backup", func(t *testing.T) {
		dbm, backupsDir := openTestDB(t)
		seedOwnerAndTitle(t, dbm, "Sign-in mode")
		archive := exportForSignInTest(t, dbm, backupsDir, pass)

		rep, err := VerifyArchive(ctx, bytes.NewReader(archive), filepath.Join(backupsDir, ".tmp"), pass)
		if err != nil {
			t.Fatalf("VerifyArchive: %v", err)
		}
		if rep.SignInMode != "login" || rep.SignInNote != "" {
			t.Errorf("verify: sign_in_mode = %q, note = %q; want login and no note", rep.SignInMode, rep.SignInNote)
		}
		res, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: pass})
		if err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if res.SignInModeReset || res.SignInMode != "login" || res.SignInNote != "" {
			t.Errorf("restore: sign_in_mode = %q, reset = %v, note = %q", res.SignInMode, res.SignInModeReset, res.SignInNote)
		}
	})

	t.Run("the server already used the mode in the backup", func(t *testing.T) {
		dbm, backupsDir := openTestDB(t)
		seedOwnerAndTitle(t, dbm, "Sign-in mode")
		setSignInMode(t, dbm, "local_bypass")
		archive := exportForSignInTest(t, dbm, backupsDir, pass)

		res, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: pass})
		if err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if res.SignInModeReset || res.SignInMode != "local_bypass" || res.SignInNote != "" {
			t.Errorf("restore: sign_in_mode = %q, reset = %v, note = %q", res.SignInMode, res.SignInModeReset, res.SignInNote)
		}
	})
}

// Sign-in through a reverse proxy follows its own rule on restore, so its note must not promise
// that password sign-in is kept whenever the server uses another mode.
func TestVerifyNoteForReverseProxySignIn(t *testing.T) {
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "Sign-in mode")
	pass := "offsite-backup-passphrase-2026"
	setSignInMode(t, dbm, "proxy_auth")
	archive := exportForSignInTest(t, dbm, backupsDir, pass)

	rep, err := VerifyArchive(context.Background(), bytes.NewReader(archive), filepath.Join(backupsDir, ".tmp"), pass)
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if rep.SignInMode != "proxy_auth" {
		t.Fatalf("verify sign_in_mode = %q, want proxy_auth", rep.SignInMode)
	}
	if !strings.Contains(rep.SignInNote, "trusted proxies") || strings.Contains(rep.SignInNote, "Unless this server") {
		t.Errorf("verify note does not describe the reverse proxy rule: %q", rep.SignInNote)
	}
}

// Restore itself keeps password sign-in, so the command line and a restore finished at the next
// start are as safe as one that completes inside the running server.
func TestRestoreKeepsPasswordSignInWithoutTheServer(t *testing.T) {
	pass := "offsite-backup-passphrase-2026"
	for _, mode := range []string{"no_auth", "local_bypass"} {
		t.Run(mode, func(t *testing.T) {
			dbm, backupsDir := openTestDB(t)
			seedOwnerAndTitle(t, dbm, "Sign-in mode")
			setSignInMode(t, dbm, mode)
			archive := exportForSignInTest(t, dbm, backupsDir, pass)
			setSignInMode(t, dbm, "login")

			res, err := Restore(context.Background(), dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: pass})
			if err != nil {
				t.Fatalf("Restore: %v", err)
			}
			if got := readSignInMode(context.Background(), dbm.Main); got != "login" {
				t.Errorf("sign-in mode after restore = %q, want login", got)
			}
			if !res.SignInModeReset || res.SignInNote == "" {
				t.Errorf("restore answer does not say sign-in was reset: %+v", res)
			}
		})
	}
}

func TestInterruptedRestoreKeepsPasswordSignIn(t *testing.T) {
	ctx := context.Background()
	pass := "offsite-backup-passphrase-2026"

	// setup returns a server on password sign-in and an archive saved with sign-in turned off.
	setup := func(t *testing.T) (*db.Manager, string, []byte) {
		dbm, backupsDir := openTestDB(t)
		seedOwnerAndTitle(t, dbm, "Sign-in mode")
		setSignInMode(t, dbm, "no_auth")
		archive := exportForSignInTest(t, dbm, backupsDir, pass)
		setSignInMode(t, dbm, "login")
		return dbm, backupsDir, archive
	}
	finishAndRead := func(t *testing.T, configDir string) string {
		t.Helper()
		res, err := ReconcileInterruptedRestore(configDir)
		if err != nil || res.Action != "completed" {
			t.Fatalf("ReconcileInterruptedRestore = %+v, %v", res, err)
		}
		conn, err := sql.Open("sqlite", db.SQLiteFileURI(filepath.Join(configDir, "vibarr.db"), false))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return readSignInMode(ctx, conn)
	}

	t.Run("placing files fails after the swap", func(t *testing.T) {
		dbm, backupsDir, archive := setup(t)
		prev := placeManagedFilesHook
		t.Cleanup(func() { placeManagedFilesHook = prev })
		placeManagedFilesHook = func(string, string) (int, error) { return 0, errors.New("disk failure") }

		if _, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: pass}); err == nil {
			t.Fatal("expected Restore to fail")
		}
		_ = dbm.Close()
		if got := finishAndRead(t, filepath.Dir(backupsDir)); got != "login" {
			t.Errorf("sign-in mode after the next start = %q, want login", got)
		}
	})

	t.Run("crash during the swap", func(t *testing.T) {
		dbm, backupsDir, archive := setup(t)
		image := t.TempDir()
		prev := restoreMainHook
		t.Cleanup(func() { restoreMainHook = prev })
		restoreMainHook = func(ctx context.Context, dbm *db.Manager, src string) error {
			copyTree(t, filepath.Dir(backupsDir), image)
			return prev(ctx, dbm, src)
		}
		if _, err := Restore(ctx, dbm, bytes.NewReader(archive), RestoreOptions{BackupsDir: backupsDir, Passphrase: pass}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if got := finishAndRead(t, image); got != "login" {
			t.Errorf("sign-in mode after the next start = %q, want login", got)
		}
	})
}
