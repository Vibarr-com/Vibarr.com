package importer

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

// leftoverCopySetup imports once, then turns the placed file into a separate copy and forgets the
// import, as if the process died after copying into the library but before recording it.
func leftoverCopySetup(t *testing.T, leftover []byte) (*Service, int64, string, string) {
	t.Helper()
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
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
	slotID := m.Slots[0].ID
	src := filepath.Join(stageDir, "Dune.2024.1080p.mkv")
	if err := os.WriteFile(src, []byte("movie-payload-0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	newDownload := func() int64 {
		d, err := dl.CreateDownload(ctx, "Dune.2024.1080p", "usenet")
		if err != nil {
			t.Fatal(err)
		}
		_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, slotID, d.ID)
			return e
		})
		return d.ID
	}
	res, err := imp.ImportOne(ctx, newDownload(), src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("first import: res=%+v err=%v", res, err)
	}
	dstAbs := filepath.Join(mediaDir, filepath.FromSlash(res.FinalPath))
	_ = os.Remove(dstAbs)
	if err := os.WriteFile(dstAbs, leftover, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'missing', file_path = '' WHERE id = ?", slotID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return imp, newDownload(), src, dstAbs
}

func TestImportAdoptsIdenticalUnrecordedCopy(t *testing.T) {
	imp, id, src, dstAbs := leftoverCopySetup(t, []byte("movie-payload-0123456789"))
	res, err := imp.ImportOne(context.Background(), id, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("identical leftover copy should be adopted: res=%+v err=%v", res, err)
	}
	if got, _ := os.ReadFile(dstAbs); string(got) != "movie-payload-0123456789" {
		t.Fatalf("library file = %q", got)
	}
}

func TestImportRefusesDifferentUnrecordedFileOfSameSize(t *testing.T) {
	imp, id, src, dstAbs := leftoverCopySetup(t, []byte("other-payload-0123456789"))
	res, err := imp.ImportOne(context.Background(), id, src)
	if !errors.Is(err, ErrTargetExists) {
		t.Fatalf("a different file at the target must not be adopted: res=%+v err=%v", res, err)
	}
	if got, _ := os.ReadFile(dstAbs); string(got) != "other-payload-0123456789" {
		t.Fatalf("foreign file changed: %q", got)
	}
}
