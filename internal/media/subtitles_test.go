package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractEmbeddedSubtitleVTTFromMKV(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	dir := t.TempDir()
	srtPath := filepath.Join(dir, "sample.srt")
	mkvPath := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello Embedded World\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Mux a tiny 2-second MKV with an embedded SubRip track.
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=160x90:d=2:r=10",
		"-i", srtPath,
		"-c:v", "libx264", "-preset", "ultrafast",
		"-c:s", "srt", "-metadata:s:s:0", "language=eng", "-metadata:s:s:0", "title=English Full",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not build sample mkv with ffmpeg: %v (%s)", err, string(out))
	}

	ctx := context.Background()
	tracks, err := ListEmbeddedTextSubtitles(ctx, mkvPath, "sample.mkv")
	if err != nil {
		t.Fatalf("ListEmbeddedTextSubtitles: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Language != "eng" || !strings.Contains(tracks[0].Label, "ENG") || !strings.Contains(tracks[0].Label, "Embedded") {
		t.Fatalf("unexpected embedded tracks: %+v", tracks)
	}

	vtt, err := ExtractEmbeddedSubtitleVTT(ctx, mkvPath, "sample.mkv", tracks[0].Index, 1000)
	if err != nil {
		t.Fatalf("ExtractEmbeddedSubtitleVTT: %v", err)
	}
	txt := string(vtt)
	if !strings.Contains(txt, "WEBVTT") || !strings.Contains(txt, "Hello Embedded World") || !strings.Contains(txt, "00:00:02.000") {
		t.Fatalf("unexpected VTT output: %q", txt)
	}

	// Attempting to extract the video stream index (0) must be rejected cleanly.
	if _, err := ExtractEmbeddedSubtitleVTT(ctx, mkvPath, "sample.mkv", 0, 0); err == nil {
		t.Fatalf("expected error extracting non-subtitle stream 0")
	}
}
