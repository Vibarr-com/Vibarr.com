package db

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func putSetting(t *testing.T, m *Manager, ns, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Main.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, '2026-12-01T00:00:00Z')", ns, key, string(raw)); err != nil {
		t.Fatal(err)
	}
}

func exportCopy(t *testing.T, m *Manager) string {
	t.Helper()
	dir := t.TempDir()
	name, _, err := m.CreateVerifiedBackup(context.Background(), dir, "export")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

func TestRestoreDropsHouseholdEnrolmentKey(t *testing.T) {
	m, err := openVaultTestDB(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	putSetting(t, m, "auth", "household_secret", m.EncryptSecret("auth.household_secret", "old signing key"))
	putSetting(t, m, "auth", "unrelated", "kept")
	snap := exportCopy(t, m)

	if err := PrepareStagedRestoreSnapshot(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	conn := openReadOnlyForTest(t, snap)
	defer conn.Close()
	var secrets, unrelated int
	if err := conn.QueryRow("SELECT COALESCE(SUM(key = 'household_secret'), 0), COALESCE(SUM(key = 'unrelated'), 0) FROM settings WHERE namespace = 'auth'").Scan(&secrets, &unrelated); err != nil {
		t.Fatal(err)
	}
	if secrets != 0 || unrelated != 1 {
		t.Fatalf("household keys left = %d (want 0), unrelated settings left = %d (want 1)", secrets, unrelated)
	}
}
