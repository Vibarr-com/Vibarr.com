package db

import (
	"context"
	"testing"
	"time"
)

// Trash entries that were restored or purged, leaving-soon entries whose file was deleted and revoked
// app devices are only kept for a while; live entries and "keep" decisions are never touched.
func TestMaintainPrunesOldFinishedTrashLeavingSoonAndRevokedDevices(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-finishedRecordRetention - 24*time.Hour).Format(time.RFC3339)
	recent := now.Add(-finishedRecordRetention + 24*time.Hour).Format(time.RFC3339)
	future := now.Add(30 * 24 * time.Hour).Format(time.RFC3339)

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := m.Main.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	trash := func(name, restored, purged string) {
		exec(`INSERT INTO library_trash (original_rel_path, trash_rel_path, trashed_at, expires_at, restored_at, purged_at)
			VALUES (?, ?, ?, ?, ?, ?)`, name, ".trash/"+name, old, future, restored, purged)
	}
	trash("old-restored", old, "")
	trash("old-purged", "", old)
	trash("recent-purged", "", recent)
	trash("active", "", "")

	soon := func(path, status, updated string) {
		exec(`INSERT INTO cleanup_leaving_soon (rule_id, kind, rel_path, first_flagged_at, delete_after_at, status, updated_at)
			VALUES (1, 'movie', ?, ?, ?, ?, ?)`, path, old, old, status, updated)
	}
	soon("old-deleted", "deleted", old)
	soon("recent-deleted", "deleted", recent)
	soon("old-kept", "kept", old)
	soon("old-pending", "pending", old)

	device := func(hash, revoked string) {
		exec(`INSERT INTO watch_devices (user_id, device_name, token_prefix, token_hash, revoked_at, created_at)
			VALUES (1, 'Phone', 'p', ?, ?, ?)`, hash, revoked, old)
	}
	device("old-revoked", old)
	device("recent-revoked", recent)
	device("active", "")

	rep := m.Maintain(ctx, now)

	if got := countRows(t, m, "SELECT COUNT(*) FROM library_trash"); got != 2 || rep.OldTrashRecordsPruned != 2 {
		t.Errorf("library_trash rows = %d (pruned %d), want 2 left", got, rep.OldTrashRecordsPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM library_trash WHERE original_rel_path = 'active'") != 1 {
		t.Error("an item still in the trash was removed")
	}
	if got := countRows(t, m, "SELECT COUNT(*) FROM cleanup_leaving_soon"); got != 3 || rep.OldLeavingSoonPruned != 1 {
		t.Errorf("cleanup_leaving_soon rows = %d (pruned %d), want 3 left", got, rep.OldLeavingSoonPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM cleanup_leaving_soon WHERE status IN ('kept', 'pending')") != 2 {
		t.Error("a keep decision or a pending entry was removed")
	}
	if got := countRows(t, m, "SELECT COUNT(*) FROM watch_devices"); got != 2 || rep.OldRevokedDevicesPruned != 1 {
		t.Errorf("watch_devices rows = %d (pruned %d), want 2 left", got, rep.OldRevokedDevicesPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM watch_devices WHERE revoked_at = ''") != 1 {
		t.Error("an active device was removed")
	}
}
