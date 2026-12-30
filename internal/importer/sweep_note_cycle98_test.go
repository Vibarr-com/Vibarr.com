package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSweepRecordsTransientRetryNoteAndClearsOnSuccess(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	jobDir := filepath.Join(stageDir, "Dune.2021.1080p")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Stage ONLY a non-encrypted RAR archive on tick 1 -> transient ErrNeedsExtraction!
	if err := os.WriteFile(filepath.Join(jobDir, "dune.rar"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	dl := downloads.NewService(dbm)
	ctx := context.Background()

	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_retry0001", Name: "Dune.2021.1080p", OutputPath: jobDir, SizeBytes: 4096})
	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2021,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dl.CreateDownload(ctx, "Dune.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_retry0001' WHERE id = ?",
			m.ID, m.Slots[0].ID, client.ID, item.ID,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	clock := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{
		StableFor:       0,
		Now:             func() time.Time { return clock },
		MaxSweepRetries: 5,
		RetryBackoff:    []time.Duration{time.Minute},
	})

	// Tick 1: transient ErrNeedsExtraction -> stays active (not failed), surfaces "Retry 1/5: ..." in last_error!
	rep1, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep 1: %v", err)
	}
	if rep1.Failed != 1 {
		t.Fatalf("expected 1 failed attempt on sweep 1, got %+v", rep1)
	}
	got1, err := dl.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.State == "failed" || got1.State == "blocked" {
		t.Fatalf("transient attempt 1 should keep download active, got state=%q", got1.State)
	}
	if !strings.HasPrefix(got1.LastError, "Retry 1/5:") || !strings.Contains(strings.ToLower(got1.LastError), "archive") {
		t.Fatalf("expected visible Retry 1/5 note in last_error, got %q", got1.LastError)
	}

	// Simulate extraction completing + backoff elapsing -> Tick 2 imports and clears last_error!
	_ = os.Remove(filepath.Join(jobDir, "dune.rar"))
	if err := os.WriteFile(filepath.Join(jobDir, "Dune.2021.1080p.mkv"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	rep2, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep 2: %v", err)
	}
	if rep2.Imported != 1 {
		t.Fatalf("expected Imported=1 on sweep 2, got %+v", rep2)
	}
	got2, err := dl.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.State != "imported" || got2.LastError != "" {
		t.Fatalf("expected state=imported and empty last_error, got state=%q last_error=%q", got2.State, got2.LastError)
	}
}
