package email

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// foreignCiphertext seals plain with the vault key of a different install, so the database under
// test holds a credential its own key cannot read.
func foreignCiphertext(t *testing.T, aad, plain string) string {
	t.Helper()
	dir := t.TempDir()
	other, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open second install: %v", err)
	}
	defer other.Close()
	return other.EncryptSecret(aad, plain)
}

func openEditTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func storedEmailPassword(t *testing.T, dbm *db.Manager) string {
	t.Helper()
	var raw, stored string
	if err := dbm.Main.QueryRow("SELECT value_json FROM settings WHERE namespace = 'email' AND key = 'password'").Scan(&raw); err != nil {
		t.Fatalf("read stored password: %v", err)
	}
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestEditingEmailSettingsKeepsStoredPasswordTheVaultCannotRead(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm, nil)
	orphan := foreignCiphertext(t, "email.password", "password-from-another-install")
	raw, _ := json.Marshal(orphan)
	if _, err := dbm.Main.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('email', 'password', ?, 't')`, string(raw)); err != nil {
		t.Fatal(err)
	}

	fromName := "Renamed"
	if _, err := svc.SaveConfig(ctx, ConfigPatch{FromName: &fromName}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if got := storedEmailPassword(t, dbm); got != orphan {
		t.Fatalf("editing another field destroyed the stored password: %q", got)
	}

	newPassword := "freshly-entered-password"
	if _, err := svc.SaveConfig(ctx, ConfigPatch{Password: &newPassword}); err != nil {
		t.Fatalf("SaveConfig with new password: %v", err)
	}
	if got := dbm.MustDecryptSecret("email.password", storedEmailPassword(t, dbm)); got != newPassword {
		t.Fatalf("re-entered password not saved: %q", got)
	}

	clearIt := true
	if _, err := svc.SaveConfig(ctx, ConfigPatch{ClearPassword: &clearIt}); err != nil {
		t.Fatalf("SaveConfig clear: %v", err)
	}
	if got := storedEmailPassword(t, dbm); got != "" {
		t.Fatalf("clearing the password must still empty it, got %q", got)
	}
}
