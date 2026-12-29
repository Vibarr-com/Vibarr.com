package auth_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

// TestAuthRecoverySubprocessHelper exits abruptly via os.Exit(99) at the requested recovery
// boundary (skipping all Go defers and database Close calls) to qualify real crash behavior.
func TestAuthRecoverySubprocessHelper(t *testing.T) {
	step := os.Getenv("VIBARR_AUTH_RECOVERY_CRASH_STEP")
	if step == "" {
		return
	}
	dir := os.Getenv("VIBARR_AUTH_RECOVERY_CRASH_DIR")
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	backupsDir := filepath.Join(dir, "backups")

	exit99 := func(string) error {
		os.Exit(99)
		return nil
	}
	var restore func()
	switch step {
	case "before_quarantine":
		restore = db.SetRecoveryHooksForTest(exit99, nil, nil)
	case "between_quarantine_and_publish":
		restore = db.SetRecoveryHooksForTest(nil, exit99, nil)
	case "after_publish":
		restore = db.SetRecoveryHooksForTest(nil, nil, exit99)
	default:
		t.Fatalf("unknown crash step %q", step)
	}
	defer restore()

	_, _, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
	t.Fatalf("expected subprocess to terminate at %q, got err=%v", step, err)
}

func TestAutomaticBootRecoverySubprocessTerminationRejectsWorkingCredentials(t *testing.T) {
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

			dbm, err := db.Open(mainPath, actPath)
			if err != nil {
				t.Fatal(err)
			}
			svc := auth.NewService(dbm, 168)
			owner, err := svc.CreateOwner(ctx, "crashowner", "StrongCrashOwner123!")
			if err != nil {
				t.Fatal(err)
			}
			workingSess, err := svc.CreateSession(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, workingAPIKey, err := svc.CreateAPIKey(ctx, owner.ID, "pre-crash-api-key", []string{"read", "write"})
			if err != nil {
				t.Fatal(err)
			}
			// Prove both credentials genuinely authenticate before backup.
			if u, err := svc.VerifySession(ctx, workingSess); err != nil || u.ID != owner.ID {
				t.Fatalf("pre-backup VerifySession failed: user=%+v err=%v", u, err)
			}
			if u, err := svc.VerifyAPIKey(ctx, workingAPIKey); err != nil || u.ID != owner.ID {
				t.Fatalf("pre-backup VerifyAPIKey failed: user=%+v err=%v", u, err)
			}
			if _, _, err := dbm.CreateVerifiedBackup(ctx, backupsDir, "auto"); err != nil {
				t.Fatal(err)
			}
			if err := dbm.Close(); err != nil {
				t.Fatal(err)
			}

			// Corrupt the live main database and trigger abrupt subprocess exit at the boundary.
			if err := os.WriteFile(mainPath, []byte("corrupt-before-auth-subprocess-crash"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAuthRecoverySubprocessHelper$")
			cmd.Env = append(os.Environ(),
				"VIBARR_AUTH_RECOVERY_CRASH_STEP="+step,
				"VIBARR_AUTH_RECOVERY_CRASH_DIR="+dir,
			)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 99 {
				t.Fatalf("subprocess step=%s expected exit 99, got err=%v output=%s", step, err, string(out))
			}

			// Reopen cleanly in parent process and prove the real auth.Service rejects BOTH
			// previously working credentials while the owner account remains intact.
			recovered, rep, err := db.OpenWithRecovery(mainPath, actPath, backupsDir)
			if err != nil {
				t.Fatalf("cold recovery after %s crash: %v", step, err)
			}
			defer recovered.Close()
			if step == "after_publish" && rep.MainRecovered {
				t.Fatal("after_publish crash already published clean db; second boot should not re-enter recovery")
			}

			recAuth := auth.NewService(recovered, 168)
			if u, err := recAuth.VerifySession(ctx, workingSess); err == nil {
				t.Fatalf("step=%s: historical working session resurrected after crash: user=%+v", step, u)
			}
			if u, err := recAuth.VerifyAPIKey(ctx, workingAPIKey); err == nil {
				t.Fatalf("step=%s: historical working API key resurrected after crash: user=%+v", step, u)
			}
			// Owner password sign-in must still succeed after recovery.
			if u, err := recAuth.Authenticate(ctx, "crashowner", "StrongCrashOwner123!"); err != nil || u.ID != owner.ID {
				t.Fatalf("step=%s: owner account damaged after recovery: user=%+v err=%v", step, u, err)
			}
		})
	}
}
