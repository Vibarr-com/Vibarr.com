package cleanup_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrashTitleFilesKeepsAFileAnotherTitleStillRecords(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	const own = "Movies/Sintel (2010)/Sintel (2010) extra.mkv"
	dup, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel duplicate", rel, "1080p", "1080p-direct", 0, false, created)
	_, keptSlot := seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, created)
	full := filepath.Join(mediaDir, filepath.FromSlash(own))
	if err := os.WriteFile(full, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 'Extra', '1080p-direct', 'Extended', 'available', ?, 16, ?, ?)", dup, own, created, created); err != nil {
		t.Fatal(err)
	}

	res, err := svc.TrashTitleFiles(ctx, dup, "movie")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v (%+v)", err, res)
	}
	if res.Moved != 1 || res.Shared != 1 {
		t.Fatalf("result = %+v, want the title's own file moved and the shared one kept", res)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("a file another title still records was removed: %v", err)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("the title's own file is still in the library: %v", err)
	}
	var status string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", keptSlot).Scan(&status)
	if status != "available" {
		t.Fatalf("the other title's slot = %q, want available", status)
	}
	if trash, _ := svc.ListTrash(ctx); len(trash) != 1 || trash[0].OriginalRelPath != own {
		t.Fatalf("recycle bin = %+v, want only the title's own file", trash)
	}
}

func TestTrashTitleFilesKeepsAFileAnotherTitleRecordsUnderAnotherCase(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	if !caseInsensitiveDir(t, mediaDir) {
		t.Skip("the test folder tells names apart by case")
	}
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, created)
	dup, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel duplicate", strings.ToLower(rel), "1080p", "1080p-direct", 0, false, created)

	res, err := svc.TrashTitleFiles(ctx, dup, "movie")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v (%+v)", err, res)
	}
	if res.Moved != 0 || res.Shared != 1 {
		t.Fatalf("result = %+v, want nothing moved", res)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("a file another title records under another case was removed: %v", err)
	}
}

func TestTrashTitleFilesMovesAFileOnlyItsOwnRowsShare(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "TV/Show/Show - S01E01-E02.mkv"
	tid := seedTVEpisode(t, dbm, mediaDir, "Show", rel, 7001, created)
	if _, err := dbm.Main.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 2, 'available', ?, 16, ?, ?)", tid, rel, created, created); err != nil {
		t.Fatal(err)
	}
	res, err := svc.TrashTitleFiles(ctx, tid, "tv")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v (%+v)", err, res)
	}
	if res.Moved != 1 || res.Shared != 0 {
		t.Fatalf("result = %+v, want the two-episode file moved once", res)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the title's file is still in the library: %v", err)
	}
}
