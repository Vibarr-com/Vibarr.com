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

func TestApplyDeletesOnlyTheFileInItsOwnLibraryFolder(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	nasDir := t.TempDir()
	lib := library.New(dbm, library.Options{MainPath: func(context.Context) string { return mediaDir }})
	svc.SetRootResolver(lib)
	nas, err := lib.AddRoot(ctx, library.AddInput{Path: nasDir, Label: "NAS"})
	if err != nil {
		t.Fatalf("AddRoot: %v", err)
	}

	const rel = "Movies/Twin (2024)/Twin (2024).mkv"
	old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
	owner := seedUser(t, dbm, "alice", "owner")

	mainTitle, _ := seedMovieSlot(t, dbm, mediaDir, "Twin Main", rel, "1080p Direct", "1080p-direct", 2001, true, old)
	nasTitle, nasSlot := seedMovieSlot(t, dbm, nasDir, "Twin NAS", rel, "1080p Direct", "1080p-direct", 2002, false, old)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE slots SET root_id = ? WHERE id = ?", string(nas.ID), nasSlot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AssignTitle(ctx, nasTitle, nas.ID, library.SourceScanner); err != nil {
		t.Fatal(err)
	}
	seedWatch(t, dbm, owner, nasTitle, rel, 3600, 3600, true, old)
	seedWatch(t, dbm, owner, mainTitle, rel, 3600, 3600, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name: "Prune watched", MediaScope: "movie", MinDaysSinceWatched: 30, MinDaysSinceAdded: 7, KeepLastCopy: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatal(err)
	}
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", owner)
	if err != nil {
		t.Fatal(err)
	}
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Deleted != 1 {
		t.Fatalf("deleted %d files, want only the NAS copy", app.Deleted)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("the pinned main-folder file with the same path was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nasDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the NAS file was not moved to its recycle bin")
	}
	trash, err := svc.ListTrash(ctx)
	if err != nil || len(trash) != 1 {
		t.Fatalf("recycle bin = %+v (%v)", trash, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(nasDir, library.TrashDirName)); len(entries) != 1 {
		t.Fatalf("the NAS recycle bin must live on the NAS folder, got %d entries", len(entries))
	}
	if _, err := os.Stat(filepath.Join(mediaDir, library.TrashDirName)); !os.IsNotExist(err) {
		t.Fatalf("a recycle bin was created in the main folder for a NAS file")
	}

	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nasDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("restore did not put the file back on the NAS: %v", err)
	}
	var fp, root string
	if err := dbm.Main.QueryRow("SELECT file_path, COALESCE(root_id, '') FROM slots WHERE id = ?", nasSlot).Scan(&fp, &root); err != nil {
		t.Fatal(err)
	}
	if fp != rel || root != string(nas.ID) {
		t.Fatalf("restored slot = %q in %q", fp, root)
	}
}

func TestApplyRefusesAnEmptyAdditionalFolder(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	nasDir := t.TempDir()
	lib := library.New(dbm, library.Options{MainPath: func(context.Context) string { return mediaDir }})
	svc.SetRootResolver(lib)
	nas, err := lib.AddRoot(ctx, library.AddInput{Path: nasDir, Label: "NAS"})
	if err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, 0, -60).Format("2006-01-02T15:04:05Z")
	owner := seedUser(t, dbm, "alice", "owner")
	_, _ = seedMovieSlot(t, dbm, mediaDir, "Keeps Main Online", "Movies/Keep/keep.mkv", "1080p Direct", "1080p-direct", 3001, true, old)
	nasTitle, nasSlot := seedMovieSlot(t, dbm, nasDir, "On NAS", "Movies/Gone/gone.mkv", "1080p Direct", "1080p-direct", 3002, false, old)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE slots SET root_id = ? WHERE id = ?", string(nas.ID), nasSlot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedWatch(t, dbm, owner, nasTitle, "Movies/Gone/gone.mkv", 3600, 3600, true, old)
	if err := os.RemoveAll(nasDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(nasDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rule, _ := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name: "Prune watched", MediaScope: "movie", MinDaysSinceWatched: 30, MinDaysSinceAdded: 7, KeepLastCopy: boolPtr(false),
	})
	_, _ = svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true})
	prev, _, _ := svc.Preview(ctx, rule.ID, "manual", owner)
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", owner)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Deleted != 0 {
		t.Fatalf("an unmounted folder's files were pruned: %+v", app)
	}
	var status, fp string
	_ = dbm.Main.QueryRow("SELECT status, file_path FROM slots WHERE title_id = ?", nasTitle).Scan(&status, &fp)
	if status != "available" || fp == "" {
		t.Fatalf("slot of an offline folder changed: status=%q path=%q", status, fp)
	}
}
