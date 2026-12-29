package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func openMaintenanceTestDB(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func countRows(t *testing.T, m *Manager, query string, args ...any) int {
	t.Helper()
	var n int
	if err := m.Main.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Finished downloads are history: once older than the retention window they are pruned. Downloads that
// are still in flight are never touched, however old.
func TestMaintainPrunesOldFinishedDownloadsAndKeepsActiveOnes(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-downloadHistoryRetention - 24*time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-downloadHistoryRetention + 24*time.Hour).Format(time.RFC3339Nano)

	insert := func(title, state, ts string) {
		t.Helper()
		if _, err := m.Main.ExecContext(ctx,
			"INSERT INTO downloads (release_title, state, created_at, updated_at) VALUES (?, ?, ?, ?)", title, state, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{"imported", "failed", "blocked"} {
		insert("Old."+state, state, old)
		insert("Recent."+state, state, recent)
	}
	for _, state := range []string{"grabbed", "downloading", "completed", "stable", "unpacked"} {
		insert("Old.Active."+state, state, old)
	}

	rep := m.Maintain(ctx, now)
	if rep.OldDownloadsPruned != 3 {
		t.Errorf("OldDownloadsPruned = %d, want 3", rep.OldDownloadsPruned)
	}
	if n := countRows(t, m, "SELECT COUNT(*) FROM downloads WHERE release_title LIKE 'Old.%' AND state IN ('imported','failed','blocked')"); n != 0 {
		t.Errorf("%d finished downloads older than the retention window survived", n)
	}
	if n := countRows(t, m, "SELECT COUNT(*) FROM downloads WHERE release_title LIKE 'Recent.%'"); n != 3 {
		t.Errorf("finished downloads inside the retention window: %d left, want 3", n)
	}
	if n := countRows(t, m, "SELECT COUNT(*) FROM downloads WHERE release_title LIKE 'Old.Active.%'"); n != 5 {
		t.Errorf("in-flight downloads: %d left, want 5 (never pruned)", n)
	}
}

func TestMaintainExpiresOldBlocklistEntries(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for title, age := range map[string]time.Duration{
		"Expired.Release": blocklistRetention + 24*time.Hour,
		"Recent.Release":  blocklistRetention - 24*time.Hour,
	} {
		if _, err := m.Main.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, created_at) VALUES (?, ?)", title, now.Add(-age).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}

	rep := m.Maintain(ctx, now)
	if rep.OldBlocklistPruned != 1 {
		t.Errorf("OldBlocklistPruned = %d, want 1", rep.OldBlocklistPruned)
	}
	if n := countRows(t, m, "SELECT COUNT(*) FROM release_blocklist WHERE release_title = 'Recent.Release'"); n != 1 {
		t.Error("a blocklist entry inside the retention window was removed")
	}
	if n := countRows(t, m, "SELECT COUNT(*) FROM release_blocklist WHERE release_title = 'Expired.Release'"); n != 0 {
		t.Error("a blocklist entry older than the retention window survived")
	}
}

// Above the row cap the oldest rows go first even when none is older than the retention window, and
// rows excluded by the filter never count against the cap.
func TestAgedOrExcessRowIDsEnforcesRowCapOldestFirst(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ts := now.Add(-time.Hour).Format(time.RFC3339Nano)
	for i := 0; i < 10; i++ {
		state := "imported"
		if i < 2 {
			state = "downloading"
		}
		if _, err := m.Main.ExecContext(ctx,
			"INSERT INTO downloads (release_title, state, created_at, updated_at) VALUES ('r', ?, ?, ?)", state, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	ids := agedOrExcessRowIDs(ctx, m.Main, "downloads", "updated_at", "state IN "+terminalDownloadStatesSQL, now.Add(-downloadHistoryRetention), 5)
	want := []int64{3, 4, 5}
	if len(ids) != len(want) {
		t.Fatalf("got ids %v, want %v (8 finished rows, cap 5: the 3 oldest finished rows)", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("got ids %v, want %v", ids, want)
		}
	}
	if ids := agedOrExcessRowIDs(ctx, m.Main, "downloads", "updated_at", "state IN "+terminalDownloadStatesSQL, now.Add(-downloadHistoryRetention), 8); len(ids) != 0 {
		t.Fatalf("at the cap nothing is pruned, got %v", ids)
	}
}
