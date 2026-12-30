package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedDupMovie(t *testing.T, dbtx interface {
	WriteMain(context.Context, func(*sql.Tx) error) error
}, title string, year int, rel, ts string) {
	t.Helper()
	ctx := context.Background()
	if err := dbtx.WriteMain(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', ?, ?, ?, ?, ?) RETURNING id",
			1000+year, title, year, ts, ts).Scan(&id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO slots (title_id, label, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 'HD', 'available', ?, 100, ?, ?)",
			id, rel, ts, ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuditDuplicatesListsCaseVariantLibraryFileOnce(t *testing.T) {
	dbm, _, svc, mainDir, _, fixedNow := setupDuplicateTestEnv(t)
	old := fixedNow.Add(-72 * time.Hour)
	ts := old.Format(time.RFC3339Nano)

	writeAgedVideo(t, mainDir, "Movies/Heat (1995)/Heat.1995.1080p.BluRay.mkv", 4000, old)
	writeAgedVideo(t, mainDir, "Movies/Other (2001)/Other.2001.1080p.BluRay.mkv", 4100, old)
	if _, err := os.Stat(filepath.Join(mainDir, "movies/heat (1995)/heat.1995.1080p.bluray.mkv")); err != nil {
		t.Skip("file system is case-sensitive")
	}
	seedDupMovie(t, dbm, "Heat", 1995, "movies/heat (1995)/heat.1995.1080p.bluray.mkv", ts)

	rep, err := svc.AuditDuplicates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range rep.Groups {
		if strings.EqualFold(g.TitleName, "Heat") {
			t.Fatalf("the only copy of a library movie is listed as a %s group with %d files", g.Category, len(g.Files))
		}
	}
	if rep.HardlinkGroupCount != 0 || rep.DuplicateGroupCount != 0 {
		t.Fatalf("hardlink groups = %d, duplicate groups = %d, want 0", rep.HardlinkGroupCount, rep.DuplicateGroupCount)
	}
}
