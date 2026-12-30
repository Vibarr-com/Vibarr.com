package media

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func resetBenchGateForTest(t *testing.T, working []string, nowFn func() time.Time) {
	t.Helper()
	benchGate.mu.Lock()
	origCooldown := benchGate.cooldownDur
	origNow := benchGate.nowFn
	origDetect := benchGate.detectFn
	benchGate.running = false
	benchGate.cooldownUntil = time.Time{}
	benchGate.cooldownDur = 5 * time.Second
	benchGate.nowFn = nowFn
	benchGate.detectFn = func(context.Context) HardwareCapabilities {
		return HardwareCapabilities{
			FFmpegAvailable: true,
			Encoders:        working,
			WorkingEncoders: working,
			VAAPIDevice:     "/dev/dri/renderD128",
		}
	}
	benchGate.mu.Unlock()
	t.Cleanup(func() {
		benchGate.mu.Lock()
		benchGate.running = false
		benchGate.cooldownUntil = time.Time{}
		benchGate.cooldownDur = origCooldown
		benchGate.nowFn = origNow
		benchGate.detectFn = origDetect
		benchGate.mu.Unlock()
	})
}

func writeFakeFFmpegBenchScript(t *testing.T, body string) Runner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper runs on unix")
	}
	p := filepath.Join(t.TempDir(), "fake_ffmpeg.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return Runner{FFmpeg: p}
}

func TestBenchmarkEncoderAllowlistAndDeviceValidation(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	resetBenchGateForTest(t, []string{"h264_vaapi", "h264_nvenc", "libx264"}, func() time.Time { return now })
	rn := writeFakeFFmpegBenchScript(t, `printf "out_time_us=10000000\nfps=150.0\nspeed=5.0x\nprogress=end\n"`)
	ctx := context.Background()

	// Reject unknown or flag-injection encoder strings.
	for _, bad := range []string{"", "copy", "-vf", "h264_nvenc;rm", "mpeg4", "av1_nvenc"} {
		if _, err := BenchmarkEncoder(ctx, rn, nil, bad, ""); !errors.Is(err, ErrInvalidBenchmarkEncoder) {
			t.Fatalf("BenchmarkEncoder(%q) err = %v, want ErrInvalidBenchmarkEncoder", bad, err)
		}
	}

	// Reject invalid device paths across VAAPI, NVENC, and software.
	if _, err := BenchmarkEncoder(ctx, rn, nil, "h264_vaapi", "/dev/sda"); !errors.Is(err, ErrInvalidBenchmarkDevice) {
		t.Fatalf("bad vaapi path err = %v, want ErrInvalidBenchmarkDevice", err)
	}
	if _, err := BenchmarkEncoder(ctx, rn, nil, "h264_vaapi", "--arbitrary-flag"); !errors.Is(err, ErrInvalidBenchmarkDevice) {
		t.Fatalf("flag vaapi path err = %v, want ErrInvalidBenchmarkDevice", err)
	}
	if _, err := BenchmarkEncoder(ctx, rn, nil, "h264_nvenc", "/dev/dri/renderD128"); !errors.Is(err, ErrInvalidBenchmarkDevice) {
		t.Fatalf("render node on nvenc err = %v, want ErrInvalidBenchmarkDevice", err)
	}
	if _, err := BenchmarkEncoder(ctx, rn, nil, "libx264", "/dev/dri/renderD128"); !errors.Is(err, ErrInvalidBenchmarkDevice) {
		t.Fatalf("device path on software err = %v, want ErrInvalidBenchmarkDevice", err)
	}

	// Valid VAAPI render node succeeds and parses fps, speed_x, and estimated streams.
	res, err := BenchmarkEncoder(ctx, rn, nil, "h264_vaapi", "/dev/dri/renderD129")
	if err != nil {
		t.Fatalf("valid VAAPI benchmark failed: %v", err)
	}
	if res.Encoder != "h264_vaapi" || res.DevicePath != "/dev/dri/renderD129" {
		t.Fatalf("unexpected encoder/device: %+v", res)
	}
	if res.AvgFPS != 150.0 || res.SpeedX != 5.0 || res.Estimated1080pStreams != 5 || res.ElapsedMS < 1 {
		t.Fatalf("unexpected metrics: %+v", res)
	}

	// Immediate second call within 5s cooldown must be rejected.
	now = now.Add(2 * time.Second)
	if _, err := BenchmarkEncoder(ctx, rn, nil, "libx264", ""); !errors.Is(err, ErrBenchmarkCooldown) {
		t.Fatalf("expected ErrBenchmarkCooldown at +2s, got %v", err)
	}

	// After 5s cooldown expires, next benchmark succeeds.
	now = now.Add(4 * time.Second)
	res2, err := BenchmarkEncoder(ctx, rn, nil, "h264_nvenc", "1")
	if err != nil || res2.DevicePath != "1" {
		t.Fatalf("post-cooldown NVENC benchmark = %+v, err = %v", res2, err)
	}
}

func TestBenchmarkEncoderMutexAndActiveTranscodeRefusal(t *testing.T) {
	now := time.Date(2026, 7, 1, 13, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	resetBenchGateForTest(t, []string{"libx264"}, func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	ts := now.Format(time.RFC3339)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO transcode_jobs (rel_path, preset_id, hw_request, state, created_at, updated_at) VALUES ('Movies/A.mkv', 'p1', 'auto', 'running', ?, ?)",
			ts, ts,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	fastRn := writeFakeFFmpegBenchScript(t, `printf "out_time_us=10000000\nfps=90.0\nspeed=3.0x\nprogress=end\n"`)
	if _, err := BenchmarkEncoder(ctx, fastRn, dbm, "libx264", ""); !errors.Is(err, ErrBenchmarkBusy) {
		t.Fatalf("expected ErrBenchmarkBusy while transcode_jobs has running row, got %v", err)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE transcode_jobs SET state = 'completed'")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Test 1-at-a-time mutex while a slow benchmark holds the gate.
	slowRn := writeFakeFFmpegBenchScript(t, `sleep 0.25; printf "out_time_us=10000000\nfps=60.0\nspeed=2.0x\nprogress=end\n"`)
	errCh := make(chan error, 1)
	go func() {
		_, berr := BenchmarkEncoder(ctx, slowRn, dbm, "libx264", "")
		errCh <- berr
	}()
	time.Sleep(60 * time.Millisecond)
	if _, err := BenchmarkEncoder(ctx, fastRn, dbm, "libx264", ""); !errors.Is(err, ErrBenchmarkInProgress) {
		t.Fatalf("concurrent benchmark expected ErrBenchmarkInProgress, got %v", err)
	}
	if firstErr := <-errCh; firstErr != nil {
		t.Fatalf("first benchmark failed: %v", firstErr)
	}
}
