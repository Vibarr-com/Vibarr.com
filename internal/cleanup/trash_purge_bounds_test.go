package cleanup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
)

func insertExpiredTrashRow(t *testing.T, dbm *db.Manager, trashRel string, now time.Time) int64 {
	t.Helper()
	var id int64
	past := now.AddDate(0, 0, -1).Format(time.RFC3339)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at)
			VALUES ('Movies/X/x.mkv', ?, 0, 0, 'movie', 'X', 16, 'cleanup', 0, ?, ?) RETURNING id`, trashRel, past, past).Scan(&id)
	}); err != nil {
		t.Fatalf("insert recycle bin row: %v", err)
	}
	return id
}

func writeFileAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func activeTrashRows(t *testing.T, dbm *db.Manager) int {
	t.Helper()
	var n int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM library_trash WHERE restored_at = '' AND purged_at = ''").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPurgeRemovesOnlyFilesDirectlyInsideTheRecycleBin(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "outside.mkv")
	inLibrary := filepath.Join(mediaDir, "Movies", "Keep", "keep.mkv")
	nested := filepath.Join(mediaDir, library.TrashDirName, "sub", "nested.mkv")
	folder := filepath.Join(mediaDir, library.TrashDirName, "afolder", "inside.mkv")
	for _, p := range []string{outside, inLibrary, nested, folder} {
		writeFileAt(t, p)
	}
	rels := []string{
		library.TrashDirName + "/../Movies/Keep/keep.mkv",
		"Movies/Keep/keep.mkv",
		"../" + filepath.Base(filepath.Dir(outside)) + "/outside.mkv",
		filepath.ToSlash(outside),
		library.TrashDirName + "/sub/nested.mkv",
		library.TrashDirName + "/afolder",
		library.TrashDirName + "/..",
		library.TrashDirName + "/",
		library.TrashDirName,
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(mediaDir, library.TrashDirName, "link.mkv")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		rels = append(rels, library.TrashDirName+"/link.mkv")
	}
	for _, rel := range rels {
		insertExpiredTrashRow(t, dbm, rel, now)
	}

	n, freed, err := svc.PurgeExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("PurgeExpiredTrash: %v", err)
	}
	if n != 0 || freed != 0 {
		t.Fatalf("purged %d entries (%d bytes) from rows that point outside the recycle bin", n, freed)
	}
	for _, p := range []string{outside, inLibrary, nested, folder} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("purge touched %s: %v", p, err)
		}
	}
	if got := activeTrashRows(t, dbm); got != len(rels) {
		t.Fatalf("%d of %d refused rows were marked done", len(rels)-got, len(rels))
	}
}

func TestPurgeRefusesARecycleBinFolderThatIsALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	elsewhere := t.TempDir()
	victim := filepath.Join(elsewhere, "victim.mkv")
	writeFileAt(t, victim)
	writeFileAt(t, filepath.Join(mediaDir, "Movies", "Keep", "keep.mkv"))
	if err := os.Symlink(elsewhere, filepath.Join(mediaDir, library.TrashDirName)); err != nil {
		t.Fatal(err)
	}
	insertExpiredTrashRow(t, dbm, library.TrashDirName+"/victim.mkv", now)

	if n, _, _ := svc.PurgeExpiredTrash(context.Background()); n != 0 {
		t.Fatalf("purged %d entries through a linked recycle bin folder", n)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("a file outside the library was removed through a linked recycle bin: %v", err)
	}
}

func TestPurgeKeepsEntriesWhenTheLibraryFolderLooksEmpty(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, created)
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("UPDATE library_trash SET expires_at = ?", now.AddDate(0, 0, -1).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// The share goes offline: its mount point is an empty folder.
	parked := filepath.Join(t.TempDir(), "share")
	if err := os.Rename(mediaDir, parked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := svc.PurgeExpiredTrash(ctx); n != 0 {
		t.Fatalf("purge counted %d entries as removed while the folder was offline", n)
	}
	if got := activeTrashRows(t, dbm); got != 1 {
		t.Fatalf("the recycle bin entry was closed while its folder was offline")
	}

	// Back online: the entry is still there to purge.
	if err := os.Remove(mediaDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(parked, mediaDir); err != nil {
		t.Fatal(err)
	}
	n, freed, err := svc.PurgeExpiredTrash(ctx)
	if err != nil || n != 1 || freed == 0 {
		t.Fatalf("purge after the folder came back = %d entries, %d bytes, %v", n, freed, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(mediaDir, library.TrashDirName)); len(entries) != 0 {
		t.Fatalf("the expired file is still in the recycle bin")
	}
}

func TestPurgeRefusesALibraryFolderSetToTheFilesystemRoot(t *testing.T) {
	dbm, svc, _, now := setupCleanupEnv(t)
	ctx := context.Background()
	raw, _ := json.Marshal(string(os.PathSeparator))
	if _, err := dbm.Main.Exec("UPDATE settings SET value_json = ? WHERE namespace = 'general' AND key = 'media_dir'", string(raw)); err != nil {
		t.Fatal(err)
	}
	id := insertExpiredTrashRow(t, dbm, library.TrashDirName+"/x.mkv", now)
	if _, err := svc.PurgeTrashItem(ctx, id); err == nil {
		t.Fatal("purge ran with the library folder set to the filesystem root")
	}
	if n, _, _ := svc.PurgeExpiredTrash(ctx); n != 0 {
		t.Fatalf("purged %d entries with the library folder set to the filesystem root", n)
	}
	if got := activeTrashRows(t, dbm); got != 1 {
		t.Fatal("the entry was closed without its file being checked")
	}
}

func TestPurgeReachesExpiredEntriesBehindManyThatCannotBePurged(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		past := now.AddDate(0, 0, -1).Format(time.RFC3339)
		for i := 0; i < 250; i++ {
			if _, err := tx.Exec(`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at)
				VALUES ('Movies/X/x.mkv', ?, 0, 0, 'movie', 'X', 16, 'cleanup', 0, ?, ?)`, fmt.Sprintf("Movies/X/x%d.mkv", i), past, past); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	created := now.AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	const rel = "Movies/Sintel (2010)/Sintel (2010).mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Sintel", rel, "1080p", "1080p-direct", 45745, false, created)
	if _, err := svc.TrashTitleFiles(ctx, tid, "movie"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("UPDATE library_trash SET expires_at = ? WHERE reason = 'title_deleted'", now.AddDate(0, 0, -1).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	n, _, err := svc.PurgeExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("PurgeExpiredTrash: %v", err)
	}
	if n != 1 {
		t.Fatalf("purged %d entries, want the one expired file behind 250 entries that cannot be purged", n)
	}
	if entries, _ := os.ReadDir(filepath.Join(mediaDir, library.TrashDirName)); len(entries) != 0 {
		t.Fatalf("the expired file is still in the recycle bin")
	}
}
