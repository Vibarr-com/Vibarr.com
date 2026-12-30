package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// A channel download already running when free space runs out stops and waits in the queue.
func TestChannelArchiveStopsWhenTheDiskRunsLow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	binDir := t.TempDir()
	started := filepath.Join(binDir, "started")
	bin := filepath.Join(binDir, "yt-dlp-slow")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch '"+started+"'\nexec sleep 8\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for k, v := range map[string]string{"media_dir": t.TempDir(), "ytdlp_path": bin} {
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
	eng := NewEngine(dbm, q, events.NewBus(dbm), nil, nil, nil, dir)
	eng.SetCreators(cr)
	eng.archiveDiskPoll = 20 * time.Millisecond
	ch, err := cr.Create(ctx, creators.CreateInput{Title: "Slow", ChannelURL: "https://www.youtube.com/@slowchannel", MaxVideos: 3})
	if err != nil {
		t.Fatal(err)
	}
	job, err := q.Enqueue(ctx, "channel.archive", map[string]any{"title_id": ch.ID, "origin": "api.channels"}, 5, "channel.archive:1")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan bool, 1)
	go func() { done <- eng.ProcessOneArchive(ctx) }()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stub downloader never started")
		}
	}
	eng.SetDiskStatusForTest(true, 1)
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		t.Fatal("archive run did not return")
	}

	var state, lastErr string
	var attempts int
	if err := dbm.Main.QueryRow("SELECT state, attempts, COALESCE(last_error, '') FROM jobs WHERE id = ?", job.ID).Scan(&state, &attempts, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || attempts != 0 || !strings.Contains(lastErr, "low disk") {
		t.Fatalf("job is %q (attempts=%d, last_error=%q), want queued for low disk with no attempt used", state, attempts, lastErr)
	}
	got, err := cr.Get(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncState != "idle" || !strings.Contains(got.LastError, "disk space") {
		t.Fatalf("channel shows %q / %q, want idle with the disk space reason", got.SyncState, got.LastError)
	}
}
