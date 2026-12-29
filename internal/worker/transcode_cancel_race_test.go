package worker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
)

func writeFakeProbeAndFailFFmpeg(t *testing.T, dir, markerFile, gateFile string) (ffprobeBin, ffmpegBin, ffmpegRanFile string) {
	t.Helper()
	ffmpegRanFile = filepath.Join(dir, "ffmpeg-ran")
	ffprobeBin = filepath.Join(dir, "fake-ffprobe.sh")
	ffmpegBin = filepath.Join(dir, "fake-ffmpeg.sh")

	probeScript := `#!/bin/sh
touch "` + markerFile + `"
i=0
while [ ! -f "` + gateFile + `" ] && [ $i -lt 100 ]; do
  sleep 0.05
  i=$((i + 1))
done
cat <<'EOF'
{"format":{"duration":"120.0","bit_rate":"2000000","format_name":"matroska,webm","size":"1024"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"pix_fmt":"yuv420p"},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2}]}
EOF
`
	ffmpegScript := `#!/bin/sh
touch "` + ffmpegRanFile + `"
exit 1
`
	if err := os.WriteFile(ffprobeBin, []byte(probeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffmpegBin, []byte(ffmpegScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return ffprobeBin, ffmpegBin, ffmpegRanFile
}

func setupTranscodeRaceHarness(t *testing.T) (*Engine, *media.TranscodeStore, *jobs.Queue, string) {
	t.Helper()
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(mediaDir, "Movies", "Race.mkv")
	if err := os.WriteFile(src, []byte("original-video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	_, err = dbm.Main.ExecContext(ctx,
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-12-25T00:00:00Z')",
		`"`+filepath.ToSlash(mediaDir)+`"`,
	)
	if err != nil {
		t.Fatal(err)
	}

	q := jobs.NewQueue(dbm)
	store := media.NewTranscodeStore(dbm)
	eng := NewEngine(dbm, q, events.NewBus(dbm), nil, nil, nil, dir)
	return eng, store, q, dir
}

func TestTranscodeCancelDuringStartupDoesNotRunFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX sh")
	}
	eng, store, q, dir := setupTranscodeRaceHarness(t)
	marker := filepath.Join(dir, "probe-started")
	gate := filepath.Join(dir, "probe-release")
	ffprobeBin, ffmpegBin, ffmpegRan := writeFakeProbeAndFailFFmpeg(t, dir, marker, gate)
	eng.SetTranscoder(store, media.Runner{FFmpeg: ffmpegBin, FFprobe: ffprobeBin})

	ctx := context.Background()
	tj, err := store.Create(ctx, "Movies/Race.mkv", "1080p-h264-compat", "software", media.StoredOptions{}, true, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = q.Enqueue(ctx, "media.transcode", map[string]any{
		"origin":       "api.transcodes",
		"transcode_id": tj.ID,
	}, 50, "")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan bool, 1)
	go func() {
		done <- eng.ProcessOneTranscode(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("fake ffprobe never started")
	}

	// Cancel the queued transcode while startup probe is still in flight.
	changed, err := store.MarkCancelled(ctx, tj.ID)
	if err != nil || !changed {
		t.Fatalf("MarkCancelled failed: changed=%v err=%v", changed, err)
	}
	_ = os.WriteFile(gate, []byte("go"), 0o644)

	select {
	case ok := <-done:
		if !ok {
			t.Fatal("expected ProcessOneTranscode to claim and handle job")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ProcessOneTranscode")
	}

	if _, err := os.Stat(ffmpegRan); err == nil {
		t.Fatal("ffmpeg was invoked even though transcode was cancelled during startup")
	}
	row, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "cancelled" {
		t.Fatalf("expected state='cancelled', got %q", row.State)
	}
}

func TestTranscodePauseDuringStartupRequeuesWithoutRunningFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX sh")
	}
	eng, store, q, dir := setupTranscodeRaceHarness(t)
	marker := filepath.Join(dir, "probe-started")
	gate := filepath.Join(dir, "probe-release")
	ffprobeBin, ffmpegBin, ffmpegRan := writeFakeProbeAndFailFFmpeg(t, dir, marker, gate)
	eng.SetTranscoder(store, media.Runner{FFmpeg: ffmpegBin, FFprobe: ffprobeBin})

	ctx := context.Background()
	tj, err := store.Create(ctx, "Movies/Race.mkv", "1080p-h264-compat", "software", media.StoredOptions{}, true, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = q.Enqueue(ctx, "media.transcode", map[string]any{
		"origin":       "api.transcodes",
		"transcode_id": tj.ID,
	}, 50, "")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan bool, 1)
	go func() {
		done <- eng.ProcessOneTranscode(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("fake ffprobe never started")
	}

	// Trigger maintenance pause while startup probe is still in flight.
	eng.Pause()
	_ = os.WriteFile(gate, []byte("go"), 0o644)

	select {
	case ok := <-done:
		if !ok {
			t.Fatal("expected ProcessOneTranscode to claim and handle job")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ProcessOneTranscode")
	}

	if _, err := os.Stat(ffmpegRan); err == nil {
		t.Fatal("ffmpeg was invoked even though maintenance Pause() fired during startup")
	}
	row, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "queued" {
		t.Fatalf("expected state='queued' after maintenance pause, got %q", row.State)
	}
}
