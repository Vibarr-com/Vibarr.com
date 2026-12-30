package importer

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestInPlaceUpgradeReplacementAndUnownedProtection(t *testing.T) {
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
	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	// 1. Movie slot same-extension upgrade (.mkv -> .mkv) replaces owned file atomically.
	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	relMovie := "Movies/Dune (2024)/Dune (2024) - [1080p].mkv"
	absMovie := filepath.Join(mediaDir, filepath.FromSlash(relMovie))
	_ = os.MkdirAll(filepath.Dir(absMovie), 0o755)
	_ = os.WriteFile(absMovie, []byte("old-1080p-rip"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 13 WHERE id = ?", relMovie, m.Slots[0].ID)
		return e
	})

	newStage := filepath.Join(stageDir, "Dune.2024.PROPER.1080p.mkv")
	newData := []byte("new-proper-1080p-bluray-payload")
	_ = os.WriteFile(newStage, newData, 0o644)

	d1, err := dl.CreateDownload(ctx, "Dune.2024.PROPER.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, d1.ID)
		return e
	})

	res1, err := imp.ImportOne(ctx, d1.ID, newStage)
	if err != nil || res1.Status != "imported" {
		t.Fatalf("same-extension slot upgrade failed: res=%+v err=%v", res1, err)
	}
	gotBytes, err := os.ReadFile(absMovie)
	if err != nil || !bytes.Equal(gotBytes, newData) {
		t.Fatalf("upgraded movie content mismatch: got=%q err=%v", string(gotBytes), err)
	}

	// 2. Episode cross-extension upgrade (.mp4 -> .mkv) replaces DB path AND removes obsolete .mp4.
	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}
	oldRelEp := "TV/Severance/Season 01/Severance - S01E01.mp4"
	oldAbsEp := filepath.Join(mediaDir, filepath.FromSlash(oldRelEp))
	_ = os.MkdirAll(filepath.Dir(oldAbsEp), 0o755)
	_ = os.WriteFile(oldAbsEp, []byte("old-mp4"), 0o644)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = 7 WHERE id = ?", oldRelEp, ser.Episodes[0].ID)
		return e
	})

	epStage := filepath.Join(stageDir, "Severance.S01E01.PROPER.1080p.mkv")
	_ = os.WriteFile(epStage, []byte("upgraded-mkv-episode"), 0o644)
	d2, err := dl.CreateDownload(ctx, "Severance.S01E01.PROPER.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[0].ID, d2.ID)
		return e
	})
	res2, err := imp.ImportOne(ctx, d2.ID, epStage)
	if err != nil || res2.Status != "imported" {
		t.Fatalf("cross-extension episode upgrade failed: res=%+v err=%v", res2, err)
	}
	if _, err := os.Stat(oldAbsEp); !os.IsNotExist(err) {
		t.Fatalf("expected obsolete .mp4 to be cleaned up after .mkv upgrade, stat err=%v", err)
	}

	// 3. Unowned pre-existing file at destination MUST still return ErrTargetExists (never clobber!).
	unownedAbs := filepath.Join(mediaDir, "TV", "Severance", "Season 01", "Severance - S01E02.mkv")
	_ = os.WriteFile(unownedAbs, []byte("precious-unowned-file"), 0o644)
	ep2Stage := filepath.Join(stageDir, "Severance.S01E02.1080p.mkv")
	_ = os.WriteFile(ep2Stage, []byte("incoming-overwrite-attempt"), 0o644)
	d3, err := dl.CreateDownload(ctx, "Severance.S01E02.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[1].ID, d3.ID)
		return e
	})
	_, err3 := imp.ImportOne(ctx, d3.ID, ep2Stage)
	if !errors.Is(err3, ErrTargetExists) {
		t.Fatalf("expected ErrTargetExists on unowned destination, got %v", err3)
	}
	stillThere, _ := os.ReadFile(unownedAbs)
	if string(stillThere) != "precious-unowned-file" {
		t.Fatalf("unowned file was clobbered: %q", string(stillThere))
	}
}
