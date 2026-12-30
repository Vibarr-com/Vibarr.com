package media

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// benchProbeJSON is what ffprobe prints for a typical film: one video stream, three audio tracks,
// eight subtitle tracks and a cover image.
func benchProbeJSON() []byte {
	var b strings.Builder
	b.WriteString(`{"format":{"format_name":"matroska,webm","format_long_name":"Matroska / WebM","duration":"7200.000000","size":"8000000000","bit_rate":"8888888"},"streams":[`)
	b.WriteString(`{"index":0,"codec_type":"video","codec_name":"hevc","profile":"Main 10","width":3840,"height":2160,"pix_fmt":"yuv420p10le","color_transfer":"smpte2084","color_primaries":"bt2020","color_space":"bt2020nc","r_frame_rate":"24000/1001","avg_frame_rate":"24000/1001","disposition":{"default":1},"tags":{"DURATION":"02:00:00.000000000"}}`)
	for i := 1; i <= 3; i++ {
		b.WriteString(`,{"index":` + strconv.Itoa(i) + `,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1(side)","sample_rate":"48000","bit_rate":"640000","disposition":{"default":0},"tags":{"language":"eng","title":"Surround","DURATION":"02:00:00.032000000"}}`)
	}
	for i := 4; i <= 11; i++ {
		b.WriteString(`,{"index":` + strconv.Itoa(i) + `,"codec_type":"subtitle","codec_name":"subrip","disposition":{"default":0,"forced":0},"tags":{"language":"fre","title":"Full","DURATION":"01:58:00.000000000"}}`)
	}
	b.WriteString(`,{"index":12,"codec_type":"video","codec_name":"mjpeg","width":600,"height":900,"disposition":{"attached_pic":1},"tags":{"filename":"cover.jpg"}}]}`)
	return []byte(b.String())
}

func BenchmarkAnalyzeStreamsJSON(b *testing.B) {
	raw := benchProbeJSON()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := AnalyzeStreamsJSON("Movies/Film (2020)/Film (2020).mkv", 8_000_000_000, raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFindPreset(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := FindPreset("strip-non-english"); !ok {
			b.Fatal("preset missing")
		}
	}
}

// BenchmarkInspectSameFile measures inspecting one unchanged file again, which a single conversion does
// for the dry run, when it is queued and when it starts.
func BenchmarkInspectSameFile(b *testing.B) {
	if runtime.GOOS == "windows" {
		b.Skip("stub ffprobe is a POSIX shell script")
	}
	dir := b.TempDir()
	jsonPath := filepath.Join(dir, "probe.json")
	if err := os.WriteFile(jsonPath, benchProbeJSON(), 0o644); err != nil {
		b.Fatal(err)
	}
	stub := filepath.Join(dir, "ffprobe")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat '"+jsonPath+"'\n"), 0o755); err != nil {
		b.Fatal(err)
	}
	src := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(src, []byte("video"), 0o644); err != nil {
		b.Fatal(err)
	}
	settled := time.Now().Add(-time.Minute)
	if err := os.Chtimes(src, settled, settled); err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := InspectFileWithBin(ctx, stub, src, "Film.mkv", ""); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDetectGPUs measures the device inventory the convert lane asks for whenever it has work.
func BenchmarkDetectGPUs(b *testing.B) {
	ctx := context.Background()
	DetectGPUs(ctx)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		DetectGPUs(ctx)
	}
}
