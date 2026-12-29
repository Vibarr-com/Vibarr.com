package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func caseInsensitiveDir(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, "probe-Case")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	_, err := os.Stat(filepath.Join(dir, "PROBE-CASE"))
	return err == nil
}

func TestImportKeepsNewFileWhenOldPathDiffersOnlyInCase(t *testing.T) {
	dir := t.TempDir()
	if !caseInsensitiveDir(t, dir) {
		t.Skip("needs a case-insensitive file system")
	}
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldRel := "Movies/dune (2024)/dune (2024) - [1080p].mkv"
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'missing', file_path = ? WHERE id = ?", oldRel, m.Slots[0].ID)
		return e
	})

	src := filepath.Join(stageDir, "Dune.2024.1080p.mkv")
	if err := os.WriteFile(src, []byte("new-movie-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := dl.CreateDownload(ctx, "Dune.2024.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d.ID)
		return e
	})
	res, err := imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("import failed: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(res.FinalPath))); err != nil {
		t.Fatalf("imported file %s is gone after the import: %v", res.FinalPath, err)
	}
}

func TestImportRemovesOldFileWhoseNameDiffersOnlyInCaseOnCaseSensitiveDisk(t *testing.T) {
	dir := t.TempDir()
	if caseInsensitiveDir(t, dir) {
		t.Skip("needs a case-sensitive file system")
	}
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldRel := "Movies/dune (2024)/dune (2024) - [1080p].mkv"
	oldAbs := filepath.Join(mediaDir, filepath.FromSlash(oldRel))
	_ = os.MkdirAll(filepath.Dir(oldAbs), 0o755)
	_ = os.WriteFile(oldAbs, []byte("old-movie"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", oldRel, m.Slots[0].ID)
		return e
	})

	src := filepath.Join(stageDir, "Dune.2024.1080p.mkv")
	_ = os.WriteFile(src, []byte("new-movie-payload"), 0o644)
	d, err := dl.CreateDownload(ctx, "Dune.2024.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d.ID)
		return e
	})
	res, err := imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("import failed: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(res.FinalPath))); err != nil {
		t.Fatalf("imported file missing: %v", err)
	}
	if _, err := os.Stat(oldAbs); !os.IsNotExist(err) {
		t.Fatalf("replaced file %s should be removed, stat err=%v", oldRel, err)
	}
}

func TestUpgradeReplacesOwnedFileStoredWithDifferentCase(t *testing.T) {
	dir := t.TempDir()
	if !caseInsensitiveDir(t, dir) {
		t.Skip("needs a case-insensitive file system")
	}
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldRel := "Movies/dune (2024)/dune (2024) - [1080p].mkv"
	oldAbs := filepath.Join(mediaDir, filepath.FromSlash(oldRel))
	_ = os.MkdirAll(filepath.Dir(oldAbs), 0o755)
	_ = os.WriteFile(oldAbs, []byte("old-movie"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", oldRel, m.Slots[0].ID)
		return e
	})

	src := filepath.Join(stageDir, "Dune.2024.1080p.PROPER.mkv")
	_ = os.WriteFile(src, []byte("new-movie-payload"), 0o644)
	d, err := dl.CreateDownload(ctx, "Dune.2024.1080p.PROPER", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d.ID)
		return e
	})
	res, err := imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("upgrade did not import: res=%+v err=%v", res, err)
	}
	got, err := os.ReadFile(filepath.Join(mediaDir, filepath.FromSlash(res.FinalPath)))
	if err != nil || string(got) != "new-movie-payload" {
		t.Fatalf("library file after upgrade = %q, err=%v", got, err)
	}
}

func TestUpgradeKeepsFileSharedUnderAnotherCaseByOtherSlot(t *testing.T) {
	dir := t.TempDir()
	if !caseInsensitiveDir(t, dir) {
		t.Skip("needs a case-insensitive file system")
	}
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}, {Label: "Backup", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldRel := "Movies/dune (2024)/dune (2024) - [1080p].mkv"
	otherRel := "MOVIES/DUNE (2024)/DUNE (2024) - [1080P].mkv"
	oldAbs := filepath.Join(mediaDir, filepath.FromSlash(oldRel))
	_ = os.MkdirAll(filepath.Dir(oldAbs), 0o755)
	_ = os.WriteFile(oldAbs, []byte("old-movie"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", oldRel, m.Slots[0].ID); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", otherRel, m.Slots[1].ID)
		return e
	})

	src := filepath.Join(stageDir, "Dune.2024.1080p.PROPER.mkv")
	_ = os.WriteFile(src, []byte("new-movie-payload"), 0o644)
	d, err := dl.CreateDownload(ctx, "Dune.2024.1080p.PROPER", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d.ID)
		return e
	})
	_, _ = imp.ImportOne(ctx, d.ID, src)
	got, err := os.ReadFile(oldAbs)
	if err != nil || string(got) != "old-movie" {
		t.Fatalf("file shared with another slot was replaced: %q, err=%v", got, err)
	}
}
