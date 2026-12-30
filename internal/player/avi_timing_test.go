package player

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func aviSrc() media.InspectResult {
	r := src("avi", "h264", 854, 480, 8, "mp3")
	r.RelPath = "Movie (2004)/Movie (2004).avi"
	r.DurationSeconds = 6
	r.Video[0].BitrateBps = 1_500_000
	r.Audio[0].Channels = 2
	return r
}

func TestDecidePlaybackReencodesVideoFromAVI(t *testing.T) {
	policy := media.DefaultLiveTranscodePolicy()
	caps := ClientCaps{ContainerMP4: true, SupportsAV1: true, QualityPreset: "auto"}
	d := DecidePlayback(aviSrc(), caps, policy)
	if d.Mode != ModeTranscode || d.CopyVideo {
		t.Fatalf("H.264 in AVI: want a full transcode, got %s (copy video %v): %s", d.Mode, d.CopyVideo, d.Reason)
	}
	if !strings.Contains(d.Reason, "AVI files do not store the order of their frames") {
		t.Fatalf("the reason should say why the video is re-encoded, got %q", d.Reason)
	}

	mkv := aviSrc()
	mkv.Container = "matroska,webm"
	mkv.RelPath = "Movie (2004)/Movie (2004).mkv"
	if d := DecidePlayback(mkv, caps, policy); d.Mode != ModeDirectStream || !d.CopyVideo {
		t.Fatalf("H.264 in MKV must still be copied, got %s", d.Mode)
	}

	policy.HWMode = media.LiveHWRemuxOnly
	d = DecidePlayback(aviSrc(), caps, policy)
	if d.Mode != ModeUnavailable || !strings.Contains(d.Reason, "remux only") {
		t.Fatalf("remux-only playback cannot serve AVI: got %s (%s)", d.Mode, d.Reason)
	}
}

func TestRealFFmpegAVIWithBFramesPlaysFramesInOrder(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	tmp := t.TempDir()
	in := filepath.Join(tmp, "bframes.avi")
	gen := exec.Command(ffmpegBin, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=6",
		"-c:v", "libx264", "-preset", "ultrafast", "-bf", "2", "-pix_fmt", "yuv420p",
		"-c:a", "mp3", "-f", "avi", in)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg cannot write the AVI sample: %v: %s", err, out)
	}

	source := aviSrc()
	source.Video[0].Width, source.Video[0].Height = 320, 240
	caps := ClientCaps{ContainerMP4: true, QualityPreset: "original"}
	policy := media.DefaultLiveTranscodePolicy()
	args, err := BuildFMP4Args(LiveArgs{
		InPath:   in,
		Source:   source,
		Decision: DecidePlayback(source, caps, policy),
		Worker:   media.AssignedWorker{IsCPU: true, Codec: "h264"},
		Policy:   policy,
	})
	if err != nil {
		t.Fatalf("BuildFMP4Args: %v", err)
	}
	var mp4, stderr bytes.Buffer
	run := exec.Command(ffmpegBin, args...)
	run.Stdout, run.Stderr = &mp4, &stderr
	if err := run.Run(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, stderr.String())
	}
	out := filepath.Join(tmp, "out.mp4")
	if err := os.WriteFile(out, mp4.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(ffprobeBin, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "frame=pts_time", "-of", "csv=p=0", out).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	prev, frames, backwards := -1.0, 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		pts, err := strconv.ParseFloat(strings.TrimRight(strings.TrimSpace(line), ","), 64)
		if err != nil {
			continue
		}
		frames++
		if pts < prev {
			backwards++
		}
		prev = pts
	}
	if frames < 100 {
		t.Fatalf("expected about 144 frames, decoded %d", frames)
	}
	if backwards > 0 {
		t.Fatalf("%d of %d frames are shown out of order", backwards, frames)
	}
}
