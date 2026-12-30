package db

import (
	"context"
	"testing"
	"time"
)

// Exchange passes that were used, revoked or left to expire and revoked TV export links are only kept
// for a while; a pass that can still be redeemed and a working link are never touched.
func TestMaintainPrunesOldFinishedExchangePassesAndRevokedExportLinks(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-finishedRecordRetention - 24*time.Hour).Format(time.RFC3339)
	recent := now.Add(-finishedRecordRetention + 24*time.Hour).Format(time.RFC3339)
	future := now.Add(24 * time.Hour).Format(time.RFC3339)

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := m.Main.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	pass := func(hash, expires, used, revoked string) {
		exec(`INSERT INTO exchange_passes (token_hash, verification_code, expires_at, used_at, revoked_at, created_at)
			VALUES (?, '123456', ?, ?, ?, ?)`, hash, expires, used, revoked, old)
	}
	pass("old-used", old, old, "")
	pass("old-revoked", old, "", old)
	pass("old-expired", old, "", "")
	pass("recent-used", recent, recent, "")
	pass("recent-expired", recent, "", "")
	pass("open", future, "", "")

	link := func(hash, revoked string) {
		exec(`INSERT INTO iptv_export_tokens (name, token_prefix, token_hash, revoked_at, created_at)
			VALUES ('Player', 'p', ?, ?, ?)`, hash, revoked, old)
	}
	link("old-revoked", old)
	link("recent-revoked", recent)
	link("working", "")

	rep := m.Maintain(ctx, now)

	if got := countRows(t, m, "SELECT COUNT(*) FROM exchange_passes"); got != 3 || rep.OldExchangePassesPruned != 3 {
		t.Errorf("exchange_passes rows = %d (pruned %d), want 3 left", got, rep.OldExchangePassesPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM exchange_passes WHERE token_hash IN ('open', 'recent-used', 'recent-expired')") != 3 {
		t.Error("a pass that is open or only recently finished was removed")
	}
	if got := countRows(t, m, "SELECT COUNT(*) FROM iptv_export_tokens"); got != 2 || rep.OldRevokedExportLinksPruned != 1 {
		t.Errorf("iptv_export_tokens rows = %d (pruned %d), want 2 left", got, rep.OldRevokedExportLinksPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM iptv_export_tokens WHERE revoked_at = ''") != 1 {
		t.Error("a working export link was removed")
	}

	if again := m.Maintain(ctx, now); again.OldExchangePassesPruned != 0 || again.OldRevokedExportLinksPruned != 0 {
		t.Errorf("second run pruned %d passes and %d links, want 0", again.OldExchangePassesPruned, again.OldRevokedExportLinksPruned)
	}
}
