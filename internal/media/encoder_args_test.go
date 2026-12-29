package media_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

// encoderFlags lists, per encoder, the only options the argument builder may emit after "-c:v <encoder>".
// Each list is restricted to options that encoder (or the generic encoding layer) actually implements, so
// a rate-control flag borrowed from another encoder family fails here instead of on a user's machine.
var encoderFlags = map[string][]string{
	"libx264":           {"-preset", "-crf", "-profile:v", "-pix_fmt"},
	"libx265":           {"-preset", "-crf", "-pix_fmt", "-tag:v", "-x265-params"},
	"libsvtav1":         {"-preset", "-crf", "-pix_fmt"},
	"h264_nvenc":        {"-preset", "-rc", "-cq", "-b:v", "-profile:v", "-pix_fmt", "-gpu"},
	"hevc_nvenc":        {"-preset", "-tune", "-rc", "-cq", "-b:v", "-profile:v", "-pix_fmt", "-tag:v", "-gpu"},
	"av1_nvenc":         {"-preset", "-rc", "-cq", "-b:v", "-pix_fmt", "-gpu"},
	"h264_qsv":          {"-global_quality", "-preset", "-profile:v", "-pix_fmt"},
	"hevc_qsv":          {"-global_quality", "-preset", "-profile:v", "-pix_fmt", "-tag:v"},
	"av1_qsv":           {"-global_quality", "-preset", "-pix_fmt"},
	"h264_vaapi":        {"-rc_mode", "-qp", "-profile:v"},
	"hevc_vaapi":        {"-rc_mode", "-qp", "-profile:v", "-tag:v"},
	"av1_vaapi":         {"-rc_mode", "-global_quality"},
	"h264_videotoolbox": {"-q:v", "-b:v", "-maxrate", "-profile:v", "-pix_fmt"},
	"hevc_videotoolbox": {"-q:v", "-b:v", "-maxrate", "-profile:v", "-pix_fmt", "-tag:v"},
}

type encoderCase struct {
	family   media.HWFamily
	codec    string
	bitDepth int
	quality  int
}

func buildEncoderCase(t *testing.T, c encoderCase, container string, src media.InspectResult) ([]string, media.Plan) {
	t.Helper()
	preset := media.OptimizerPreset{
		ID: "custom-args-check", Name: "Args Check", Container: container, VideoCodec: c.codec,
		BitDepth: c.bitDepth, Quality: c.quality, SpeedPreset: "balanced", AudioAction: "copy_or_aac",
	}
	hw := media.HWSelection{Family: c.family, DeviceIndex: 1}
	if c.family == media.HWVAAPI || c.family == media.HWQSV {
		hw.VAAPIDevice = "/dev/dri/renderD129"
	}
	dir := t.TempDir()
	args, plan, err := media.BuildFFmpegArgs(preset, hw, filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".out.tmp"), media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatalf("%+v: BuildFFmpegArgs: %v", c, err)
	}
	return args, plan
}

// videoEncoderOptions returns the option/value pairs between "-c:v <encoder>" and the first audio option.
func videoEncoderOptions(t *testing.T, args []string) (string, map[string]string) {
	t.Helper()
	opts := map[string]string{}
	enc := ""
	for i := 0; i < len(args); i++ {
		if args[i] != "-c:v" {
			continue
		}
		enc = args[i+1]
		for j := i + 2; j+1 < len(args); j += 2 {
			if strings.HasPrefix(args[j], "-c:a") || strings.HasPrefix(args[j], "-color") || args[j] == "-max_muxing_queue_size" || strings.HasPrefix(args[j], "-c:s") {
				break
			}
			opts[args[j]] = args[j+1]
		}
		break
	}
	if enc == "" {
		t.Fatalf("no -c:v in %v", args)
	}
	return enc, opts
}

func sdrSource() media.InspectResult {
	return media.InspectResult{
		Container: "matroska,webm", DurationSeconds: 60,
		Video: []media.VideoStream{{Index: 0, Codec: "mpeg2video", Width: 720, Height: 576, BitDepth: 8}},
		Audio: []media.AudioStream{{Index: 1, Codec: "ac3", Channels: 6, Language: "eng"}},
	}
}

