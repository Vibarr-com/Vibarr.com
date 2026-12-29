package media

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func planFor(t *testing.T, presetID, inName string, src InspectResult) ([]string, Plan) {
	t.Helper()
	dir := t.TempDir()
	preset, ok := FindPreset(presetID)
	if !ok {
		t.Fatalf("preset %s missing", presetID)
	}
	args, plan, err := BuildFFmpegArgs(preset, HWSelection{Family: HWSoftware}, filepath.Join(dir, inName), filepath.Join(dir, ".out.vibarr.tmp.1.mp4"), TranscodeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	return args, plan
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func hasWarning(plan Plan, part string) bool {
	for _, w := range plan.Warnings {
		if strings.Contains(w, part) {
			return true
		}
	}
	return false
}

func h264Source(audio ...AudioStream) InspectResult {
	return InspectResult{
		DurationSeconds: 60,
		Video:           []VideoStream{{Index: 0, Codec: "h264", Width: 1280, Height: 720}},
		Audio:           audio,
	}
}

func TestAudioThatAlreadyMatchesIsCopiedInsteadOfEncodedAgain(t *testing.T) {
	args, _ := planFor(t, "1080p-h264-compat", "a.mp4", h264Source(AudioStream{Index: 1, Codec: "aac", Channels: 2, Language: "eng"}))
	if got := argAfter(args, "-c:a:0"); got != "copy" {
		t.Fatalf("stereo AAC is what the profile asks for and must be copied, got -c:a:0 %q", got)
	}
	args, _ = planFor(t, "1080p-h264-compat", "a.mkv", h264Source(AudioStream{Index: 1, Codec: "aac", Channels: 6, Language: "eng"}))
	if argAfter(args, "-c:a:0") != "aac" || argAfter(args, "-ac:a:0") != "2" {
		t.Fatalf("5.1 AAC must still be mixed down to stereo for the compatibility profile: %v", args)
	}
}

func TestMonoAudioIsNotDoubledIntoStereo(t *testing.T) {
	for _, preset := range []string{"1080p-h264-compat", "1080p-hevc-direct", "audio-aac-remux"} {
		args, _ := planFor(t, preset, "a.mkv", h264Source(AudioStream{Index: 1, Codec: "opus", Channels: 1, Language: "eng"}))
		if argAfter(args, "-c:a:0") != "aac" || argAfter(args, "-ac:a:0") != "1" {
			t.Errorf("%s: a mono track should be encoded as mono AAC, got %v", preset, args)
		}
	}
}

func TestPlanNamesEveryKindOfStreamItLeavesBehind(t *testing.T) {
	src := h264Source(AudioStream{Index: 1, Codec: "aac", Channels: 2, Language: "eng"})
	src.Video = append(src.Video, VideoStream{Index: 2, Codec: "h264", Width: 640, Height: 360})
	src.CoverArt = 1
	src.DataStreams = 2
	_, plan := planFor(t, "1080p-hevc-direct", "a.mkv", src)
	for _, want := range []string{"1 embedded cover image(s) are not kept", "1 extra video stream(s) are not kept", "2 data stream(s)"} {
		if !hasWarning(plan, want) {
			t.Errorf("plan does not say %q: %v", want, plan.Warnings)
		}
	}
}

func TestInspectCountsCoverArtAndDataStreams(t *testing.T) {
	raw := []byte(`{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"10.0"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360},
		{"index":1,"codec_type":"video","codec_name":"mjpeg","width":600,"height":900,"disposition":{"attached_pic":1}},
		{"index":2,"codec_type":"data","codec_name":"bin_data"}]}`)
	res, err := AnalyzeStreamsJSON("a.mp4", 100, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Video) != 1 || res.CoverArt != 1 || res.DataStreams != 1 {
		t.Fatalf("got video=%d cover=%d data=%d, want 1/1/1", len(res.Video), res.CoverArt, res.DataStreams)
	}
}

func TestPlanWarnsWhenTheVideoIsAlreadyInTheTargetCodec(t *testing.T) {
	src := h264Source()
	src.Video[0].Codec = "hevc"
	if _, plan := planFor(t, "1080p-hevc-direct", "a.mkv", src); !hasWarning(plan, "already HEVC") {
		t.Fatalf("no warning for HEVC to HEVC: %v", plan.Warnings)
	}
	if _, plan := planFor(t, "1080p-hevc-direct", "a.mkv", h264Source()); hasWarning(plan, "already") {
		t.Fatalf("unexpected warning for H.264 to HEVC: %v", plan.Warnings)
	}
	src.Video[0].Height = 2160
	src.Video[0].Width = 3840
	if _, plan := planFor(t, "1080p-hevc-direct", "a.mkv", src); hasWarning(plan, "already HEVC") {
		t.Fatalf("a downscale is a real change and should not be warned about: %v", plan.Warnings)
	}
}

func TestPlanFlagsAConversionThatWouldChangeNothing(t *testing.T) {
	eng := AudioStream{Index: 1, Codec: "aac", Channels: 2, Language: "eng"}
	fre := AudioStream{Index: 2, Codec: "ac3", Channels: 6, Language: "fre"}
	cases := []struct {
		name, preset, file string
		src                InspectResult
		want               bool
	}{
		{"english only file through the track cleaner", "strip-non-english", "a.mkv", h264Source(eng), true},
		{"track cleaner with a foreign track to remove", "strip-non-english", "a.mkv", h264Source(eng, fre), false},
		{"track cleaner changing the container", "strip-non-english", "a.mp4", h264Source(eng), false},
		{"AAC file through the audio remux", "audio-aac-remux", "a.mp4", h264Source(eng), true},
		{"audio remux with a track to convert", "audio-aac-remux", "a.mkv", h264Source(fre), false},
		{"video re-encode", "1080p-hevc-direct", "a.mp4", h264Source(eng), false},
	}
	for _, c := range cases {
		_, plan := planFor(t, c.preset, c.file, c.src)
		if plan.NothingToDo != c.want {
			t.Errorf("%s: NothingToDo = %v, want %v", c.name, plan.NothingToDo, c.want)
		}
	}
}

// countingTool writes a POSIX stub that appends a line to a log on every run and then prints body.
func countingTool(t *testing.T, dir, name, body string) (bin, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub tools are POSIX shell scripts")
	}
	bin = filepath.Join(dir, name)
	log = filepath.Join(dir, name+".runs")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func runCount(log, containing string) int {
	b, _ := os.ReadFile(log)
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" && strings.Contains(line, containing) {
			n++
		}
	}
	return n
}

func TestInspectReadsAnUnchangedFileOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	probe, log := countingTool(t, dir, "ffprobe", `echo '{"format":{"format_name":"matroska,webm","duration":"10.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360}]}'`)
	src := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(src, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	settled := time.Now().Add(-time.Minute)
	if err := os.Chtimes(src, settled, settled); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		res, err := InspectFileWithBin(ctx, probe, src, "Film.mkv", "")
		if err != nil || len(res.Video) != 1 {
			t.Fatalf("inspect %d: %v %+v", i, err, res)
		}
	}
	if n := runCount(log, ""); n != 1 {
		t.Fatalf("ffprobe ran %d times for three looks at one unchanged file", n)
	}

	if err := os.WriteFile(src, []byte("a different video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(src, settled.Add(time.Second), settled.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectFileWithBin(ctx, probe, src, "Film.mkv", ""); err != nil {
		t.Fatal(err)
	}
	if n := runCount(log, ""); n != 2 {
		t.Fatalf("a changed file must be read again, ffprobe ran %d times in total", n)
	}
}

func TestAFileStillBeingWrittenIsReadEveryTime(t *testing.T) {
	dir := t.TempDir()
	probe, log := countingTool(t, dir, "ffprobe", `echo '{"format":{"format_name":"matroska,webm","duration":"10.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360}]}'`)
	src := filepath.Join(dir, "Fresh.mkv")
	if err := os.WriteFile(src, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := InspectFileWithBin(context.Background(), probe, src, "Fresh.mkv", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := runCount(log, ""); n != 2 {
		t.Fatalf("a file modified moments ago must not be answered from memory, ffprobe ran %d times", n)
	}
}

func resetDetectionCaches() {
	hwCacheMu.Lock()
	hwCache, hwCacheExpiry = HardwareCapabilities{}, time.Time{}
	hwCacheMu.Unlock()
	gpuCacheMu.Lock()
	gpuCache, gpuCacheStamp, gpuCacheExpiry = nil, "", time.Time{}
	gpuCacheMu.Unlock()
}

func TestHardwareAndDeviceDetectionRunOncePerCachePeriod(t *testing.T) {
	dir := t.TempDir()
	_, ffLog := countingTool(t, dir, "ffmpeg", `sleep 0.2; echo " V....D libx264              H.264"; echo " V....D libx265              H.265"`)
	countingTool(t, dir, "ffprobe", "")
	_, smiLog := countingTool(t, dir, "nvidia-smi", `echo "0, Test Card, 8192, 550.00"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	resetDetectionCaches()
	t.Cleanup(resetDetectionCaches)

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			DetectHardware(ctx)
		}()
	}
	wg.Wait()
	if n := runCount(ffLog, "-encoders"); n != 1 {
		t.Fatalf("six callers at once started %d encoder listings; they must share one", n)
	}

	for i := 0; i < 5; i++ {
		if got := DetectGPUs(ctx); len(got) == 0 || got[len(got)-1].ID != "cpu:0" {
			t.Fatalf("device list lost the CPU worker: %+v", got)
		}
	}
	if n := runCount(smiLog, ""); n != 1 {
		t.Fatalf("five device listings in a row queried the graphics driver %d times", n)
	}
}

func TestMP4TextSubtitlesAreConvertedForMatroskaOutput(t *testing.T) {
	src := h264Source(AudioStream{Index: 1, Codec: "aac", Channels: 2, Language: "eng"})
	src.Subtitles = []SubtitleStream{
		{Index: 2, Codec: "mov_text", Language: "eng"},
		{Index: 3, Codec: "subrip", Language: "eng"},
	}
	args, _ := planFor(t, "strip-non-english", "a.mp4", src)
	if got := argAfter(args, "-c:s:0"); got != "srt" {
		t.Fatalf("Matroska cannot store mov_text, so the track must become SRT; got -c:s:0 %q in %v", got, args)
	}
	if got := argAfter(args, "-c:s:1"); got != "" {
		t.Fatalf("a subtitle Matroska can store must still be copied, got -c:s:1 %q", got)
	}
}
