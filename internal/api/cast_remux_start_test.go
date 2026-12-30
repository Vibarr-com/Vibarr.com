package api

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

type castAnswer struct {
	StreamURL   string  `json:"stream_url"`
	SubtitleURL string  `json:"subtitle_url"`
	Remuxed     bool    `json:"remuxed"`
	StartS      float64 `json:"start_s"`
}

func castFrom(t *testing.T, ts *httptest.Server, cookie *http.Cookie, body map[string]any) (castAnswer, []byte) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/player/cast-token", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out castAnswer
	if err := json.Unmarshal(got, &out); err != nil || resp.StatusCode != http.StatusOK || !out.Remuxed {
		t.Fatalf("cast-token = %d %s", resp.StatusCode, got)
	}
	resp, err = ts.Client().Get(ts.URL + out.StreamURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	film, _ := io.ReadAll(resp.Body)
	return out, film
}

// A film converted for the TV begins where the viewer is, with the audio track they chose.
func TestCastRemuxAsksForPlaceAndAudioTrack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script standing in for ffmpeg")
	}
	_, ts, cookie, mediaDir := newCapTestServer(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/bin")
	if err := os.WriteFile(filepath.Join(mediaDir, "Film (2020).mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "Film (2020).en.srt"), []byte("1\n01:00:10,000 --> 01:00:12,000\nLate line.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, args := castFrom(t, ts, cookie, map[string]any{"path": "Film (2020).mkv", "subtitle": "Film (2020).en.srt", "start_s": 3600, "audio_stream": 2})
	seek, input := strings.Index(string(args), "-ss 3600"), strings.Index(string(args), "-i ")
	if seek < 0 || seek > input || !strings.Contains(string(args), "-map 0:2?") || out.StartS != 3600 {
		t.Fatalf("start %v with ffmpeg %s", out.StartS, args)
	}
	resp, err := ts.Client().Get(ts.URL + out.SubtitleURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if vtt, _ := io.ReadAll(resp.Body); !strings.Contains(string(vtt), "00:00:10.000 -->") {
		t.Fatalf("subtitles do not follow the stream's own clock: %s", vtt)
	}

	out, args = castFrom(t, ts, cookie, map[string]any{"path": "Film (2020).mkv"})
	if strings.Contains(string(args), "-ss") || !strings.Contains(string(args), "-map 0:a:0?") || out.StartS != 0 {
		t.Fatalf("from the beginning: start %v with ffmpeg %s", out.StartS, args)
	}
}

func TestCastRemuxReportsWhereItReallyStarts(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	_, ts, cookie, mediaDir := newCapTestServer(t)
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25:duration=20", "-f", "lavfi", "-i", "sine=frequency=440:duration=20",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-bf", "3", "-g", "125", "-keyint_min", "125", "-sc_threshold", "0",
		"-c:a", "aac", filepath.Join(mediaDir, "Clip (2020).mkv")).CombinedOutput(); err != nil {
		t.Skipf("could not make sample: %v %s", err, out)
	}
	out, film := castFrom(t, ts, cookie, map[string]any{"path": "Clip (2020).mkv", "start_s": 8.4})
	sent := filepath.Join(t.TempDir(), "cast.mp4")
	if err := os.WriteFile(sent, film, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", sent).Output()
	if err != nil {
		t.Fatal(err)
	}
	length, _ := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	if math.Abs(out.StartS-5) > 0.1 || math.Abs(out.StartS+length-20) > 0.4 {
		t.Fatalf("reported start %v, but the stream holds the last %.2f s of 20", out.StartS, length)
	}
}