func TestEveryEncoderOnlyReceivesOptionsItImplements(t *testing.T) {
	families := []media.HWFamily{media.HWSoftware, media.HWNVENC, media.HWQSV, media.HWVAAPI, media.HWVideoToolbox}
	for _, fam := range families {
		for _, codec := range []string{"h264", "hevc", "av1"} {
			if fam == media.HWVideoToolbox && codec == "av1" {
				continue
			}
			for _, depth := range []int{8, 10} {
				if codec == "h264" && depth == 10 {
					continue
				}
				for _, quality := range []int{0, 24} {
					c := encoderCase{family: fam, codec: codec, bitDepth: depth, quality: quality}
					args, plan := buildEncoderCase(t, c, "mp4", sdrSource())
					enc, opts := videoEncoderOptions(t, args)
					if enc != plan.Encoder {
						t.Errorf("%+v: plan reports %q but argv uses %q", c, plan.Encoder, enc)
					}
					allowed, known := encoderFlags[enc]
					if !known {
						t.Errorf("%+v: unexpected encoder %q", c, enc)
						continue
					}
					for flag := range opts {
						ok := false
						for _, a := range allowed {
							if a == flag {
								ok = true
							}
						}
						if !ok {
							t.Errorf("%+v: %s does not implement %s (argv %v)", c, enc, flag, args)
						}
					}
				}
			}
		}
	}
}

func TestQualitySettingReachesEveryEncoderRateControl(t *testing.T) {
	want := map[string]struct{ flag, value string }{
		"libx264":           {"-crf", "24"},
		"libx265":           {"-crf", "24"},
		"libsvtav1":         {"-crf", "24"},
		"h264_nvenc":        {"-cq", "24"},
		"hevc_nvenc":        {"-cq", "24"},
		"av1_nvenc":         {"-cq", "24"},
		"h264_qsv":          {"-global_quality", "24"},
		"hevc_qsv":          {"-global_quality", "24"},
		"av1_qsv":           {"-global_quality", "24"},
		"h264_vaapi":        {"-qp", "24"},
		"hevc_vaapi":        {"-qp", "24"},
		"av1_vaapi":         {"-global_quality", "96"},
		"h264_videotoolbox": {"-q:v", "66"},
		"hevc_videotoolbox": {"-q:v", "66"},
	}
	seen := map[string]bool{}
	for _, fam := range []media.HWFamily{media.HWSoftware, media.HWNVENC, media.HWQSV, media.HWVAAPI, media.HWVideoToolbox} {
		for _, codec := range []string{"h264", "hevc", "av1"} {
			if fam == media.HWVideoToolbox && codec == "av1" {
				continue
			}
			args, _ := buildEncoderCase(t, encoderCase{family: fam, codec: codec, bitDepth: 8, quality: 24}, "mp4", sdrSource())
			enc, opts := videoEncoderOptions(t, args)
			seen[enc] = true
			w := want[enc]
			if opts[w.flag] != w.value {
				t.Errorf("%s: quality 24 should become %s %s, got options %v", enc, w.flag, w.value, opts)
			}
		}
	}
	for enc := range want {
		if !seen[enc] {
			t.Errorf("encoder %s was never selected", enc)
		}
	}
}

func TestNVENCUsesConstantQualityVBRAndTheChosenGPU(t *testing.T) {
	for _, codec := range []string{"h264", "hevc", "av1"} {
		args, _ := buildEncoderCase(t, encoderCase{family: media.HWNVENC, codec: codec, bitDepth: 8}, "mp4", sdrSource())
		_, opts := videoEncoderOptions(t, args)
		if opts["-rc"] != "vbr" || opts["-b:v"] != "0" || opts["-cq"] == "" {
			t.Errorf("%s_nvenc: constant quality needs -rc vbr -cq N -b:v 0, got %v", codec, opts)
		}
		if opts["-gpu"] != "1" {
			t.Errorf("%s_nvenc: job must be pinned to the selected GPU index, got %v", codec, opts)
		}
		if strings.Contains(strings.Join(args, " "), "hwupload") {
			t.Errorf("%s_nvenc: NVENC takes software frames, no hwupload expected: %v", codec, args)
		}
	}
}

