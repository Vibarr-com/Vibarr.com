package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/library"
)

func TestKeepLastCopyCountsOnlyCopiesThatAreOnDisk(t *testing.T) {
	for _, tc := range []struct {
		name        string
		driveOnline bool
		copyThere   bool
		wantDeleted int
	}{
		{"second drive unplugged", false, false, 0},
		{"second drive online without the file", true, false, 0},
		{"second copy readable", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbm, svc, mediaDir, now := setupCleanupEnv(t)
			ctx := context.Background()
			secondDir := t.TempDir()
			lib := library.New(dbm, library.Options{MainPath: func(context.Context) string { return mediaDir }})
			svc.SetRootResolver(lib)
			second, err := lib.AddRoot(ctx, library.AddInput{Path: secondDir, Label: "Second"})
			if err != nil {
				t.Fatal(err)
			}
			old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
			owner := seedUser(t, dbm, "alice", "owner")
			const rel1080, rel4K = "Movies/Sample/sample.1080p.mkv", "Movies/Sample/sample.2160p.mkv"
			titleID, _ := seedMovieSlot(t, dbm, mediaDir, "Sample", rel1080, "1080p Direct", "1080p-direct", 5001, false, old)
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, measured_quality, root_id, created_at, updated_at) VALUES (?, '4K', '2160p', 'Standard', 'available', ?, 16, '2160p', ?, ?, ?)",
					titleID, rel4K, string(second.ID), old, old)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			write := func(rel string) {
				full := filepath.Join(secondDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("0123456789abcdef"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.driveOnline {
				write("Movies/Other/other.mkv")
			}
			if tc.copyThere {
				write(rel4K)
			}
			seedWatch(t, dbm, owner, titleID, rel1080, 3600, 3600, true, old)

			rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
				Name: "Prune watched", MediaScope: "movie", MinDaysSinceWatched: 30, MinDaysSinceAdded: 7, KeepLastCopy: boolPtr(true),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
				t.Fatal(err)
			}
			prev, _, err := svc.Preview(ctx, rule.ID, "manual", owner)
			if err != nil || prev.Candidates != 1 {
				t.Fatalf("Preview = %+v (%v), want the 1080p file as the one candidate", prev, err)
			}
			run, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if run.Deleted != tc.wantDeleted {
				t.Fatalf("moved %d files to the recycle bin, want %d", run.Deleted, tc.wantDeleted)
			}
			_, serr := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel1080)))
			if tc.wantDeleted > 0 {
				if !os.IsNotExist(serr) {
					t.Fatal("the file is still there although another copy is on disk")
				}
				return
			}
			if serr != nil {
				t.Fatalf("the only copy on disk is gone: %v", serr)
			}
			if kept, err := svc.ListRunItems(ctx, run.ID, "protected"); err != nil || len(kept) == 0 || kept[0].Reason != "last_copy" {
				t.Fatalf("run items = %+v (%v), want last_copy", kept, err)
			}
		})
	}
}
