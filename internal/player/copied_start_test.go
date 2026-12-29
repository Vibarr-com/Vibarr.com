package player

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

// playlistSeconds waits for the finished playlist of a session and returns its total length.
func playlistSeconds(t *testing.T, m *LiveTranscodeManager, id string) float64 {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		body, err := m.ServeHLSPlaylist(id, 1)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "#EXT-X-ENDLIST") {
			total := 0.0
			for _, line := range strings.Split(string(body), "\n") {
				if rest, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
					n, _, _ := strings.Cut(rest, ",")
					sec, err := strconv.ParseFloat(n, 64)
					if err != nil {
						t.Fatal(err)
					}
					total += sec
				}
			}
			return total
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the stream did not finish")
	return 0
}

// A copied video can only begin at a keyframe, so the session must say where it really begins.
func TestCopiedVideoReportsWhereItReallyStarts(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	pol := media.DefaultLiveTranscodePolicy()
	m := NewLiveTranscodeManager(LiveManagerConfig{BaseDir: t.TempDir(), IdleTimeout: time.Hour, ReapInterval: time.Hour, StartTimeout: 20 * time.Second})
	t.Cleanup(m.Shutdown)

	const length = 20.0
	for _, clip := range []struct{ name, bframes, audio, firstTime string }{
		{"plain.mkv", "0", "aac", "0"},
		{"bframes.mkv", "3", "aac", "0"},
		{"bframes-flac.mkv", "3", "flac", "0"},
		{"bframes.mp4", "3", "aac", "0"},
		{"late-clock.mkv", "3", "aac", "100"},
	} {
		src := filepath.Join(t.TempDir(), clip.name)
		out, err := exec.Command(bin, "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25:duration=20",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=20",
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-bf", clip.bframes,
			"-g", "125", "-keyint_min", "125", "-sc_threshold", "0", "-c:a", clip.audio, "-output_ts_offset", clip.firstTime, src).CombinedOutput()
		if err != nil {
			t.Skipf("could not make sample: %v %s", err, out)
		}
		for _, c := range []struct{ ask, want float64 }{{8, 5}, {5.1, 5}, {5, 5}, {3, 0}, {19, 15}} {
			req := realRequest(t, src, safariCaps("auto"), pol)
			req.StartS = c.ask
			info, err := m.StartHLS(context.Background(), req)
			if err != nil {
				t.Fatalf("%s from %v: %v", clip.name, c.ask, err)
			}
			if info.Mode != ModeDirectStream {
				t.Fatalf("%s: the video should be copied, got %s", clip.name, info.Mode)
			}
			sent := playlistSeconds(t, m, info.ID)
			if math.Abs(info.StartS-c.want) > 0.1 {
				t.Errorf("%s from %v: reported start %v, want %v", clip.name, c.ask, info.StartS, c.want)
			}
			if math.Abs(info.StartS+sent-length) > 0.3 {
				t.Errorf("%s from %v: reported start %v but the stream holds the last %.2f s of %v", clip.name, c.ask, info.StartS, sent, length)
			}
			_ = m.StopSession(info.ID, 1)
		}
	}
}
