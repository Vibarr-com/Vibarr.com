package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnerResetWithBothFileNamesRunsOnce(t *testing.T) {
	f := newPasskeyFixture(t)
	if _, err := f.dbm.Main.ExecContext(f.ctx,
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'owner_reset_file_enabled', 'true', '2026-01-01T00:00:00Z') "+
			"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
	); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	passwords := []string{"FirstResetPass123!", "SecondResetPass456!"}
	for i, name := range OwnerResetFileNames {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(passwords[i]+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := f.svc.ConsumeOwnerResetFile(f.ctx, dir)
	if !out.Applied {
		t.Fatalf("first start: reset not applied: %+v", out)
	}
	for _, name := range OwnerResetFileNames {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s is still in the config folder after the reset (err=%v)", name, err)
		}
	}
	if !strings.Contains(out.Detail, OwnerResetFileNames[1]) {
		t.Fatalf("the result note does not say the second file was discarded: %q", out.Detail)
	}
	note, err := os.ReadFile(filepath.Join(dir, OwnerResetResultFileName))
	if err != nil || !strings.Contains(string(note), OwnerResetFileNames[1]) {
		t.Fatalf("result file does not name the discarded file: %q (err=%v)", note, err)
	}
	if _, _, err := f.svc.AuthenticateWithTOTP(f.ctx, f.owner.Username, passwords[0], ""); err != nil {
		t.Fatalf("sign-in with the first file's password: %v", err)
	}
	if _, _, err := f.svc.CreateAPIKey(f.ctx, f.owner.ID, "app", []string{"read"}); err != nil {
		t.Fatal(err)
	}

	second := f.svc.ConsumeOwnerResetFile(f.ctx, dir)
	if second.Found || second.Applied {
		t.Fatalf("second start ran the reset again: %+v", second)
	}
	if _, _, err := f.svc.AuthenticateWithTOTP(f.ctx, f.owner.Username, passwords[0], ""); err != nil {
		t.Fatalf("password from the reset stopped working after a restart: %v", err)
	}
	var keys int
	if err := f.dbm.Main.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM api_keys WHERE user_id = ?", f.owner.ID).Scan(&keys); err != nil || keys != 1 {
		t.Fatalf("owner API keys after restart = %d (err=%v), want 1", keys, err)
	}
}
