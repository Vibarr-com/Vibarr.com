package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestRecoverySubprocessHelper is invoked by TestAutomaticBootRecoverySubprocessTermination
// to abruptly exit (skipping all Go defers and database Close calls) at a specific recovery boundary.
func TestRecoverySubprocessHelper(t *testing.T) {
	step := os.Getenv("VIBARR_RECOVERY_CRASH_STEP")
	if step == "" {
		return
	}
	dir := os.Getenv("VIBARR_RECOVERY_CRASH_DIR")
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	switch step {
	case "before_quarantine":
		beforeRecoveryPublishHook = func(string) error {
			os.Exit(99)
			return nil
		}
	case "between_quarantine_and_publish":
		afterRecoveryQuarantineHook = func(string) error {
			os.Exit(99)
			return nil
		}
	case "after_publish":
		afterRecoveryPublishHook = func(string) error {
			os.Exit(99)
			return nil
		}
	default:
		t.Fatalf("unknown crash step %q", step)
	}

	_, _, err := OpenWithRecovery(mainPath, actPath, backupsDir)
	t.Fatalf("expected subprocess to terminate at step %q, but OpenWithRecovery returned: %v", step, err)
}

func TestAutomaticBootRecoverySubprocessTermination(t *testing.T) {
	steps := []string{
		"before_quarantine",
		"between_quarantine_and_publish",
		"after_publish",
	}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			mainPath := filepath.Join(dir, "vibarr.db")
			actPath := filepath.Join(dir, "activity.db")
			backupsDir := filepath.Join(dir, "backups")

			dbm, err := Open(mainPath, actPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				now := "2026-12-01T00:00:00Z"
				if _, e := tx.ExecContext(ctx,
					`INSERT INTO users (username, password_hash, role, created_at) VALUES ('subowner', 'hash', 'owner', ?)`, now); e != nil {
					return e
				}
				if _, e := tx.ExecContext(ctx,
					`INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
					 VALUES ('sub-sess-hash', (SELECT id FROM users WHERE username = 'subowner'), '2099-01-01T00:00:00Z', ?)`, now); e != nil {
					return e
				}
				if _, e := tx.ExecContext(ctx,
					`INSERT INTO api_keys (user_id, name, prefix, key_hash, scopes, created_at)
					 VALUES ((SELECT id FROM users WHERE username = 'subowner'), 'Sub Key', 'vbr_sub', 'sub-key-hash', 'read,write', ?)`, now); e != nil {
					return e
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
				t.Fatal(err)
			}
			if err := dbm.Close(); err != nil {
				t.Fatal(err)
			}

			// Corrupt the live main DB before spawning the child recovery process.
			if err := os.WriteFile(mainPath, []byte("corrupt-before-subprocess-crash"), 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestRecoverySubprocessHelper$")
			cmd.Env = append(os.Environ(),
				"VIBARR_RECOVERY_CRASH_STEP="+step,
				"VIBARR_RECOVERY_CRASH_DIR="+dir,
			)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 99 {
				t.Fatalf("subprocess step=%s expected exit code 99, got err=%v output=%s", step, err, string(out))
			}

			// Now cold-open in the parent process after abrupt child termination.
			recovered, rep, err := OpenWithRecovery(mainPath, actPath, backupsDir)
			if err != nil {
				t.Fatalf("cold recovery after abrupt exit at %s: %v", step, err)
			}
			defer recovered.Close()

			if step == "after_publish" && rep.MainRecovered {
				t.Fatalf("after_publish crash already published clean sanitized db; second boot should open healthy without re-entering recovery")
			}
			var check string
			if err := recovered.ReadMain().QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
				t.Fatalf("integrity_check after %s crash = %q (err=%v)", step, check, err)
			}
			var sessCount, keyCount, userCount int
			if err := recovered.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount); err != nil {
				t.Fatal(err)
			}
			if err := recovered.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys").Scan(&keyCount); err != nil {
				t.Fatal(err)
			}
			if err := recovered.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username = 'subowner'").Scan(&userCount); err != nil {
				t.Fatal(err)
			}
			if sessCount != 0 || keyCount != 0 || userCount != 1 {
				t.Fatalf("after %s crash: sessions=%d api_keys=%d users=%d, want 0/0/1", step, sessCount, keyCount, userCount)
			}
		})
	}
}
