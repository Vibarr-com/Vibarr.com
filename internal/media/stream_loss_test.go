package media_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/media"
)

func hasArgPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func sdrInspectWithAttachments(n int) media.InspectResult {
	src := sampleInspect("", 0, 1080)
	src.Video[0].Width = 1920
	src.Audio = []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2, Language: "eng", Default: true}}
	src.Subtitles = []media.SubtitleStream{{Index: 2, Codec: "ass", Language: "eng"}}
	src.Attachments = n
	return src
}

func TestAnalyzeStreamsCountsAttachments(t *testing.T) {
	raw := []byte(`{
		"format": {"format_name": "matroska,webm", "duration": "60.0"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1280, "height": 720},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2},
			{"index": 2, "codec_type": "subtitle", "codec_name": "ass"},
			{"index": 3, "codec_type": "attachment", "codec_name": "ttf"},
			{"index": 4, "codec_type": "attachment", "codec_name": "otf"}
		]
	}`)
	res, err := media.AnalyzeStreamsJSON("Movies/Fonts.mkv", 1024, raw)
	if err != nil {
		t.Fatalf("AnalyzeStreamsJSON: %v", err)
	}
	if res.Attachments != 2 {
		t.Fatalf("expected 2 attachments counted, got %d", res.Attachments)
	}
}

func TestMKVOutputKeepsAttachments(t *testing.T) {
	dir := t.TempDir()
	inAbs := filepath.Join(dir, "Fonts.mkv")
	outAbs := filepath.Join(dir, ".tmp.mkv")
	remux, _ := media.FindPreset("audio-aac-remux")

	args, plan, err := media.BuildFFmpegArgs(remux, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: sdrInspectWithAttachments(2)})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs: %v", err)
	}
	if !hasArgPair(args, "-map", "0:t") {
		t.Fatalf("expected attachments to be mapped into the MKV output, got %v", args)
	}
	if strings.Contains(strings.ToLower(strings.Join(plan.Warnings, " ")), "attachment") {
		t.Fatalf("no attachment warning expected when they are kept, got %v", plan.Warnings)
	}

	noAtt, _, err := media.BuildFFmpegArgs(remux, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: sdrInspectWithAttachments(0)})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs without attachments: %v", err)
	}
	if hasArgPair(noAtt, "-map", "0:t") {
		t.Fatalf("attachment map must be omitted when the source has none, got %v", noAtt)
	}
}

func TestMP4OutputWarnsAboutDroppedAttachments(t *testing.T) {
	dir := t.TempDir()
	inAbs := filepath.Join(dir, "Fonts.mkv")
	outAbs := filepath.Join(dir, ".tmp.mp4")
	hevc, _ := media.FindPreset("1080p-hevc-direct")

	args, plan, err := media.BuildFFmpegArgs(hevc, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: sdrInspectWithAttachments(3)})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs: %v", err)
	}
	if hasArgPair(args, "-map", "0:t") {
		t.Fatalf("MP4 cannot hold attachments; they must not be mapped: %v", args)
	}
	warn := strings.Join(plan.Warnings, " | ")
	if !strings.Contains(warn, "3 attachment") {
		t.Fatalf("expected a warning naming the 3 dropped attachments, got %v", plan.Warnings)
	}
}

