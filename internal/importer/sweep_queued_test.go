package importer

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSweepRequestedDuringRunningSweepRunsAfterwards(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, filepath.Join(dir, "staging"))
	storeOutcome(t, filepath.Join(dir, "staging"), downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_queued000001", Name: "Dune.2021.1080p", Failed: true, FailReason: "Unpacking failed"})
	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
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
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_queued000001' WHERE id = ?",
			m.ID, m.Slots[0].ID, client.ID, item.ID,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return filepath.Join(dir, "staging") },
		MediaDir:   func(context.Context) string { return filepath.Join(dir, "media") },
	}, Options{})

	imp.sweeping.Store(true)
	if got := imp.SweepAsync(ctx); got != "busy" {
		t.Fatalf("SweepAsync during a running sweep = %q, want busy", got)
	}
	if got := imp.SweepAsync(ctx); got != "busy" {
		t.Fatalf("second SweepAsync during a running sweep = %q, want busy", got)
	}
	imp.sweeping.Store(false)

	deadline := time.Now().Add(5 * time.Second)
	for {
		latest, gerr := dl.GetDownload(ctx, item.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if latest.State == "failed" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued sweep never ran: download still %q", latest.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestSweepAsyncSettlingRetryRunsAndDrainBlocksAdmission(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	media := filepath.Join(dir, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := "Settling.Movie.2024.1080p.mkv"
	content := bytes.Repeat([]byte("V"), 64*1024)

	// The file is still being written until aged is set; then it has been quiet for two minutes.
	var aged atomic.Bool
	clock := func() time.Time {
		if aged.Load() {
			return time.Now().Add(2 * time.Minute)
		}
		return time.Now()
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dl := downloads.NewService(dbm)
	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Settling Movie", Year: 2024,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "any"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	item := finishedBuiltInTorrent(t, dl, dbm, staging, "Settling.Movie.2024.1080p", videoPath, content)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	prevOverride := settlingRetryWaitOverride
	settlingRetryWaitOverride = 60 * time.Millisecond
	t.Cleanup(func() { settlingRetryWaitOverride = prevOverride })

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 60 * time.Second, Now: clock})

	if got := imp.SweepAsync(ctx); got != "started" {
		t.Fatalf("SweepAsync = %q, want started", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !imp.settlingRetry.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the first sweep did not schedule a settling retry")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if latest, _ := dl.GetDownload(ctx, item.ID); latest.State == "imported" {
		t.Fatal("a file still being written was imported")
	}
	aged.Store(true)

	// Delayed settling retry must fire AFTER the originating sweep returns and complete the import.
	deadline = time.Now().Add(5 * time.Second)
	for {
		latest, gerr := dl.GetDownload(ctx, item.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if latest.State == "imported" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("settling retry did not complete import (state=%q err=%q)", latest.State, latest.LastError)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// DrainAsync must reject new SweepAsync admission until ResumeAsync is called.
	imp.DrainAsync()
	if got := imp.SweepAsync(ctx); got != "busy" {
		t.Fatalf("SweepAsync while drained = %q, want busy", got)
	}
	imp.ResumeAsync()
	if got := imp.SweepAsync(ctx); got != "started" {
		t.Fatalf("SweepAsync after ResumeAsync = %q, want started", got)
	}
	imp.DrainAsync()
}

func TestSweepAsyncPendingSettlingRetryCancelsOnDrainAndConsecutiveDelaysComplete(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	media := filepath.Join(dir, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := "MultiSettle.2025.1080p.mkv"
	content := bytes.Repeat([]byte("M"), 64*1024)

	var aged atomic.Bool
	var clockReads atomic.Int64
	clock := func() time.Time {
		clockReads.Add(1)
		if aged.Load() {
			return time.Now().Add(2 * time.Minute)
		}
		return time.Now()
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dl := downloads.NewService(dbm)
	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "MultiSettle", Year: 2025,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "any"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	item := finishedBuiltInTorrent(t, dl, dbm, staging, "MultiSettle.2025.1080p", videoPath, content)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m.ID, m.Slots[0].ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	prevOverride := settlingRetryWaitOverride
	settlingRetryWaitOverride = 400 * time.Millisecond
	t.Cleanup(func() { settlingRetryWaitOverride = prevOverride })

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 60 * time.Second, Now: clock})

	// 1. Trigger a settling delay, wait for the pending timer to be armed, then DrainAsync()
	// and confirm the pending timer is canceled BEFORE firing (no second sweep).
	if got := imp.SweepAsync(ctx); got != "started" {
		t.Fatalf("initial SweepAsync = %q, want started", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !imp.settlingRetry.Load() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for pending settling retry timer to arm")
		}
		time.Sleep(5 * time.Millisecond)
	}
	imp.DrainAsync()
	if imp.settlingRetry.Load() {
		t.Fatal("settlingRetry flag still set after DrainAsync canceled pending timer")
	}
	before := clockReads.Load()
	time.Sleep(500 * time.Millisecond)
	if after := clockReads.Load(); after != before {
		t.Fatalf("pending settling retry fired after DrainAsync: %d clock reads", after-before)
	}

	// 2. Resume and require TWO consecutive settling delays before the file is quiet and imports.
	settlingRetryWaitOverride = 50 * time.Millisecond
	imp.ResumeAsync()
	if got := imp.SweepAsync(ctx); got != "started" {
		t.Fatalf("resumed SweepAsync = %q, want started", got)
	}
	arms, armed := 0, false
	deadline = time.Now().Add(5 * time.Second)
	for i := 0; ; i++ {
		if now := imp.settlingRetry.Load(); now != armed {
			armed = now
			if armed {
				arms++
				if arms == 2 {
					aged.Store(true)
				}
			}
		}
		if i%20 != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("consecutive settling retries did not complete import (arms=%d)", arms)
			}
			time.Sleep(time.Millisecond)
			continue
		}
		latest, gerr := dl.GetDownload(ctx, item.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if latest.State == "imported" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("consecutive settling retries did not complete import (arms=%d state=%q)", arms, latest.State)
		}
		time.Sleep(time.Millisecond)
	}
	if arms < 2 {
		t.Fatalf("expected two settling delays before the import, got %d", arms)
	}
	imp.DrainAsync()
}
