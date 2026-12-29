package cleanup_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

// A slot or episode row is created when the title is first wanted, long before its file arrives.
// The "recently added" guard must count from when the file was imported, not from when the row was made.
func TestRecentlyImportedFileProtectedEvenWhenRowIsOld(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -90).Format(time.RFC3339Nano)
	imported := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)

	_, sid := seedMovieSlot(t, dbm, mediaDir, "WantedLongAgo", "Movies/WantedLongAgo.1080p.mkv", "1080p", "1080p-direct", 7001, false, old)
	showID := seedTVEpisode(t, dbm, mediaDir, "OldShow", "TV/OldShow/S01E01.mkv", 7002, old)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE slots SET updated_at = ? WHERE id = ?", imported, sid); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE episodes SET updated_at = ? WHERE title_id = ?", imported, showID)
		return err
	}); err != nil {
		t.Fatalf("mark imported: %v", err)
	}

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:              "Old unwatched",
		MediaScope:        "both",
		MinDaysSinceAdded: 14,
		RequireWatched:    boolPtr(false),
		KeepLastCopy:      boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	_, items, err := svc.Preview(ctx, rule.ID, "manual", 0)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %+v", items)
	}
	for _, it := range items {
		if it.Action != "protected" || it.Reason != "recently_added" {
			t.Errorf("%s %s: action=%q reason=%q, want protected/recently_added (file imported 2 hours ago)", it.TitleName, it.ItemLabel, it.Action, it.Reason)
		}
	}
}

// With "must be watched" off and no minimum age, a file imported minutes ago must still be kept.
func TestFreshImportProtectedWithoutMinimumAge(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -90).Format(time.RFC3339Nano)
	fresh := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)

	seedMovieSlot(t, dbm, mediaDir, "OldMovie", "Movies/OldMovie.1080p.mkv", "1080p", "1080p-direct", 7101, false, old)
	_, sid := seedMovieSlot(t, dbm, mediaDir, "JustImported", "Movies/JustImported.1080p.mkv", "1080p", "1080p-direct", 7102, false, old)
	seedTVEpisode(t, dbm, mediaDir, "NewShow", "TV/NewShow/S01E01.mkv", 7103, fresh)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE slots SET updated_at = ? WHERE id = ?", fresh, sid)
		return err
	}); err != nil {
		t.Fatalf("mark imported: %v", err)
	}

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:           "Everything",
		MediaScope:     "both",
		RequireWatched: boolPtr(false),
		KeepLastCopy:   boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	_, items, err := svc.Preview(ctx, rule.ID, "manual", 0)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	got := map[string]string{}
	for _, it := range items {
		got[it.TitleName] = it.Action + "/" + it.Reason
	}
	if got["OldMovie"] != "would_delete/" {
		t.Errorf("OldMovie: got %q, want would_delete", got["OldMovie"])
	}
	for _, name := range []string{"JustImported", "NewShow"} {
		if got[name] != "protected/recently_added" {
			t.Errorf("%s: got %q, want protected/recently_added", name, got[name])
		}
	}
}
