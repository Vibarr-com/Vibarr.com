package media_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func sampleInspect(hdr string, dvProf int, height int) media.InspectResult {
	return media.InspectResult{
		RelPath:         "Movies/Test.mkv",
		Container:       "matroska,webm",
		DurationSeconds: 120,
		SizeBytes:       5 * 1024 * 1024 * 1024,
		Video: []media.VideoStream{{
			Index:          0,
			Codec:          "hevc",
			Width:          3840,
			Height:         height,
			BitDepth:       10,
			ColorPrimaries: "bt2020",
			ColorTransfer:  "smpte2084",
			ColorSpace:     "bt2020nc",
			HDR:            hdr,
			DVProfile:      dvProf,
		}},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "truehd", Channels: 8, Language: "eng", Title: "-f lavfi -i evil", Default: true},
			{Index: 2, Codec: "aac", Channels: 2, Language: "jpn", Title: "Japanese"},
		},
		Subtitles: []media.SubtitleStream{
			{Index: 3, Codec: "subrip", Language: "eng", Title: "English"},
			{Index: 4, Codec: "hdmv_pgs_subtitle", Language: "eng", ImageBased: true},
		},
	}
}

func TestBuildFFmpegArgsSecurityAndPresets(t *testing.T) {
	hevcPreset, _ := media.FindPreset("1080p-hevc-direct")
	h264Preset, _ := media.FindPreset("1080p-h264-compat")
	stripPreset, _ := media.FindPreset("strip-non-english")

	// 1. Injection & hostile paths/titles
	inAbs := filepath.Join(t.TempDir(), "concat:a|b.mkv")
	outAbs := filepath.Join(t.TempDir(), ".tmp.mp4")
	src := sampleInspect("HDR10", 0, 2160)
	args, plan, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs valid: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-protocol_whitelist file -f matroska -i file:"+inAbs) {
		t.Fatalf("missing hardened input prefix in args: %v", args)
	}
	if strings.Contains(joined, "lavfi") || strings.Contains(joined, "evil") {
		t.Fatalf("stream title leaked into argv: %v", args)
	}
	if !strings.Contains(joined, "scale=-2:1080:flags=lanczos") {
		t.Fatalf("expected 4K->1080p scale filter, got %v", args)
	}
	if !strings.Contains(joined, "-color_trc smpte2084") {
		t.Fatalf("expected HDR10 color tags preserved, got %v", args)
	}
	if len(plan.Warnings) == 0 {
		t.Fatalf("expected warning about dropped PGS image subtitles in mp4")
	}

	// 2. Hostile color_transfer value dropped
	badColor := sampleInspect("HDR10", 0, 720)
	badColor.Video[0].ColorTransfer = "evil_trc;rm -rf /"
	args720, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: badColor})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs 720p: %v", err)
	}
	j720 := strings.Join(args720, " ")
	if strings.Contains(j720, "evil_trc") || strings.Contains(j720, "-vf") {
		t.Fatalf("hostile color or unexpected -vf on 720p: %v", args720)
	}

	// 3. Newline/relative path rejected
	if _, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, "/tmp/a\n.mkv", outAbs, media.TranscodeOptions{Source: src}); err == nil {
		t.Fatalf("expected newline path to fail")
	}
	if _, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, "relative.mkv", outAbs, media.TranscodeOptions{Source: src}); err == nil {
		t.Fatalf("expected relative path to fail")
	}

	// 4. HDR + h264-compat -> ErrHDRNeedsHEVC; DV P5 -> ErrDVP5Unsupported
	if _, _, err := media.BuildFFmpegArgs(h264Preset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: src}); !errors.Is(err, media.ErrHDRNeedsHEVC) {
		t.Fatalf("expected ErrHDRNeedsHEVC, got %v", err)
	}
	dv5 := sampleInspect("DV", 5, 2160)
	if _, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: dv5}); !errors.Is(err, media.ErrDVP5Unsupported) {
		t.Fatalf("expected ErrDVP5Unsupported, got %v", err)
	}

	// 5. Wrong stream index (subtitle index passed as audio) -> error
	if _, _, err := media.BuildFFmpegArgs(hevcPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{
		Source: src, AudioIndexes: []int{3},
	}); err == nil {
		t.Fatalf("expected subtitle index in AudioIndexes to fail")
	}

	// 6. strip-non-english with no English audio -> error
	noEng := sampleInspect("", 0, 1080)
	noEng.Audio = []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2, Language: "jpn"}}
	if _, _, err := media.BuildFFmpegArgs(stripPreset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: noEng}); err == nil {
		t.Fatalf("expected strip-non-english without English audio to fail")
	}
}

