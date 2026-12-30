package api_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderConversionSkipsFilesThatAreDone(t *testing.T) {
	const preset, at = "1080p-hevc-direct", "2026-01-01T00:00:00Z"
	const content = "a finished video"
	for _, tc := range []struct {
		name                 string
		rel, output, onDisk  string
		replaced, askReplace bool
		before, after        int
		preset, options      string
		wantDone             bool
	}{
		{"replaced file", "a.mkv", "a.mkv", "a.mkv", true, true, 99, len(content), preset, "{}", true},
		{"replaced file under its new name", "old.avi", "a.mkv", "a.mkv", true, true, 99, len(content), preset, "{}", true},
		{"replaced, then a new file came", "a.mkv", "a.mkv", "a.mkv", true, true, 99, 55, preset, "{}", false},
		{"other profile", "a.mkv", "a.mkv", "a.mkv", true, true, 99, len(content), "2160p-hevc-direct", "{}", false},
		{"copy beside the original", "a.mkv", "a [Optimized].mp4", "a.mkv", false, false, len(content), 5, preset, "{}", true},
		{"copy beside it, now asked to replace", "a.mkv", "a [Optimized].mp4", "a.mkv", false, true, len(content), 5, preset, "{}", false},
		{"copy was deleted", "a.mkv", "gone [Optimized].mp4", "a.mkv", false, false, len(content), 5, preset, "{}", false},
		{"only a sample was made", "a.mkv", "a [Optimized].mp4", "a.mkv", false, false, len(content), 5, preset, `{"sample_duration_s":30}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRootsEnv(t)
			for _, name := range []string{tc.onDisk, "a [Optimized].mp4"} {
				if err := os.WriteFile(filepath.Join(e.mainDir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := e.dbm.Main.Exec("INSERT INTO transcode_jobs (rel_path, output_rel_path, preset_id, options_json, replace_original, state, size_before_bytes, size_after_bytes, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'completed', ?, ?, ?, ?)",
				tc.rel, tc.output, tc.preset, tc.options, tc.replaced, tc.before, tc.after, at, at); err != nil {
				t.Fatal(err)
			}
			for _, batch := range []bool{true, false} {
				code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/media/transcodes", map[string]any{
					"rel_path": tc.onDisk, "preset_id": preset, "replace_original": tc.askReplace, "skip_done": batch,
				})
				done := code == http.StatusConflict && strings.Contains(string(raw), "already converted")
				if done != (tc.wantDone && batch) || strings.Contains(string(raw), "unknown fields") {
					t.Errorf("skip_done %v: %d %s", batch, code, raw)
				}
			}
		})
	}
}

func TestFolderConversionSkipsFilesAlreadyInTheTargetCodec(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	e := newRootsEnv(t)
	src := filepath.Join(e.mainDir, "a.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=128x72:rate=10:duration=1", "-c:v", "libx264", "-pix_fmt", "yuv420p", src).CombinedOutput(); err != nil {
		t.Skipf("cannot make a test video: %v %s", err, out)
	}
	code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/media/transcodes", map[string]any{
		"rel_path": "a.mkv", "preset_id": "1080p-h264-compat", "replace_original": true, "skip_already_target": true,
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), "Already encoded in H.264") {
		t.Fatalf("an H.264 file was not skipped: %d %s", code, raw)
	}
	var jobs int
	if err := e.dbm.Main.QueryRow("SELECT COUNT(*) FROM transcode_jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("%d conversions queued (%v), want none", jobs, err)
	}
}
