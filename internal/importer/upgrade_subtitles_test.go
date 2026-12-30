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

func TestSameNameUpgradeTakesTheNewReleaseSubtitles(t *testing.T) {
	dir := t.TempDir()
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
	rel := "Movies/Dune (2024)/Dune (2024) - [1080p].mkv"
	abs := filepath.Join(mediaDir, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	_ = os.WriteFile(abs, []byte("old-cut"), 0o644)
	oldSub := filepath.Join(filepath.Dir(abs), "Dune (2024) - [1080p].en.srt")
	_ = os.WriteFile(oldSub, []byte("old timing"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", rel, m.Slots[0].ID)
		return e
	})

	rd := filepath.Join(stageDir, "Dune.2024.PROPER.1080p")
	_ = os.MkdirAll(rd, 0o755)
	_ = os.WriteFile(filepath.Join(rd, "Dune.2024.PROPER.1080p.mkv"), []byte("new-proper-cut"), 0o644)
	_ = os.WriteFile(filepath.Join(rd, "Dune.2024.PROPER.1080p.en.srt"), []byte("new timing"), 0o644)
	d, err := dl.CreateDownload(ctx, "Dune.2024.PROPER.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d.ID)
		return e
	})
	res, err := imp.ImportOne(ctx, d.ID, rd)
	if err != nil || res.Status != "imported" {
		t.Fatalf("upgrade failed: %+v %v", res, err)
	}
	got, _ := os.ReadFile(oldSub)
	if string(got) != "new timing" {
		t.Fatalf("subtitle next to the upgraded video = %q, want the new release's", got)
	}
}
