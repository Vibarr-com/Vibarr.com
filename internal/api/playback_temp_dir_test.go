package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/player"
)

func TestPlaybackSegmentsAreWrittenInTheConfigFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in needs a POSIX shell")
	}
	bin, tmp, dir := t.TempDir(), t.TempDir(), t.TempDir()
	script := `#!/bin/sh
for a; do last="$a"; done
dir=$(dirname "$last")
printf 'segment' > "$dir/seg_00000.ts"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.000000,\nseg_00000.ts\n' > "$dir/index.m3u8"
exec sleep 30
`
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", tmp)

	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	s := NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	t.Cleanup(s.liveTranscode.Shutdown)

	info, err := s.liveTranscode.StartHLS(context.Background(), player.LiveStartRequest{
		UserID: 1, Username: "viewer", AbsPath: filepath.Join(dir, "a.mkv"), RelPath: "Movies/a.mkv",
		Source: media.InspectResult{
			Container: "matroska,webm", DurationSeconds: 600,
			Video: []media.VideoStream{{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8}},
			Audio: []media.AudioStream{{Codec: "aac", Channels: 2}},
		},
		Decision: player.PlaybackDecision{Mode: player.ModeDirectStream, Delivery: player.DeliveryHLS, CopyVideo: true, AudioCopy: true},
		Policy:   media.DefaultLiveTranscodePolicy(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "vibarr-hls-*")); len(left) != 0 {
		t.Fatalf("segments went to the system temp folder: %v", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "transcode", "vibarr-hls-"+info.ID, "seg_00000.ts")); err != nil {
		t.Fatalf("no segment in the config folder: %v", err)
	}
}

func TestPlaybackTempDirPicksADriveWithRoom(t *testing.T) {
	const gb = uint64(1) << 30
	for _, tc := range []struct {
		name         string
		config, temp uint64
		err          error
		useConfig    bool
	}{
		{"roomy config drive, bigger temp", 100 * gb, 500 * gb, nil, true},
		{"config drive short, temp on the same drive", 5 * gb, 5*gb + 4096, nil, true},
		{"config drive short, temp has somewhat more", 10 * gb, 19 * gb, nil, false},
		{"config drive short, temp has more", 1 * gb, 50 * gb, nil, false},
		{"free space unknown", 0, 0, errors.New("no answer"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, want := t.TempDir(), ""
			if tc.useConfig {
				want = filepath.Join(dir, "transcode")
			}
			got := playbackTempDir(dir, func(p string) (uint64, error) {
				if p == dir {
					return tc.config, tc.err
				}
				return tc.temp, tc.err
			})
			if got != want {
				t.Fatalf("folder = %q, want %q", got, want)
			}
			if fi, err := os.Stat(filepath.Join(dir, "transcode")); tc.useConfig && (err != nil || !fi.IsDir()) {
				t.Fatalf("transcode folder was not made: %v", err)
			}
		})
	}

	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "transcode"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := playbackTempDir(blocked, func(string) (uint64, error) { return 100 * gb, nil }); got != "" {
		t.Fatalf("folder = %q, want the system temp folder", got)
	}
}

func TestPlaybackTempDirRemovesSessionsLeftByACrash(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, "transcode", "vibarr-hls-0123456789abcdef0123456789abcdef")
	other := filepath.Join(dir, "transcode", "notes")
	for _, d := range []string{left, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(left, "seg_00000.ts"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	playbackTempDir(dir, func(string) (uint64, error) { return 100 << 30, nil })
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("old session folder is still there: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("an unrelated folder was removed: %v", err)
	}
}