func TestVAAPIUploadsFramesInTheMatchingSurfaceFormat(t *testing.T) {
	for _, c := range []struct {
		codec  string
		depth  int
		format string
	}{{"h264", 8, "format=nv12,hwupload"}, {"hevc", 8, "format=nv12,hwupload"}, {"hevc", 10, "format=p010,hwupload"}, {"av1", 10, "format=p010,hwupload"}} {
		args, _ := buildEncoderCase(t, encoderCase{family: media.HWVAAPI, codec: c.codec, bitDepth: c.depth}, "mp4", sdrSource())
		joined := strings.Join(args, " ")
		devAt, inAt := strings.Index(joined, "-vaapi_device /dev/dri/renderD129"), strings.Index(joined, " -i file:")
		if devAt < 0 || devAt > inAt {
			t.Errorf("%s/%d-bit: -vaapi_device must come before the input: %s", c.codec, c.depth, joined)
		}
		vf := ""
		for i, a := range args {
			if a == "-vf" {
				vf = args[i+1]
			}
		}
		if !strings.HasSuffix(vf, c.format) {
			t.Errorf("%s/%d-bit: filter chain must end with %s, got %q", c.codec, c.depth, c.format, vf)
		}
		_, opts := videoEncoderOptions(t, args)
		if opts["-rc_mode"] != "CQP" {
			t.Errorf("%s/%d-bit: VAAPI constant quality needs -rc_mode CQP, got %v", c.codec, c.depth, opts)
		}
		if _, has := opts["-pix_fmt"]; has {
			t.Errorf("%s/%d-bit: -pix_fmt would undo the hardware surface upload: %v", c.codec, c.depth, opts)
		}
	}
}

func TestVAAPIDownscaleHappensBeforeTheUpload(t *testing.T) {
	src := sdrSource()
	src.Video[0].Width, src.Video[0].Height = 3840, 2160
	preset, _ := media.FindPreset("1080p-hevc-direct")
	dir := t.TempDir()
	args, _, err := media.BuildFFmpegArgs(preset, media.HWSelection{Family: media.HWVAAPI, VAAPIDevice: "/dev/dri/renderD128"}, filepath.Join(dir, "in.mkv"), filepath.Join(dir, ".out.tmp"), media.TranscodeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range args {
		if a == "-vf" && args[i+1] != "scale=-2:1080:flags=lanczos,format=p010,hwupload" {
			t.Fatalf("software scale must precede format+hwupload, got %q", args[i+1])
		}
	}
}

func TestQSVBindsToTheSelectedRenderNode(t *testing.T) {
	args, _ := buildEncoderCase(t, encoderCase{family: media.HWQSV, codec: "hevc", bitDepth: 10}, "mp4", sdrSource())
	joined := strings.Join(args, " ")
	initAt, inAt := strings.Index(joined, "-init_hw_device qsv=hw,child_device=/dev/dri/renderD129 -filter_hw_device hw"), strings.Index(joined, " -i file:")
	if initAt < 0 || initAt > inAt {
		t.Fatalf("QSV device init must come before the input: %s", joined)
	}
	_, opts := videoEncoderOptions(t, args)
	if opts["-profile:v"] != "main10" || opts["-pix_fmt"] != "p010le" {
		t.Fatalf("10-bit HEVC QSV needs main10 + p010le, got %v", opts)
	}
}

func TestTenBitOutputUsesTenBitPixelFormats(t *testing.T) {
	want := map[string]string{
		"libx265": "yuv420p10le", "libsvtav1": "yuv420p10le",
		"hevc_nvenc": "p010le", "av1_nvenc": "p010le", "hevc_qsv": "p010le", "av1_qsv": "p010le", "hevc_videotoolbox": "p010le",
	}
	for _, fam := range []media.HWFamily{media.HWSoftware, media.HWNVENC, media.HWQSV, media.HWVideoToolbox} {
		for _, codec := range []string{"hevc", "av1"} {
			if fam == media.HWVideoToolbox && codec == "av1" {
				continue
			}
			args, _ := buildEncoderCase(t, encoderCase{family: fam, codec: codec, bitDepth: 10}, "mp4", sdrSource())
			enc, opts := videoEncoderOptions(t, args)
			if opts["-pix_fmt"] != want[enc] {
				t.Errorf("%s 10-bit: want -pix_fmt %s, got %v", enc, want[enc], opts)
			}
		}
	}
}

func TestHEVCInMP4IsTaggedHvc1ForEveryEncoder(t *testing.T) {
	for _, fam := range []media.HWFamily{media.HWSoftware, media.HWNVENC, media.HWQSV, media.HWVAAPI, media.HWVideoToolbox} {
		args, _ := buildEncoderCase(t, encoderCase{family: fam, codec: "hevc", bitDepth: 10}, "mp4", sdrSource())
		enc, opts := videoEncoderOptions(t, args)
		if opts["-tag:v"] != "hvc1" {
			t.Errorf("%s: HEVC in MP4 must carry the hvc1 tag Apple players require, got %v", enc, opts)
		}
	}
}
