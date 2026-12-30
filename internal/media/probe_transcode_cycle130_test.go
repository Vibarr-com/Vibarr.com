package media_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestAnalyzeProbeJSONAcceptsCroppedUltrawide4K(t *testing.T) {
	// Real 2.40:1 / 2.55:1 / 2.76:1 cropped 4K Blu-ray encodes have width=3840 and height<1600.
	ultrawide4K := []byte(`{
		"format": {"duration": "8400.0", "size": "28000000000"},
		"streams": [
			{"codec_type": "video", "codec_name": "hevc", "width": 3840, "height": 1588, "color_transfer": "smpte2084"},
			{"codec_type": "audio", "codec_name": "truehd", "tags": {"language": "eng"}}
		]
	}`)
	res, err := media.AnalyzeProbeJSON("/data/media/Interstellar.2014.2160p.HDR.REMUX.mkv", 28_000_000_000, ultrawide4K, 100.0)
	if err != nil {
		t.Fatalf("AnalyzeProbeJSON: %v", err)
	}
	if !res.VerifiedOK {
		t.Fatalf("expected cropped ultrawide 3840x1588 4K encode to pass VerifiedOK, warnings=%v", res.Warnings)
	}
	if res.MeasuredResolution != "2160p" {
		t.Fatalf("expected MeasuredResolution=2160p, got %q", res.MeasuredResolution)
	}

	// Genuine fake 4K (1920x1080 labeled 2160p) must still fail verification.
	fake4K := []byte(`{
		"format": {"duration": "8400.0", "size": "6000000000"},
		"streams": [
			{"codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080, "color_transfer": "bt709"},
			{"codec_type": "audio", "codec_name": "aac", "tags": {"language": "eng"}}
		]
	}`)
	resFake, err := media.AnalyzeProbeJSON("/data/media/Fake.Movie.2026.2160p.WEB-DL.mkv", 6_000_000_000, fake4K, 100.0)
	if err != nil {
		t.Fatalf("AnalyzeProbeJSON fake4K: %v", err)
	}
	if resFake.VerifiedOK {
		t.Fatalf("expected fake 1920x1080 labeled 2160p to fail VerifiedOK")
	}
}

func TestBuildFFmpegArgsOddDimensionsAndMP4AudioFallback(t *testing.T) {
	dir := t.TempDir()
	inAbs := filepath.Join(dir, "cropped.mkv")
	outAbs := filepath.Join(dir, ".tmp.mp4")

	// 1. Odd height (1920x803) without downscale must emit even-dimension scale filter so 4:2:0 encoders don't crash.
	oddSrc := sampleInspect("", 0, 803)
	oddSrc.Video[0].Width = 1920
	hevcPreset, _ := media.FindPreset("1080p-hevc-direct")
	args, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: oddSrc})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs odd height: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "scale=trunc(iw/2)*2:trunc(ih/2)*2") {
		t.Fatalf("expected even-dimension scale guard for 1920x803, got: %v", args)
	}

	// 2. Odd width (1279x720) with VAAPI must place scale BEFORE format=p010,hwupload.
	oddW := sampleInspect("", 0, 720)
	oddW.Video[0].Width = 1279
	vaArgs, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWVAAPI, VAAPIDevice: "/dev/dri/renderD128"}, inAbs, outAbs, media.TranscodeOptions{Source: oddW})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs odd width VAAPI: %v", err)
	}
	vaJoined := strings.Join(vaArgs, " ")
	if !strings.Contains(vaJoined, "scale=trunc(iw/2)*2:trunc(ih/2)*2,format=p010,hwupload") {
		t.Fatalf("expected even scale before VAAPI hwupload, got: %v", vaArgs)
	}

	// 3. Custom MP4 profile with AudioAction="copy" must convert TrueHD/DTS/PCM to AAC instead of crashing MP4 muxer,
	// while still copying MP4-safe AAC tracks untouched.
	customMP4 := media.OptimizerPreset{
		ID:           "custom-mp4-copy",
		Name:         "Custom MP4 Copy",
		Container:    "mp4",
		VideoCodec:   "hevc",
		MaxHeight:    1080,
		Quality:      24,
		SpeedPreset:  "balanced",
		BitDepth:     10,
		AudioAction:  "copy",
		SubtitleMode: "keep_compatible",
	}
	srcAudio := sampleInspect("", 0, 1080)
	srcAudio.Video[0].Width = 1920
	srcAudio.Audio = []media.AudioStream{
		{Index: 1, Codec: "truehd", Channels: 8, Language: "eng", Default: true},
		{Index: 2, Codec: "aac", Channels: 2, Language: "eng"},
		{Index: 3, Codec: "dts", Channels: 6, Language: "fre"},
	}
	mp4Args, plan, err := media.BuildFFmpegArgs(customMP4, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: srcAudio})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs custom MP4 copy: %v", err)
	}
	mp4Joined := strings.Join(mp4Args, " ")
	if !strings.Contains(mp4Joined, "-c:a:0 aac -ac:a:0 6") {
		t.Fatalf("expected TrueHD track 0 to fall back to 6ch AAC in MP4, got: %v", mp4Args)
	}
	if !strings.Contains(mp4Joined, "-c:a:1 copy") {
		t.Fatalf("expected AAC track 1 to stream-copy in MP4, got: %v", mp4Args)
	}
	if !strings.Contains(mp4Joined, "-c:a:2 aac -ac:a:2 6") {
		t.Fatalf("expected DTS track 2 to fall back to 6ch AAC in MP4, got: %v", mp4Args)
	}
	warnText := strings.Join(plan.Warnings, " | ")
	if !strings.Contains(warnText, "TRUEHD") || !strings.Contains(warnText, "DTS") {
		t.Fatalf("expected MP4 audio conversion warnings, got: %v", plan.Warnings)
	}

	// 4. Same AudioAction="copy" into MKV container must still copy TrueHD & DTS verbatim.
	customMKV := customMP4
	customMKV.ID = "custom-mkv-copy"
	customMKV.Container = "mkv"
	mkvOut := filepath.Join(dir, ".tmp.mkv")
	mkvArgs, _, err := media.BuildFFmpegArgs(customMKV, media.HWSelection{Family: media.HWSoftware}, inAbs, mkvOut, media.TranscodeOptions{Source: srcAudio})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs custom MKV copy: %v", err)
	}
	mkvJoined := strings.Join(mkvArgs, " ")
	if !strings.Contains(mkvJoined, "-c:a:0 copy") || !strings.Contains(mkvJoined, "-c:a:2 copy") {
		t.Fatalf("expected MKV container to copy TrueHD and DTS verbatim, got: %v", mkvArgs)
	}
}
