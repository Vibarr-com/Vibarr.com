package media_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestSelectEncoderUsesDetectedVAAPIDevice(t *testing.T) {
	caps := media.HardwareCapabilities{
		VAAPIDevice:     "/dev/dri/renderD129",
		Encoders:        []string{"hevc_vaapi", "av1_vaapi", "libx265"},
		WorkingEncoders: []string{"hevc_vaapi", "av1_vaapi", "libx265"},
	}
	selAuto, err := media.SelectEncoder(caps, media.HWAuto, "hevc")
	if err != nil {
		t.Fatalf("SelectEncoder auto: %v", err)
	}
	if selAuto.Family != media.HWVAAPI || selAuto.VAAPIDevice != "/dev/dri/renderD129" {
		t.Fatalf("expected VAAPI /dev/dri/renderD129, got %+v", selAuto)
	}
	selExplicit, err := media.SelectEncoder(caps, media.HWVAAPI, "av1")
	if err != nil {
		t.Fatalf("SelectEncoder explicit vaapi: %v", err)
	}
	if selExplicit.VAAPIDevice != "/dev/dri/renderD129" {
		t.Fatalf("expected explicit VAAPI /dev/dri/renderD129, got %+v", selExplicit)
	}
}

func TestAV1PresetDVGuardHDRTagsAndVAAPI10Bit(t *testing.T) {
	av1Preset, ok := media.FindPreset("1080p-av1-compact")
	if !ok {
		t.Fatal("1080p-av1-compact preset missing")
	}
	inAbs := filepath.Join(t.TempDir(), "movie.mkv")
	outAbs := filepath.Join(t.TempDir(), ".tmp.mp4")

	// 1. Dolby Vision Profile 5 must be rejected on AV1 just like HEVC
	dv5 := sampleInspect("DV", 5, 2160)
	if _, _, err := media.BuildFFmpegArgs(av1Preset, media.HWSelection{Family: media.HWSoftware}, inAbs, outAbs, media.TranscodeOptions{Source: dv5}); !errors.Is(err, media.ErrDVP5Unsupported) {
		t.Fatalf("expected ErrDVP5Unsupported on AV1 DV P5, got %v", err)
	}

	// 2. Dolby Vision Profile 8.1 warns & preserves HDR10 color tags on AV1
	dv8 := sampleInspect("DV", 8, 2160)
	args, plan, err := media.BuildFFmpegArgs(av1Preset, media.HWSelection{Family: media.HWVAAPI, VAAPIDevice: "/dev/dri/renderD129"}, inAbs, outAbs, media.TranscodeOptions{Source: dv8})
	if err != nil {
		t.Fatalf("BuildFFmpegArgs AV1 DV8 VAAPI: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-vaapi_device /dev/dri/renderD129",
		"format=p010,hwupload",
		"-color_primaries bt2020",
		"-color_trc smpte2084",
		"-colorspace bt2020nc",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in AV1 args, got: %s", want, joined)
		}
	}
	foundDVWarn := false
	for _, w := range plan.Warnings {
		if strings.Contains(w, "Dolby Vision RPU dropped") {
			foundDVWarn = true
			break
		}
	}
	if !foundDVWarn {
		t.Fatalf("expected DV RPU warning on AV1 DV8, got %+v", plan.Warnings)
	}
}

func TestGPUDeviceSupportsCodec(t *testing.T) {
	rtx3080 := media.GPUDevice{
		ID:      "cuda:0",
		Formats: media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "unavailable"},
	}
	rtx4090 := media.GPUDevice{
		ID:      "cuda:1",
		Formats: media.FormatSupport{H264: "hardware", HEVC: "hardware", AV1: "hardware"},
	}
	if rtx3080.SupportsCodec("av1") {
		t.Fatal("RTX 3080 must not advertise AV1 support")
	}
	if !rtx3080.SupportsCodec("hevc") || !rtx3080.SupportsCodec("copy") {
		t.Fatal("RTX 3080 must support hevc and copy")
	}
	if !rtx4090.SupportsCodec("av1") {
		t.Fatal("RTX 4090 must support av1")
	}
}
