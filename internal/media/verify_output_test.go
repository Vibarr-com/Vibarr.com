package media_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

// probeStub writes a fake ffprobe that reports an MP4 with the given container, video and audio lengths.
func probeStub(t *testing.T, dir string, formatSec, videoSec, audioSec float64) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub ffprobe is a POSIX shell script")
	}
	path := filepath.Join(dir, fmt.Sprintf("ffprobe-%v-%v-%v", formatSec, videoSec, audioSec))
	script := fmt.Sprintf(`#!/bin/sh
echo '{"format":{"format_name":"mov,mp4","duration":"%v","size":"9"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,"duration":"%v"},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"duration":"%v"}]}'
`, formatSec, videoSec, audioSec)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func outputFile(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(dir, ".movie.vibarr.tmp.1.mp4")
	if err := os.WriteFile(out, []byte("converted"), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestVerifyOutputRejectsAFewPercentOfMissingVideo(t *testing.T) {
	dir := t.TempDir()
	out := outputFile(t, dir)
	expect := media.OutputExpectation{VideoSec: 900, LongestSec: 900, Audio: true}

	short := media.Runner{FFprobe: probeStub(t, dir, 858.7, 858.7, 858.7)}
	_, err := short.VerifyOutput(context.Background(), out, expect, "mp4")
	if err == nil {
		t.Fatal("an output missing the last 41 seconds of a 15 minute source was accepted")
	}
	if !strings.Contains(err.Error(), "shorter than the source") {
		t.Fatalf("error should say the output is shorter than the source, got: %v", err)
	}

	twoHours := media.OutputExpectation{VideoSec: 7200, LongestSec: 7200, Audio: true}
	cut := media.Runner{FFprobe: probeStub(t, dir, 7197, 7197, 7197)}
	if _, err := cut.VerifyOutput(context.Background(), out, twoHours, "mp4"); err == nil {
		t.Fatal("an output three seconds short of a two hour source was accepted")
	}
}

func TestVerifyOutputAcceptsContainerRoundingAndEncoderPadding(t *testing.T) {
	dir := t.TempDir()
	out := outputFile(t, dir)
	expect := media.OutputExpectation{VideoSec: 7200.0, LongestSec: 7200.021, Audio: true}
	rn := media.Runner{FFprobe: probeStub(t, dir, 7200.043, 7199.96, 7200.043)}
	if _, err := rn.VerifyOutput(context.Background(), out, expect, "mp4"); err != nil {
		t.Fatalf("sub-second differences must be accepted: %v", err)
	}
}

func TestVerifyOutputRejectsTruncatedVideoHiddenByFullLengthAudio(t *testing.T) {
	dir := t.TempDir()
	out := outputFile(t, dir)
	expect := media.OutputExpectation{VideoSec: 900, LongestSec: 900, Audio: true}
	rn := media.Runner{FFprobe: probeStub(t, dir, 900, 850, 900)}
	if _, err := rn.VerifyOutput(context.Background(), out, expect, "mp4"); err == nil {
		t.Fatal("video that ends 50 seconds early was accepted because the audio track is complete")
	}
}

func TestPlanExpectsTheLengthOfKeptStreamsOnly(t *testing.T) {
	strip, _ := media.FindPreset("strip-non-english")
	dir := t.TempDir()
	src := media.InspectResult{
		Container: "matroska,webm", DurationSeconds: 4294968.8,
		Video: []media.VideoStream{{Index: 0, Codec: "h264", Width: 1920, Height: 1080, DurationSeconds: 5400}},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "ac3", Channels: 6, Language: "eng", DurationSeconds: 5400.03},
			{Index: 2, Codec: "ac3", Channels: 2, Language: "fre", DurationSeconds: 5460},
		},
	}
	_, plan, err := media.BuildFFmpegArgs(strip, media.HWSelection{Family: media.HWSoftware}, filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".out.tmp"), media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Expect.VideoSec != 5400 || plan.Expect.LongestSec != 5400.03 || !plan.Expect.Audio {
		t.Fatalf("expected the kept video (5400s) and English audio (5400.03s) to set the target, got %+v", plan.Expect)
	}

	src.Video[0].DurationSeconds = 0
	src.DurationSeconds = 5460
	_, plan, err = media.BuildFFmpegArgs(strip, media.HWSelection{Family: media.HWSoftware}, filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".out.tmp"), media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Expect.VideoSec != 0 || plan.Expect.LongestSec != 5460 {
		t.Fatalf("without a video stream length the container length is the target, got %+v", plan.Expect)
	}
}

func TestInspectReadsStreamLengthsFromMP4FieldsAndMatroskaTags(t *testing.T) {
	raw := []byte(`{"format":{"format_name":"matroska,webm","duration":"20.021"},"streams":[
	 {"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":240,"tags":{"DURATION":"00:00:20.000000000"}},
	 {"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"DURATION-eng":"01:02:03.500000000"}},
	 {"index":2,"codec_type":"audio","codec_name":"aac","channels":2,"duration":"19.5"},
	 {"index":3,"codec_type":"audio","codec_name":"aac","channels":2}]}`)
	res, err := media.AnalyzeStreamsJSON("a.mkv", 100, raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Video[0].DurationSeconds != 20 {
		t.Errorf("video length from DURATION tag: got %v", res.Video[0].DurationSeconds)
	}
	if res.Audio[0].DurationSeconds != 3723.5 || res.Audio[1].DurationSeconds != 19.5 || res.Audio[2].DurationSeconds != 0 {
		t.Errorf("audio lengths: got %v %v %v", res.Audio[0].DurationSeconds, res.Audio[1].DurationSeconds, res.Audio[2].DurationSeconds)
	}
}

func TestRunReportsInputThatEndedEarlyEvenThoughFFmpegExitsZero(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	stub := func(name, stderrLine string) media.Runner {
		path := filepath.Join(dir, name)
		script := "#!/bin/sh\necho 'out_time_us=1000000'\necho 'progress=end'\n"
		if stderrLine != "" {
			script += "echo '" + stderrLine + "' >&2\n"
		}
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return media.Runner{FFmpeg: path}
	}
	res, err := stub("cut", "[in#0/matroska,webm @ 0x13f616560] File ended prematurely").Run(context.Background(), nil, 10, nil)
	if err != nil || !res.ReadFailed {
		t.Fatalf("a prematurely ended input must be reported: res=%+v err=%v", res, err)
	}
	res, err = stub("holed", "[h264 @ 0x130863190] error while decoding MB 19 7").Run(context.Background(), nil, 10, nil)
	if err != nil || !res.SourceDamaged || res.ReadFailed {
		t.Fatalf("undecodable sections must be reported as damage: res=%+v err=%v", res, err)
	}
	res, err = stub("clean", "Svt[info]: SVT [version]: SVT-AV1 Encoder Lib").Run(context.Background(), nil, 10, nil)
	if err != nil || res.ReadFailed || res.SourceDamaged {
		t.Fatalf("encoder banners are not input errors: res=%+v err=%v", res, err)
	}
}