func TestSelectEncoder(t *testing.T) {
	caps := media.HardwareCapabilities{
		Encoders:        []string{"hevc_nvenc", "libx265", "libx264"},
		WorkingEncoders: []string{"libx265", "libx264"}, // nvenc listed but NOT working
	}
	sel, err := media.SelectEncoder(caps, media.HWAuto, "hevc")
	if err != nil || sel.Family != media.HWSoftware {
		t.Fatalf("expected software fallback when nvenc not working, got %+v err=%v", sel, err)
	}
	if _, err := media.SelectEncoder(caps, media.HWNVENC, "hevc"); err == nil {
		t.Fatalf("expected explicit unavailable nvenc to fail")
	}
}

func TestParseProgress(t *testing.T) {
	feed := "frame=10\nfps=N/A\nout_time_us=-5\nspeed=N/A\nprogress=continue\n" +
		"frame=120\nfps=120.5\nout_time_us=50000000\nspeed=2.5x\ntotal_size=1024000\nprogress=continue\n" +
		"frame=240\nfps=140.0\nout_time_us=105000000\nspeed=3.0x\nprogress=end\n" +
		"truncated_line_no_eq"

	var got []media.Progress
	if err := media.ParseProgress(strings.NewReader(feed), 100.0, func(p media.Progress) { got = append(got, p) }); err != nil {
		t.Fatalf("ParseProgress: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 progress updates, got %d", len(got))
	}
	if got[1].Pct != 50.0 || got[1].Speed != 2.5 || got[1].ETAS != 20 {
		t.Fatalf("unexpected mid progress: %+v", got[1])
	}
	if got[2].Pct != 99.5 || !got[2].Done {
		t.Fatalf("expected final progress clamped to 99.5 & Done=true, got %+v", got[2])
	}
}

func TestCompatHintsAndVerdictOrdering(t *testing.T) {
	src := sampleInspect("DV", 5, 2160)
	verdict, hints := media.Compat(src)
	if verdict != "transcode_audio" {
		t.Fatalf("expected verdict transcode_audio for HEVC+TrueHD, got %q", verdict)
	}
	codes := map[string]bool{}
	for _, h := range hints {
		codes[h.Code] = true
	}
	for _, want := range []string{"dv_p5", "audio_transcode", "image_subs"} {
		if !codes[want] {
			t.Errorf("expected hint code %q in %+v", want, hints)
		}
	}

	// Clean MP4 H.264 8-bit + AAC -> direct_play
	dp := media.InspectResult{
		Container: "mov,mp4,m4a", DurationSeconds: 3600,
		Video: []media.VideoStream{{Index: 0, Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8}},
		Audio: []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2, Language: "eng"}},
	}
	v2, _ := media.Compat(dp)
	if v2 != "direct_play" {
		t.Fatalf("expected direct_play, got %q", v2)
	}
}

func TestRunnerFakeFFmpegAndVerifyOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	dir := t.TempDir()
	outTmp := filepath.Join(dir, ".out.vibarr.tmp.1.mp4")

	fakeFFmpeg := filepath.Join(dir, "fake-ffmpeg")
	script := "#!/bin/sh\n" +
		"echo 'fps=60.0'\necho 'out_time_us=50000000'\necho 'speed=2.0x'\necho 'progress=continue'\n" +
		"echo 'fps=60.0'\necho 'out_time_us=100000000'\necho 'speed=2.0x'\necho 'progress=end'\n" +
		"printf 'mp4data' > '" + outTmp + "'\n"
	_ = os.WriteFile(fakeFFmpeg, []byte(script), 0o755)

	fakeFFprobeOK := filepath.Join(dir, "fake-ffprobe-ok")
	_ = os.WriteFile(fakeFFprobeOK, []byte(`#!/bin/sh
echo '{"format":{"format_name":"mp4","duration":"100.0","size":"7"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2}]}'
`), 0o755)

	fakeFFprobeShort := filepath.Join(dir, "fake-ffprobe-short")
	_ = os.WriteFile(fakeFFprobeShort, []byte(`#!/bin/sh
echo '{"format":{"format_name":"mp4","duration":"50.0","size":"7"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080}]}'
`), 0o755)

	rn := media.Runner{FFmpeg: fakeFFmpeg, FFprobe: fakeFFprobeOK}
	var ticks int
	if _, err := rn.Run(context.Background(), []string{"-version"}, 100.0, func(p media.Progress) { ticks++ }); err != nil {
		t.Fatalf("Runner.Run: %v", err)
	}
	if ticks != 2 {
		t.Fatalf("expected 2 progress callbacks, got %d", ticks)
	}

	expect := media.OutputExpectation{LongestSec: 100.0, Audio: true}
	if sz, err := rn.VerifyOutput(context.Background(), outTmp, expect, "mp4"); err != nil || sz != 7 {
		t.Fatalf("VerifyOutput OK failed: sz=%d err=%v", sz, err)
	}

	rnShort := media.Runner{FFmpeg: fakeFFmpeg, FFprobe: fakeFFprobeShort}
	if _, err := rnShort.VerifyOutput(context.Background(), outTmp, media.OutputExpectation{LongestSec: 100.0}, "mp4"); err == nil {
		t.Fatalf("expected VerifyOutput to reject an output half as long as the source")
	}
}
