package player

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

func TestDecidePlaybackForceTranscodeComputesTargetBitrateHeightAndToneMap(t *testing.T) {
	src := media.InspectResult{
		Container:       "mov,mp4,m4a,3gp,3g2,mj2",
		DurationSeconds: 5400,
		Video: []media.VideoStream{
			{Codec: "hevc", Width: 3840, Height: 2160, HDR: "HDR10", BitDepth: 10, BitrateBps: 25_000_000},
		},
		Audio: []media.AudioStream{
			{Codec: "aac", Channels: 2},
		},
	}
	policy := media.DefaultLiveTranscodePolicy()
	policy.Enabled = true
	policy.HDRToneMapping = true

	caps := ClientCaps{
		ContainerMP4:   true,
		SupportsHEVC:   true,
		SupportsHLS:    true,
		IsAppleSafari:  true,
		QualityPreset:  "auto",
		ForceTranscode: true,
	}

	d := DecidePlayback(src, caps, policy)
	if d.Mode != ModeTranscode {
		t.Fatalf("expected ModeTranscode, got %q (%s)", d.Mode, d.Reason)
	}
	if d.TargetHeight < 1080 {
		t.Fatalf("expected TargetHeight >= 1080, got %d", d.TargetHeight)
	}
	if d.TargetBitrateKbps < 8000 {
		t.Fatalf("expected TargetBitrateKbps >= 8000 (not 1500 fallback), got %d", d.TargetBitrateKbps)
	}
	if !d.ToneMap {
		t.Fatalf("expected ToneMap=true for HDR source when HDRToneMapping is enabled")
	}
	if d.AudioCopy {
		t.Fatalf("expected AudioCopy=false when ForceTranscode is set")
	}
	if len(d.VideoCodecs) == 0 || d.VideoCodecs[0] != "h264" {
		t.Fatalf("expected h264 fallback codec when ForceTranscode is set, got %v", d.VideoCodecs)
	}

	policy.Enabled = false
	off := DecidePlayback(src, caps, policy)
	if off.Mode != ModeUnavailable {
		t.Fatalf("expected ModeUnavailable when transcoding is disabled and ForceTranscode=true, got %q", off.Mode)
	}
}

func TestSanitizePlaylistProgressiveRevealPreservesEventSequence(t *testing.T) {
	raw := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-TARGETDURATION:4",
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXT-X-PLAYLIST-TYPE:EVENT",
		`#EXT-X-MAP:URI="/tmp/dir/init.mp4"`,
		"#EXTINF:4.000000,",
		"seg_00000.m4s",
		"#EXTINF:4.000000,",
		"seg_00001.m4s",
		"#EXTINF:4.000000,",
		"seg_00002.m4s",
		"#EXTINF:4.000000,",
		"seg_00003.m4s",
		"#EXTINF:4.000000,",
		"seg_00004.m4s",
	}, "\n") + "\n"

	got := string(sanitizePlaylist([]byte(raw), 3))
	if !strings.Contains(got, "#EXT-X-MEDIA-SEQUENCE:0\n") {
		t.Fatalf("EVENT playlist must keep media sequence 0, got:\n%s", got)
	}
	if !strings.Contains(got, "#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n") {
		t.Fatalf("expected EXT-X-START tag, got:\n%s", got)
	}
	if !strings.Contains(got, `#EXT-X-MAP:URI="init.mp4"`) {
		t.Fatalf("expected sanitized init.mp4 map URI, got:\n%s", got)
	}
	for _, kept := range []string{"seg_00000.m4s", "seg_00001.m4s", "seg_00002.m4s"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("expected segment %s in initial 3-segment window, got:\n%s", kept, got)
		}
	}
	for _, deferred := range []string{"seg_00003.m4s", "seg_00004.m4s"} {
		if strings.Contains(got, deferred) {
			t.Fatalf("expected segment %s to be deferred beyond initial reveal window, got:\n%s", deferred, got)
		}
	}
	if strings.Count(got, "#EXTINF:") != 3 {
		t.Fatalf("expected exactly 3 #EXTINF lines in initial reveal window, got:\n%s", got)
	}

	// Once #EXT-X-ENDLIST is written, all segments are emitted unmodified.
	finished := string(sanitizePlaylist([]byte(raw+"#EXT-X-ENDLIST\n"), 3))
	if strings.Count(finished, "#EXTINF:") != 5 || !strings.Contains(finished, "#EXT-X-ENDLIST") {
		t.Fatalf("finished playlist must emit all 5 segments + ENDLIST, got:\n%s", finished)
	}
}

func TestStartHLSFailsOverFromBrokenGPUToCPU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in needs a POSIX shell")
	}
	dir := t.TempDir()
	// Stand-in ffmpeg that fails on h264_nvenc and succeeds on libx264 (CPU fallback).
	bin := filepath.Join(dir, "ffmpeg-failover")
	script := `#!/bin/sh
out=""
use_nvenc=0
for arg in "$@"; do
  if [ "$arg" = "h264_nvenc" ]; then
    use_nvenc=1
  fi
  out="$arg"
done
if [ "$use_nvenc" -eq 1 ]; then
  echo "Cannot load libnvidia-encode" >&2
  exit 1
fi
d=$(dirname "$out")
printf 'init' > "$d/init.mp4"
printf 'seg0' > "$d/seg_00000.m4s"
printf '#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-MAP:URI="init.mp4"\n#EXTINF:4.0,\nseg_00000.m4s\n' > "$out"
sleep 10
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	mediaFile := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(mediaFile, []byte("sample"), 0o644); err != nil {
		t.Fatalf("write media: %v", err)
	}

	nvGPU := media.GPUDevice{
		ID:        "cuda:0",
		Name:      "Test NVENC",
		Vendor:    "nvidia",
		Backend:   media.HWNVENC,
		Available: true,
		Encoders:  []string{"h264_nvenc", "hevc_nvenc"},
		Formats:   media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "unavailable"},
	}
	mgr := NewLiveTranscodeManager(LiveManagerConfig{
		BaseDir:      dir,
		FFmpegPath:   bin,
		StartTimeout: 5 * time.Second,
		Inventory: func(context.Context) []media.GPUDevice {
			return []media.GPUDevice{nvGPU}
		},
		ToneMap: func(context.Context) bool { return false },
	})
	defer mgr.Shutdown()

	policy := media.DefaultLiveTranscodePolicy()
	policy.Enabled = true
	policy.AllowCPUFallback = true
	policy.HWMode = media.LiveHWAuto

	source := src("matroska,webm", "mpeg2video", 1920, 1080, 8, "ac3")
	dec := DecidePlayback(source, ClientCaps{ContainerMP4: true, SupportsHLS: true, QualityPreset: "auto"}, policy)
	info, err := mgr.StartHLS(context.Background(), LiveStartRequest{
		UserID:   1,
		Username: "owner",
		AbsPath:  mediaFile,
		RelPath:  "movie.mkv",
		Source:   source,
		Decision: dec,
		Policy:   policy,
	})
	if err != nil {
		t.Fatalf("expected GPU startup failure to fail over to CPU, got error: %v", err)
	}
	if !strings.EqualFold(info.WorkerBackend, "software") && !strings.EqualFold(info.WorkerBackend, "cpu") {
		t.Fatalf("expected CPU fallback worker after NVENC failure, got backend=%q name=%q", info.WorkerBackend, info.WorkerName)
	}
	if !mgr.Balancer().IsCoolingDown("cuda:0") {
		t.Fatalf("expected failed GPU cuda:0 to be placed in cooldown")
	}
}
