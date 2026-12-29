package cleanup_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/library"
)

func TestTrashTitleFilesMovesTheTitlesVideosToTheRecycleBin(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	tid, sid := seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, created)
	other, _ := seedMovieSlot(t, dbm, mediaDir, "Other", "Movies/Other (2010)/Other (2010).mkv", "1080p", "1080p-direct", 1, false, created)

	res, err := svc.TrashTitleFiles(ctx, tid, "movie")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v (%+v)", err, res)
	}
	if res.Moved != 1 || res.Bytes != 16 {
		t.Fatalf("result = %+v, want one 16-byte file moved", res)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the title's file is still in the library: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Movies/Other (2010)/Other (2010).mkv")); err != nil {
		t.Fatalf("another title's file was touched: %v", err)
	}
	trash, _ := svc.ListTrash(ctx)
	if len(trash) != 1 || trash[0].Reason != "title_deleted" || trash[0].OriginalRelPath != rel {
		t.Fatalf("recycle bin = %+v", trash)
	}
	var status string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", sid).Scan(&status)
	if status != "pruned" {
		t.Fatalf("slot status = %q, want pruned", status)
	}

	// The title row is removed next; the file can still come back from the recycle bin.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM titles WHERE id = ?", tid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("restore after the title was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("restore did not put the file back: %v", err)
	}
	_ = other
}

func TestTrashTitleFilesNeverLeavesTheLibraryFolders(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, mediaDir, outside string) string
	}{
		{"parent traversal", func(t *testing.T, mediaDir, outside string) string {
			rel, _ := filepath.Rel(mediaDir, filepath.Join(outside, "keep.mkv"))
			return filepath.ToSlash(rel)
		}},
		{"absolute path", func(t *testing.T, mediaDir, outside string) string {
			return filepath.Join(outside, "keep.mkv")
		}},
		{"symlinked folder", func(t *testing.T, mediaDir, outside string) string {
			if err := os.Symlink(outside, filepath.Join(mediaDir, "Linked")); err != nil {
				t.Skip("symlinks unavailable")
			}
			return "Linked/keep.mkv"
		}},
		{"symlinked file", func(t *testing.T, mediaDir, outside string) string {
			_ = os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755)
			if err := os.Symlink(filepath.Join(outside, "keep.mkv"), filepath.Join(mediaDir, "Movies", "keep.mkv")); err != nil {
				t.Skip("symlinks unavailable")
			}
			return "Movies/keep.mkv"
		}},
		{"recycle bin itself", func(t *testing.T, mediaDir, outside string) string {
			_ = os.MkdirAll(filepath.Join(mediaDir, library.TrashDirName), 0o755)
			_ = os.WriteFile(filepath.Join(mediaDir, library.TrashDirName, "old.mkv"), []byte("x"), 0o644)
			return library.TrashDirName + "/old.mkv"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbm, svc, mediaDir, now := setupCleanupEnv(t)
			ctx := context.Background()
			outside := t.TempDir()
			secret := filepath.Join(outside, "keep.mkv")
			if err := os.WriteFile(secret, []byte("do not touch"), 0o644); err != nil {
				t.Fatal(err)
			}
			created := now.Format("2006-01-02T15:04:05Z")
			tid, _ := seedMovieSlot(t, dbm, mediaDir, "Safe", "Movies/Safe (2010)/Safe (2010).mkv", "1080p", "1080p-direct", 9, false, created)
			bad := tc.setup(t, mediaDir, outside)
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '4K', '4k', 'Standard', 'available', ?, 12, ?, ?)",
					tid, bad, created, created)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			res, err := svc.TrashTitleFiles(ctx, tid, "movie")
			if !errors.Is(err, cleanup.ErrTitleFilesRefused) || len(res.Refused) == 0 {
				t.Fatalf("want a refusal, got %+v %v", res, err)
			}
			if b, rerr := os.ReadFile(secret); rerr != nil || string(b) != "do not touch" {
				t.Fatalf("a file outside the library was touched: %v", rerr)
			}
			if _, serr := os.Stat(filepath.Join(mediaDir, "Movies/Safe (2010)/Safe (2010).mkv")); serr != nil {
				t.Fatalf("nothing may move when any file is refused: %v", serr)
			}
			if trash, _ := svc.ListTrash(ctx); len(trash) != 0 {
				t.Fatalf("recycle bin must stay empty, got %+v", trash)
			}
		})
	}
}

