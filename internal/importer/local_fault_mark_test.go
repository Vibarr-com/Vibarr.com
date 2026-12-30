package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestImporterMarksLocalFaultOnLocalFailureAndNotReleaseFailure(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	dlSvc := downloads.NewService(dbm)

	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Arrival", Year: 2016})
	if err != nil {
		t.Fatal(err)
	}
	localDL, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID},
		"Arrival.2016.1080p.WEB-DL-LOCAL", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	badRelDL, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID},
		"Arrival.2016.1080p.WEB-DL-CORRUPT", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}

	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	_ = os.MkdirAll(stageRoot, 0o755)
	_ = os.MkdirAll(mediaRoot, 0o755)
	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageRoot },
		MediaDir:   func(context.Context) string { return mediaRoot },
	}, Options{StableFor: 0})

	imp.markFailed(ctx, localDL, "failed", "disk full while copying to media folder", false, true)
	imp.markFailed(ctx, badRelDL, "failed", "corrupt media header", true, false)

	var localFlag, badRelFlag int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT local_fault FROM downloads WHERE id = ?", localDL.ID).Scan(&localFlag); err != nil {
		t.Fatalf("query local_fault for local failure: %v", err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT local_fault FROM downloads WHERE id = ?", badRelDL.ID).Scan(&badRelFlag); err != nil {
		t.Fatalf("query local_fault for release failure: %v", err)
	}
	if localFlag != 1 {
		t.Fatalf("local failure local_fault = %d, want 1", localFlag)
	}
	if badRelFlag != 0 {
		t.Fatalf("release failure local_fault = %d, want 0", badRelFlag)
	}
}
