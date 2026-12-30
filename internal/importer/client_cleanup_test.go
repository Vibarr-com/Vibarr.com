package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

// After a built-in Usenet download is imported, the job must leave the built-in history and its
// folder must leave Staging, while a folder that another program put there stays.
func TestSweepRemovesAnImportedJobFromTheClientAndItsFolder(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	jobDir := filepath.Join(stageDir, "Fresh.2021.1080p")
	foreignDir := filepath.Join(stageDir, "Someone.Elses.Job.2020")
	for _, d := range []string{jobDir, foreignDir, mediaDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jobFile := filepath.Join(jobDir, "Fresh.2021.1080p.mkv")
	foreignFile := filepath.Join(foreignDir, "other.mkv")
	for _, f := range []string{jobFile, foreignFile} {
		if err := os.WriteFile(f, make([]byte, 8192), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_fresh0000001", Name: "Fresh.2021.1080p", OutputPath: jobDir, SizeBytes: 8192})
	fresh, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{Title: "Fresh", Year: 2021, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dl.CreateDownload(ctx, "Fresh.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_fresh0000001' WHERE id = ?",
			fresh.ID, fresh.Slots[0].ID, client.ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{Now: func() time.Time { return clock }})

	rep, err := imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("the download must import: %+v err=%v", rep, err)
	}
	assertJobGone(t, dl, stageDir, "vibarr_nzb_fresh0000001")
	if _, err := os.Lstat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("the imported job's folder must be gone from Staging (err=%v)", err)
	}
	if _, err := os.Lstat(foreignFile); err != nil {
		t.Fatalf("another program's finished download must stay: %v", err)
	}
	var finalPath string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE id = ?", fresh.Slots[0].ID).Scan(&finalPath); err != nil || finalPath == "" {
		t.Fatalf("the movie must have its file recorded: %q err=%v", finalPath, err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(finalPath))); err != nil {
		t.Fatalf("the imported file must be in the library: %v", err)
	}
}

// A download imported by hand must also leave the built-in history and Staging: once it is
// imported the sweep no longer looks at it, so nothing else would remove the job.
func TestImportByHandRemovesTheJobFromTheBuiltInDownloader(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	jobDir := filepath.Join(stageDir, "Fresh.2021.1080p")
	for _, d := range []string{jobDir, mediaDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jobFile := filepath.Join(jobDir, "Fresh.2021.1080p.mkv")
	if err := os.WriteFile(jobFile, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	ctx := context.Background()
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_fresh0000001", Name: "Fresh.2021.1080p", OutputPath: jobDir, SizeBytes: 8192})
	fresh, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{Title: "Fresh", Year: 2021, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dl.CreateDownload(ctx, "Fresh.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_fresh0000001' WHERE id = ?",
			fresh.ID, fresh.Slots[0].ID, client.ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{})

	res, err := imp.ImportByHand(ctx, item.ID, jobFile)
	if err != nil || res.Status != "imported" {
		t.Fatalf("the download must import: %+v err=%v", res, err)
	}
	assertJobGone(t, dl, stageDir, "vibarr_nzb_fresh0000001")
	if _, err := os.Lstat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("the imported job's folder must be gone from Staging (err=%v)", err)
	}
}

func assertJobGone(t *testing.T, dl *downloads.Service, stageDir, extID string) {
	t.Helper()
	finished, _ := dl.PollCompleted(context.Background())
	for _, c := range finished {
		if c.ExternalID == extID {
			t.Fatalf("the built-in history still lists %s after import", extID)
		}
	}
	if _, err := os.Stat(filepath.Join(stageDir, ".vibarr-usenet", extID+".done.json")); !os.IsNotExist(err) {
		t.Fatalf("the stored outcome of %s must be removed (err=%v)", extID, err)
	}
}

func assertJobKept(t *testing.T, dl *downloads.Service, extID string) {
	t.Helper()
	finished, _ := dl.PollCompleted(context.Background())
	for _, c := range finished {
		if c.ExternalID == extID {
			return
		}
	}
	t.Fatalf("the built-in job %s must stay while videos are left behind", extID)
}