func TestTrashTitleFilesRefusesAnOfflineLibraryFolder(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.Format("2006-01-02T15:04:05Z")
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Gone", "Movies/Gone (2010)/Gone (2010).mkv", "1080p", "1080p-direct", 9, false, created)
	if err := os.RemoveAll(mediaDir); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); !errors.Is(err, cleanup.ErrTitleFilesRefused) {
		t.Fatalf("an unreachable library folder must refuse, got %v", err)
	}
}

func TestTrashTitleFilesUsesTheDefaultLibraryFolderWhenNoneIsSaved(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM settings WHERE namespace = 'general' AND key = 'media_dir'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	svc.SetRootResolver(library.New(dbm, library.Options{MainPath: func(context.Context) string { return mediaDir }}))
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, now.Format("2006-01-02T15:04:05Z"))

	res, err := svc.TrashTitleFiles(ctx, tid, "movie")
	if err != nil || res.Moved != 1 {
		t.Fatalf("TrashTitleFiles = %+v, %v", res, err)
	}
	trash, _ := svc.ListTrash(ctx)
	if len(trash) != 1 {
		t.Fatalf("recycle bin = %+v", trash)
	}
	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("file not restored: %v", err)
	}
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); err != nil {
		t.Fatal(err)
	}
	trash, _ = svc.ListTrash(ctx)
	if _, err := svc.PurgeTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("purge: %v", err)
	}
}

func TestTrashTitleFilesMarksAllCoReferencingEpisodesPruned(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.Format("2006-01-02T15:04:05Z")

	const rel = "TV/TwoPart/Season 01/TwoPart - S01E01-E02.mkv"
	abs := filepath.Join(mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("two-part premiere"), 0o644); err != nil {
		t.Fatal(err)
	}

	var tid int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO titles (media_type, title, year, tmdb_id, created_at, updated_at) VALUES ('tv', 'TwoPart', 2024, 99123, ?, ?)`, created, created)
		if err != nil {
			return err
		}
		tid, _ = res.LastInsertId()
		for ep := 1; ep <= 2; ep++ {
			if _, err := tx.Exec(`INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, ?, 'available', ?, 17, ?, ?)`, tid, ep, rel, created, created); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.TrashTitleFiles(ctx, tid, "tv")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v", err)
	}
	if res.Moved != 1 {
		t.Fatalf("expected 1 moved file, got %+v", res)
	}

	rows, err := dbm.ReadMain().QueryContext(ctx, "SELECT episode_number, status, file_path FROM episodes WHERE title_id = ? ORDER BY episode_number", tid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var ep int
		var status, fp string
		if err := rows.Scan(&ep, &status, &fp); err != nil {
			t.Fatal(err)
		}
		count++
		if status != "pruned" || fp != "" {
			t.Fatalf("ep %d: got status=%q file_path=%q, want pruned and empty", ep, status, fp)
		}
	}
	if count != 2 {
		t.Fatalf("expected 2 episodes, got %d", count)
	}

	// Restoring the single multi-episode recycle-bin item must bring BOTH episodes back to available.
	trash, err := svc.ListTrash(ctx)
	if err != nil || len(trash) != 1 {
		t.Fatalf("ListTrash = %+v, %v", trash, err)
	}
	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}
	rows2, err := dbm.ReadMain().QueryContext(ctx, "SELECT episode_number, status, file_path FROM episodes WHERE title_id = ? ORDER BY episode_number", tid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows2.Close()
	restoredCount := 0
	for rows2.Next() {
		var ep int
		var status, fp string
		if err := rows2.Scan(&ep, &status, &fp); err != nil {
			t.Fatal(err)
		}
		restoredCount++
		if status != "available" || fp != rel {
			t.Fatalf("after restore ep %d: got status=%q file_path=%q, want available and %q", ep, status, fp, rel)
		}
	}
	if restoredCount != 2 {
		t.Fatalf("expected 2 restored episodes, got %d", restoredCount)
	}
}
