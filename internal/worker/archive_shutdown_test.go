package worker_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/worker"
)

// A channel sync cut short by server shutdown goes back to the queue without using up an attempt,
// instead of staying 'running' until its lease runs out.
func TestChannelSyncInterruptedByShutdownGoesBackToTheQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	bg := context.Background()

	mediaDir := t.TempDir()
	binDir := t.TempDir()
	started := filepath.Join(binDir, "started")
	bin := filepath.Join(binDir, "yt-dlp-slow")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch '"+started+"'\nsleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(bg, func(tx *sql.Tx) error {
		for k, v := range map[string]string{"media_dir": mediaDir, "ytdlp_path": bin} {
			raw, _ := json.Marshal(v)
			if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, '2026-01-01T00:00:00Z')", k, string(raw)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	q := jobs.NewQueue(dbm)
	cr := creators.NewService(dbm)
	eng := worker.NewEngine(dbm, q, events.NewBus(dbm), nil, nil, nil, dir)
	eng.SetCreators(cr)
	ch, err := cr.Create(bg, creators.CreateInput{Title: "Slow", ChannelURL: "https://www.youtube.com/@slowchannel", MaxVideos: 3})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	job, err := q.Enqueue(bg, "channel.sync", map[string]any{"title_id": ch.ID, "origin": "api.channels"}, 5, "channel.sync:1")
	if err != nil {
		t.Fatal(err)
	}

	lane, shutdown := context.WithCancel(bg)
	defer shutdown()
	done := make(chan bool, 1)
	go func() { done <- eng.ProcessOneArchive(lane) }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stub downloader never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	shutdown()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		t.Fatal("archive lane did not return after shutdown")
	}

	var state string
	var attempts int
	var lease sql.NullString
	if err := dbm.Main.QueryRow("SELECT state, attempts, lease_until FROM jobs WHERE id = ?", job.ID).Scan(&state, &attempts, &lease); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || attempts != 0 || lease.Valid {
		t.Fatalf("after shutdown the job is %q (attempts=%d, lease_until=%q), want queued with no attempt used", state, attempts, lease.String)
	}
}
