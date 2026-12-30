package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestCleanupTVProfileFilteringUsesTitlesProfile(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	seedTV := func(title, profile, rel string) int64 {
		abs := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		var tid int64
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO titles (media_type, title, year, tmdb_id, profile, created_at, updated_at) VALUES ('tv', ?, 2024, 0, ?, ?, ?) RETURNING id",
				title, profile, old, old,
			).Scan(&tid); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, 1, 1, 'available', ?, 4096, '1080p', ?, ?)",
				tid, rel, old, old,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		seedWatch(t, dbm, uA, tid, rel, 2400, 2400, true, old)
		return tid
	}

	seedTV("Custom Show", "anime-1080p", "TV/Custom Show/Season 01/Custom.Show.S01E01.mkv")
	seedTV("Standard Show", "1080p-direct", "TV/Standard Show/Season 01/Standard.Show.S01E01.mkv")

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Anime profile TV cleanup",
		MediaScope:          "tv",
		MatchProfilesCSV:    "anime-1080p",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(false),
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	prev, items, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 1 {
		t.Fatalf("expected exactly 1 TV candidate matching anime-1080p profile, got %d (%+v)", prev.Candidates, items)
	}
	for _, it := range items {
		if it.Action == "would_delete" && it.TitleName != "Custom Show" {
			t.Fatalf("expected Custom Show as candidate, got %+v", it)
		}
	}
}

func TestRestoreTrashRefusesSymlinkedParentEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test is unix-only")
	}
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	rel := "Movies/EscapeTest (2024)/EscapeTest.mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "EscapeTest", rel, "1080p", "1080p-direct", 7201, false, old)
	seedWatch(t, dbm, uA, tid, rel, 5400, 5400, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Escape test",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatal(err)
	}
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA); err != nil {
		t.Fatal(err)
	}
	trash, err := svc.ListTrash(ctx)
	if err != nil || len(trash) != 1 {
		t.Fatalf("expected 1 trash item, got %d err=%v", len(trash), err)
	}

	outside := t.TempDir()
	movieDir := filepath.Join(mediaDir, "Movies", "EscapeTest (2024)")
	_ = os.RemoveAll(movieDir)
	if err := os.Symlink(outside, movieDir); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err == nil {
		t.Fatalf("expected RestoreTrashItem to refuse restoring through symlinked parent outside library root")
	}
	if _, err := os.Stat(filepath.Join(outside, "EscapeTest.mkv")); !os.IsNotExist(err) {
		t.Fatalf("file must never be restored outside library root")
	}
}
