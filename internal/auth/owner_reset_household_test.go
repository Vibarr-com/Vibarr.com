package auth_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnerResetFileUnenrollsHouseholdBrowsers(t *testing.T) {
	svc, dir, dbm := newRevokeTestService(t)
	enableOwnerResetFile(t, dbm)
	ctx := context.Background()
	if _, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"household_secret", "unrelated"} {
		if _, err := dbm.Main.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('auth', ?, '\"stored\"', '2026-01-01T00:00:00Z')", key,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "reset-owner-password"), []byte("BrandNewPass123!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := svc.ConsumeOwnerResetFile(ctx, dir); !out.Applied {
		t.Fatalf("reset not applied: %s", out.Detail)
	}
	count := func(key string) int {
		var n int
		if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM settings WHERE namespace = 'auth' AND key = ?", key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("household_secret") != 0 {
		t.Error("browsers enrolled before the owner reset can still switch profiles without signing in")
	}
	if count("unrelated") != 1 {
		t.Error("the owner reset removed an unrelated setting")
	}
}
