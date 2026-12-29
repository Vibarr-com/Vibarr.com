package cleanup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
)

// setupDefaultFolderEnv is an install that never saved media_dir: the library answers with mainPath.
func setupDefaultFolderEnv(t *testing.T, mainPath string) (*db.Manager, *cleanup.Service, time.Time) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	svc := cleanup.NewService(dbm)
	svc.SetClock(func() time.Time { return now })
	svc.SetRootResolver(library.New(dbm, library.Options{MainPath: func(context.Context) string { return mainPath }}))
	return dbm, svc, now
}

func liveWatchedRule(t *testing.T, svc *cleanup.Service) cleanup.Rule {
	t.Helper()
	ctx := context.Background()
	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name: "Prune watched", MediaScope: "movie", MinDaysSinceWatched: 30, MinDaysSinceAdded: 7, KeepLastCopy: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatal(err)
	}
	return rule
}

func TestRulesRunOnTheDefaultLibraryFolderWhenNoneIsSaved(t *testing.T) {
	mediaDir := t.TempDir()
	outside := t.TempDir()
	dbm, svc, now := setupDefaultFolderEnv(t, mediaDir)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
	owner := seedUser(t, dbm, "alice", "owner")

	const rel = "Movies/Seen (2024)/Seen (2024).mkv"
	title, _ := seedMovieSlot(t, dbm, mediaDir, "Seen", rel, "1080p Direct", "1080p-direct", 4001, false, old)
	seedWatch(t, dbm, owner, title, rel, 3600, 3600, true, old)
	bystander := filepath.Join(outside, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(bystander), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bystander, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}

	rule := liveWatchedRule(t, svc)
	prev, items, err := svc.Preview(ctx, rule.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Preview on the default library folder: %v", err)
	}
	var would []string
	for _, it := range items {
		if it.Action == "would_delete" {
			would = append(would, it.RelPath)
		}
	}
	if len(would) != 1 || would[0] != rel {
		t.Fatalf("preview lists %v, want exactly %q", would, rel)
	}
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Apply on the default library folder: %v", err)
	}
	if app.Deleted != 1 {
		t.Fatalf("deleted %d, want the one previewed file", app.Deleted)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the previewed file is still in the library: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(mediaDir, library.TrashDirName)); len(entries) != 1 {
		t.Fatalf("the file must land in the default folder's own recycle bin, got %d entries", len(entries))
	}
	if _, err := os.Stat(bystander); err != nil {
		t.Fatalf("a file outside the library folder was touched: %v", err)
	}
}

func TestRulesRefuseADefaultLibraryFolderThatIsTheFilesystemRoot(t *testing.T) {
	_, svc, _ := setupDefaultFolderEnv(t, string(os.PathSeparator))
	rule := liveWatchedRule(t, svc)
	if _, _, err := svc.Preview(context.Background(), rule.ID, "manual", 1); !errors.Is(err, cleanup.ErrMediaDirUnset) {
		t.Fatalf("Preview with the filesystem root as library folder = %v, want ErrMediaDirUnset", err)
	}
}

func TestRulesRefuseASavedRootFolderEvenWhenTheLibraryNamesAnother(t *testing.T) {
	mediaDir := t.TempDir()
	dbm, svc, now := setupDefaultFolderEnv(t, mediaDir)
	ctx := context.Background()
	raw, _ := json.Marshal(string(os.PathSeparator))
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)", string(raw), now.Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rule := liveWatchedRule(t, svc)
	if _, _, err := svc.Preview(ctx, rule.ID, "manual", 1); !errors.Is(err, cleanup.ErrMediaDirUnset) {
		t.Fatalf("Preview with media_dir saved as the filesystem root = %v, want ErrMediaDirUnset", err)
	}
	if _, err := svc.Apply(ctx, rule.ID, 0, "manual", 1); err == nil {
		t.Fatal("Apply ran with media_dir saved as the filesystem root")
	}
}

func TestRulesRefuseARelativeDefaultLibraryFolder(t *testing.T) {
	_, svc, _ := setupDefaultFolderEnv(t, "media")
	rule := liveWatchedRule(t, svc)
	if _, _, err := svc.Preview(context.Background(), rule.ID, "manual", 1); !errors.Is(err, cleanup.ErrMediaDirUnset) {
		t.Fatalf("Preview with a relative library folder = %v, want ErrMediaDirUnset", err)
	}
}