func TestPlanWarnsAboutAudioThatIsNotKeptOrBecomesLossy(t *testing.T) {
	dir := t.TempDir()
	inAbs := filepath.Join(dir, "Movie.mkv")
	outAbs := filepath.Join(dir, ".tmp.mp4")

	src := sampleInspect("", 0, 1080)
	src.Video[0].Width = 1920
	src.Subtitles = nil
	src.Audio = []media.AudioStream{
		{Index: 1, Codec: "truehd", Channels: 8, Language: "eng", Default: true},
		{Index: 2, Codec: "ac3", Channels: 6, Language: "fre"},
		{Index: 3, Codec: "aac", Channels: 2, Language: "eng"},
	}

	compat, _ := media.FindPreset("1080p-h264-compat")
	_, plan, err := media.BuildFFmpegArgs(compat, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs compat: %v", err)
	}
	warn := strings.Join(plan.Warnings, " | ")
	if !strings.Contains(warn, "2 of 3 audio track(s) are not kept.") {
		t.Fatalf("expected a warning that 2 of 3 audio tracks are not kept, got %v", plan.Warnings)
	}
	if !strings.Contains(warn, "TRUEHD") || !strings.Contains(warn, "lossy AAC") {
		t.Fatalf("expected a warning that the TrueHD track becomes lossy AAC, got %v", plan.Warnings)
	}

	hevc, _ := media.FindPreset("1080p-hevc-direct")
	_, hevcPlan, err := media.BuildFFmpegArgs(hevc, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs hevc: %v", err)
	}
	hevcWarn := strings.Join(hevcPlan.Warnings, " | ")
	if strings.Contains(hevcWarn, "not kept") {
		t.Fatalf("all audio tracks are kept by this preset; unexpected warning %v", hevcPlan.Warnings)
	}
	if !strings.Contains(hevcWarn, "#1 (TRUEHD, 8 ch) is re-encoded to lossy AAC (6 ch)") {
		t.Fatalf("expected the 8-channel TrueHD downmix to be reported, got %v", hevcPlan.Warnings)
	}
	if strings.Contains(hevcWarn, "#2") || strings.Contains(hevcWarn, "#3") {
		t.Fatalf("copied AC3/AAC tracks must not be reported as lossy, got %v", hevcPlan.Warnings)
	}
}

func TestRemuxKeepsFontAttachmentInRealFile(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	dir := t.TempDir()
	srt := filepath.Join(dir, "sub.srt")
	font := filepath.Join(dir, "font.ttf")
	src := filepath.Join(dir, "Fonts.mkv")
	out := filepath.Join(dir, ".Fonts.tmp.mkv")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,100 --> 00:00:00,900\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(font, []byte("not really a font"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	gen := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=s=64x48:r=5:d=1",
		"-f", "lavfi", "-i", "sine=f=440:d=1",
		"-i", srt,
		"-map", "0", "-map", "1", "-map", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "flac", "-c:s", "ass",
		"-attach", font, "-metadata:s:t", "mimetype=application/x-truetype-font", "-metadata:s:t", "filename=font.ttf",
		src)
	if outBytes, err := gen.CombinedOutput(); err != nil {
		t.Skipf("cannot generate test clip with this ffmpeg build: %v (%s)", err, outBytes)
	}

	rn := media.Runner{FFmpeg: ffmpegBin, FFprobe: ffprobeBin}
	insp, err := media.InspectFileWithBin(ctx, ffprobeBin, src, "Fonts.mkv", "")
	if err != nil {
		t.Fatalf("inspect source: %v", err)
	}
	if insp.Attachments != 1 {
		t.Fatalf("expected the source attachment to be detected, got %d", insp.Attachments)
	}
	remux, _ := media.FindPreset("audio-aac-remux")
	args, _, err := media.BuildFFmpegArgs(remux, media.HWSelection{Family: media.HWSoftware}, src, out, media.TranscodeOptions{Source: insp})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs: %v", err)
	}
	if stderr, err := rn.Run(ctx, args, insp.DurationSeconds, nil); err != nil {
		t.Fatalf("ffmpeg run failed: %v (%s)", err, stderr.Stderr)
	}
	got, err := media.InspectFileWithBin(ctx, ffprobeBin, out, "out.mkv", "matroska")
	if err != nil {
		t.Fatalf("inspect output: %v", err)
	}
	if got.Attachments != 1 {
		t.Fatalf("font attachment was lost in the converted file (attachments=%d)", got.Attachments)
	}
	if len(got.Subtitles) != 1 || len(got.Audio) != 1 || len(got.Video) != 1 {
		t.Fatalf("unexpected output streams: video=%d audio=%d subs=%d", len(got.Video), len(got.Audio), len(got.Subtitles))
	}
}
