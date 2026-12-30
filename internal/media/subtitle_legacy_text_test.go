package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func muxSubtitleMKV(t *testing.T, subName string, subBody []byte, subCodec string) (string, int) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	dir := t.TempDir()
	subPath := filepath.Join(dir, subName)
	mkvPath := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(subPath, subBody, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=160x90:d=2:r=10",
		"-i", subPath,
		"-c:v", "libx264", "-preset", "ultrafast", "-c:s", subCodec,
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not build sample mkv: %v (%s)", err, out)
	}
	tracks, err := ListEmbeddedTextSubtitles(context.Background(), mkvPath, "sample.mkv")
	if err != nil || len(tracks) != 1 {
		t.Fatalf("tracks = %+v, err = %v", tracks, err)
	}
	return mkvPath, tracks[0].Index
}

func TestEmbeddedSubtitleInWindows1252IsReadable(t *testing.T) {
	body := []byte("1\n00:00:00,500 --> 00:00:01,500\ncaf\xe9 na\xefve \x93quoted\x94\n")
	mkv, idx := muxSubtitleMKV(t, "legacy.srt", body, "copy")
	vtt, err := ExtractEmbeddedSubtitleVTT(context.Background(), mkv, "sample.mkv", idx, 0)
	if err != nil {
		t.Fatalf("legacy-encoded track could not be shown: %v", err)
	}
	if !strings.Contains(string(vtt), "café naïve “quoted”") {
		t.Fatalf("accents lost: %q", vtt)
	}
}

func TestStyledSubtitleDrawingsAreNotShownAsText(t *testing.T) {
	body := "[Script Info]\nScriptType: v4.00+\nPlayResX: 384\nPlayResY: 288\n\n" +
		"[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
		"Style: Default,Arial,16,&Hffffff,&Hffffff,&H0,&H0,0,0,0,0,100,100,0,0,1,1,0,2,10,10,10,1\n\n" +
		"[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:00.50,0:00:01.50,Default,,0,0,0,,{\\an8}Spoken line\\Nm 1 2 is said aloud\n" +
		"Dialogue: 0,0:00:01.00,0:00:01.80,Default,,0,0,0,,{\\p1}m 0 0 l 100 0 100 100 0 100{\\p0}\n" +
		"Dialogue: 0,0:00:01.00,0:00:01.90,Default,,0,0,0,,{\\p1}m 0 0 b 1.5 2 3 4 -5 6 c{\\p0}\n" +
		"Dialogue: 0,0:00:01.20,0:00:01.90,Default,,0,0,0,,Last line\n"
	mkv, idx := muxSubtitleMKV(t, "styled.ass", []byte(body), "ass")
	vtt, err := ExtractEmbeddedSubtitleVTT(context.Background(), mkv, "sample.mkv", idx, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := string(vtt)
	for _, want := range []string{"Spoken line", "m 1 2 is said aloud", "Last line"} {
		if !strings.Contains(out, want) {
			t.Fatalf("dialogue %q lost: %q", want, out)
		}
	}
	if strings.Contains(out, "100 100") || strings.Contains(out, "1.5 2 3") {
		t.Fatalf("vector drawing shown as subtitle text: %q", out)
	}
	if n := strings.Count(out, "-->"); n != 2 {
		t.Fatalf("expected 2 cues after dropping drawings, got %d: %q", n, out)
	}
}
