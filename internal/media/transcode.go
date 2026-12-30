package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

var (
	ErrHDRNeedsHEVC    = errors.New("this file is HDR or Dolby Vision, which an H.264 or 8-bit profile would turn into washed-out colours; use a 10-bit HEVC or AV1 profile such as 1080p-hevc-direct instead")
	ErrDVP5Unsupported = errors.New("Dolby Vision Profile 5 lacks an HDR10 base layer and cannot be transcoded without tone-mapping")
)

type HWFamily string

const (
	HWAuto         HWFamily = "auto"
	HWSoftware     HWFamily = "software"
	HWVideoToolbox HWFamily = "videotoolbox"
	HWNVENC        HWFamily = "nvenc"
	HWQSV          HWFamily = "qsv"
	HWVAAPI        HWFamily = "vaapi"
)

type HWSelection struct {
	Family      HWFamily `json:"family"`
	DeviceID    string   `json:"device_id,omitempty"`
	DeviceIndex int      `json:"device_index,omitempty"`
	VAAPIDevice string   `json:"vaapi_device,omitempty"`
}

type OptimizerPreset struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Builtin       bool   `json:"builtin"`
	Container     string `json:"container"`
	VideoCodec    string `json:"video_codec"`
	MaxHeight     int    `json:"max_height,omitempty"`
	Quality       int    `json:"quality,omitempty"`
	SpeedPreset   string `json:"speed_preset,omitempty"`
	BitDepth      int    `json:"bit_depth,omitempty"`
	AudioAction   string `json:"audio_action"`
	AudioBitrateK int    `json:"audio_bitrate_k,omitempty"`
	SubtitleMode  string `json:"subtitle_mode,omitempty"`
	// SizeGuard decides what happens when a conversion that replaces the original does not make the file
	// smaller: "keep_smaller" keeps the original and discards the conversion, "off" replaces it regardless.
	SizeGuard string `json:"size_guard,omitempty"`
}

const (
	SizeGuardKeepSmaller = "keep_smaller"
	SizeGuardOff         = "off"
)

// defaultSizeGuard protects the original for profiles whose point is a smaller file (HEVC and AV1
// re-encodes). Compatibility conversions and stream copies are expected to grow or stay the same size.
func defaultSizeGuard(videoCodec string) string {
	if videoCodec == "hevc" || videoCodec == "av1" {
		return SizeGuardKeepSmaller
	}
	return SizeGuardOff
}

type HardwareCapabilities struct {
	FFmpegAvailable  bool     `json:"ffmpeg_available"`
	FFprobeAvailable bool     `json:"ffprobe_available"`
	RecommendedHW    string   `json:"recommended_hw"`
	VAAPIDevice      string   `json:"vaapi_device,omitempty"`
	Encoders         []string `json:"encoders"`
	WorkingEncoders  []string `json:"working_encoders"`
}

type TranscodeOptions struct {
	Source            InspectResult
	AudioIndexes      []int
	SubtitleIndexes   []int
	SampleStartSec    float64 // optional seek offset in seconds for sample test-convert mode
	SampleDurationSec float64 // >0 encodes a bounded test sample clip (5..60s) for review
}

type Plan struct {
	Encoder           string   `json:"encoder"`
	Container         string   `json:"container"`
	OutExt            string   `json:"out_ext"`
	VideoSummary      string   `json:"video_summary,omitempty"`
	AudioSummary      string   `json:"audio_summary,omitempty"`
	SubtitleSummary   string   `json:"subtitle_summary,omitempty"`
	SampleStartSec    float64  `json:"sample_start_s,omitempty"`
	SampleDurationSec float64  `json:"sample_duration_s,omitempty"`
	Warnings          []string `json:"warnings"`
	// KeepsOriginalIfNotSmaller is set when a replace-original run discards a result that is not smaller.
	KeepsOriginalIfNotSmaller bool `json:"keeps_original_if_not_smaller"`
	// NothingToDo is set when every stream would be copied unchanged into the same kind of file.
	NothingToDo bool `json:"nothing_to_do"`
	// Expect is what the finished file is verified against before it may replace anything.
	Expect OutputExpectation `json:"-"`
}

// OutputExpectation describes a complete conversion of the streams a plan keeps.
type OutputExpectation struct {
	VideoSec   float64 // length of the source video stream (0 = the container does not say)
	LongestSec float64 // length of the longest stream that is kept (0 = unknown)
	Audio      bool    // at least one audio stream is kept
}

// expectedOutput derives the lengths a faithful conversion must reach from the streams that are kept,
// so a longer audio track that is dropped, or a subtitle with a bogus timestamp, cannot skew the check.
func expectedOutput(src InspectResult, v VideoStream, kept []AudioStream) OutputExpectation {
	exp := OutputExpectation{Audio: len(kept) > 0}
	videoSec := v.DurationSeconds
	if src.DurationSeconds > 0 && videoSec > src.DurationSeconds {
		videoSec = src.DurationSeconds
	}
	exp.VideoSec = videoSec
	longest := videoSec
	allKnown := videoSec > 0
	for _, a := range kept {
		if a.DurationSeconds <= 0 {
			allKnown = false
		}
		if a.DurationSeconds > longest {
			longest = a.DurationSeconds
		}
	}
	if !allKnown || (src.DurationSeconds > 0 && longest > src.DurationSeconds) {
		longest = src.DurationSeconds
	}
	exp.LongestSec = longest
	return exp
}

var aliasPreset = map[string]string{
	"direct-play-mp4": "1080p-h264-compat",
	"compact-hevc":    "1080p-hevc-direct",
}

func NormalizePresetID(id string) (string, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	if mapped, ok := aliasPreset[id]; ok {
		id = mapped
	}
	for _, p := range builtinPresets {
		if p.ID == id {
			return id, true
		}
	}
	return "", false
}

func FindPreset(id string) (OptimizerPreset, bool) {
	norm, ok := NormalizePresetID(id)
	if !ok {
		return OptimizerPreset{}, false
	}
	for _, p := range builtinPresets {
		if p.ID == norm {
			return p, true
		}
	}
	return OptimizerPreset{}, false
}

// BuiltinOptimizerPresets provides 5 safe, zero-node-graph presets.
func BuiltinOptimizerPresets() []OptimizerPreset {
	return slices.Clone(builtinPresets)
}

var builtinPresets = []OptimizerPreset{
	{
		ID:           "1080p-hevc-direct",
		Name:         "1080p HEVC / x265 10-bit (Direct-Play + Space Saver)",
		Description:  "Hardware-accelerated HEVC main10 MP4 (hvc1) with faststart; preserves HDR10 metadata and converts lossless audio to AAC.",
		Builtin:      true,
		Container:    "mp4",
		VideoCodec:   "hevc",
		MaxHeight:    1080,
		BitDepth:     10,
		SpeedPreset:  "balanced",
		AudioAction:  "copy_or_aac",
		SubtitleMode: "keep_compatible",
		SizeGuard:    SizeGuardKeepSmaller,
	},
	{
		ID:           "1080p-av1-compact",
		Name:         "1080p AV1 10-bit (Next-Gen Ultra Space Saver)",
		Description:  "Modern AV1 MP4 (av01) delivering 30–40% smaller files than HEVC using RTX 40/50, Intel Arc, AMD RDNA3+, or SVT-AV1 CPU fallback.",
		Builtin:      true,
		Container:    "mp4",
		VideoCodec:   "av1",
		MaxHeight:    1080,
		BitDepth:     10,
		SpeedPreset:  "balanced",
		AudioAction:  "copy_or_aac",
		SubtitleMode: "keep_compatible",
		SizeGuard:    SizeGuardKeepSmaller,
	},
	{
		ID:           "1080p-h264-compat",
		Name:         "1080p H.264 MP4 (Universal Compatibility)",
		Description:  "8-bit H.264 High + AAC stereo MP4 with faststart for older browsers, TVs, and mobile clients (SDR sources).",
		Builtin:      true,
		Container:    "mp4",
		VideoCodec:   "h264",
		MaxHeight:    1080,
		BitDepth:     8,
		SpeedPreset:  "balanced",
		AudioAction:  "aac_stereo",
		SubtitleMode: "keep_compatible",
		SizeGuard:    SizeGuardOff,
	},
	{
		ID:           "audio-aac-remux",
		Name:         "Audio AAC Remux (Keep Video Lossless)",
		Description:  "Zero video re-encoding — copies video stream verbatim while converting TrueHD/DTS-HD/FLAC audio to AAC.",
		Builtin:      true,
		Container:    "same",
		VideoCodec:   "copy",
		AudioAction:  "aac_non_aac",
		SubtitleMode: "keep_compatible",
		SizeGuard:    SizeGuardOff,
	},
	{
		ID:           "strip-non-english",
		Name:         "Clean Tracks (English Audio & Subs Only)",
		Description:  "Instant lossless MKV stream-copy removing foreign audio and subtitle tracks.",
		Builtin:      true,
		Container:    "mkv",
		VideoCodec:   "copy",
		AudioAction:  "keep_eng_only",
		SubtitleMode: "english_only",
		SizeGuard:    SizeGuardOff,
	},
}

var (
	hwCacheMu     sync.Mutex
	hwCache       HardwareCapabilities
	hwCacheExpiry time.Time
	// hwProbeMu lets one caller probe while the others wait for its result instead of each starting
	// their own round of encoder tests.
	hwProbeMu sync.Mutex
)

func cachedHardware() (HardwareCapabilities, bool) {
	hwCacheMu.Lock()
	defer hwCacheMu.Unlock()
	if time.Now().Before(hwCacheExpiry) && (hwCache.FFmpegAvailable || hwCache.FFprobeAvailable) {
		return hwCache, true
	}
	return HardwareCapabilities{}, false
}

// DetectHardware probes local ffmpeg/ffprobe, listed encoders, and working hardware encoders (cached 10 minutes).
func DetectHardware(ctx context.Context) HardwareCapabilities {
	if out, ok := cachedHardware(); ok {
		return out
	}
	hwProbeMu.Lock()
	defer hwProbeMu.Unlock()
	if out, ok := cachedHardware(); ok {
		return out
	}

	caps := HardwareCapabilities{
		RecommendedHW:   "software",
		Encoders:        []string{},
		WorkingEncoders: []string{},
	}
	if _, err := exec.LookPath("ffprobe"); err == nil {
		caps.FFprobeAvailable = true
	}
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return caps
	}
	caps.FFmpegAvailable = true

	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	encCmd := exec.CommandContext(pctx, ffmpegBin, "-hide_banner", "-encoders")
	procutil.Configure(encCmd)
	out, err := encCmd.Output()
	cancel()
	if err != nil {
		return caps
	}
	txt := string(out)
	candidates := []string{
		"av1_videotoolbox", "hevc_videotoolbox", "h264_videotoolbox",
		"av1_nvenc", "hevc_nvenc", "h264_nvenc",
		"av1_qsv", "hevc_qsv", "h264_qsv",
		"av1_vaapi", "hevc_vaapi", "h264_vaapi",
		"libsvtav1", "libx265", "libx264",
	}
	for _, enc := range candidates {
		if strings.Contains(txt, enc) {
			caps.Encoders = append(caps.Encoders, enc)
		}
	}

	// Smoke-test hardware encoders so compiled-in but unavailable drivers (e.g. NVENC without GPU) aren't selected.
	// Tests run in parallel (each capped at 5s) so a host with several broken drivers doesn't stall the GPU page.
	vaapiDevice := pickVAAPIRenderNode("/sys/class/drm", globRenderNodes())
	caps.VAAPIDevice = vaapiDevice
	working := make([]bool, len(caps.Encoders))
	var wg sync.WaitGroup
	for i, enc := range caps.Encoders {
		if enc == "libx264" || enc == "libx265" || enc == "libsvtav1" {
			working[i] = true
			continue
		}
		wg.Add(1)
		go func(i int, enc string) {
			defer wg.Done()
			working[i] = smokeTestEncoder(ctx, ffmpegBin, enc, vaapiDevice)
		}(i, enc)
	}
	wg.Wait()
	for i, enc := range caps.Encoders {
		if working[i] {
			caps.WorkingEncoders = append(caps.WorkingEncoders, enc)
		}
	}
	// A cancelled request (e.g. the user navigated away mid-detection) makes every smoke test fail;
	// return the partial result but never cache it, or hardware would look missing for 10 minutes.
	if ctx.Err() != nil {
		return caps
	}

	switch {
	case runtime.GOOS == "darwin" && (containsEnc(caps.WorkingEncoders, "hevc_videotoolbox") || containsEnc(caps.WorkingEncoders, "h264_videotoolbox")):
		caps.RecommendedHW = string(HWVideoToolbox)
	case containsEnc(caps.WorkingEncoders, "hevc_nvenc") || containsEnc(caps.WorkingEncoders, "h264_nvenc"):
		caps.RecommendedHW = string(HWNVENC)
	case containsEnc(caps.WorkingEncoders, "hevc_qsv") || containsEnc(caps.WorkingEncoders, "h264_qsv"):
		caps.RecommendedHW = string(HWQSV)
	case containsEnc(caps.WorkingEncoders, "hevc_vaapi") || containsEnc(caps.WorkingEncoders, "h264_vaapi"):
		caps.RecommendedHW = string(HWVAAPI)
	}

	hwCacheMu.Lock()
	hwCache = caps
	hwCacheExpiry = time.Now().Add(10 * time.Minute)
	hwCacheMu.Unlock()
	return caps
}

// globRenderNodes lists Linux DRM render nodes (/dev/dri/renderD128, renderD129, ...) in stable order.
func globRenderNodes() []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	nodes, err := filepath.Glob("/dev/dri/renderD*")
	if err != nil {
		return nil
	}
	sort.Strings(nodes)
	return nodes
}

// pickVAAPIRenderNode returns the first non-NVIDIA render node for VAAPI smoke tests so multi-GPU hosts
// with NVIDIA at renderD128 still probe working Intel/AMD GPUs.
func pickVAAPIRenderNode(sysDRM string, nodes []string) string {
	for _, n := range nodes {
		vendor, err := os.ReadFile(filepath.Join(sysDRM, filepath.Base(n), "device", "vendor"))
		if err == nil && strings.EqualFold(strings.TrimSpace(string(vendor)), "0x10de") {
			continue
		}
		return n
	}
	return "/dev/dri/renderD128"
}

func smokeTestEncoder(ctx context.Context, ffmpegBin, enc, vaapiDevice string) bool {
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if strings.HasSuffix(enc, "_vaapi") {
		args = append(args, "-vaapi_device", vaapiDevice, "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.2", "-vf", "format=nv12,hwupload")
	} else if runtime.GOOS == "linux" && strings.HasSuffix(enc, "_qsv") && vaapiDevice != "" {
		args = append(args, "-init_hw_device", "qsv=hw,child_device="+vaapiDevice, "-filter_hw_device", "hw", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.2")
	} else {
		args = append(args, "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.2")
	}
	args = append(args, "-frames:v", "3", "-c:v", enc, "-f", "null", "-")
	cmd := exec.CommandContext(sctx, ffmpegBin, args...)
	procutil.Configure(cmd)
	return cmd.Run() == nil
}

// SelectEncoder resolves hwRequest ("auto"|"software"|"videotoolbox"|"nvenc"|"qsv"|"vaapi") against WorkingEncoders.
func SelectEncoder(caps HardwareCapabilities, request HWFamily, codec string) (HWSelection, error) {
	if codec == "copy" {
		return HWSelection{Family: HWSoftware}, nil
	}
	if request == "" {
		request = HWAuto
	}
	encName := func(fam HWFamily) string {
		switch fam {
		case HWVideoToolbox:
			return codec + "_videotoolbox"
		case HWNVENC:
			return codec + "_nvenc"
		case HWQSV:
			return codec + "_qsv"
		case HWVAAPI:
			return codec + "_vaapi"
		default:
			if codec == "av1" {
				return "libsvtav1"
			}
			if codec == "hevc" {
				return "libx265"
			}
			return "libx264"
		}
	}

	if request == HWAuto {
		order := []HWFamily{HWNVENC, HWQSV, HWVAAPI, HWSoftware}
		if runtime.GOOS == "darwin" {
			order = []HWFamily{HWVideoToolbox, HWNVENC, HWQSV, HWVAAPI, HWSoftware}
		}
		for _, fam := range order {
			if containsEnc(caps.WorkingEncoders, encName(fam)) {
				sel := HWSelection{Family: fam}
				if fam == HWVAAPI {
					if caps.VAAPIDevice != "" {
						sel.VAAPIDevice = caps.VAAPIDevice
					} else {
						sel.VAAPIDevice = pickVAAPIRenderNode("/sys/class/drm", globRenderNodes())
					}
				}
				return sel, nil
			}
		}
		return HWSelection{Family: HWSoftware}, nil
	}

	if request == HWSoftware {
		return HWSelection{Family: HWSoftware}, nil
	}
	if !containsEnc(caps.WorkingEncoders, encName(request)) {
		return HWSelection{}, fmt.Errorf("requested hardware encoder %s (%s) is not available on this host", request, encName(request))
	}
	sel := HWSelection{Family: request}
	if request == HWVAAPI {
		if caps.VAAPIDevice != "" {
			sel.VAAPIDevice = caps.VAAPIDevice
		} else {
			sel.VAAPIDevice = pickVAAPIRenderNode("/sys/class/drm", globRenderNodes())
		}
	}
	return sel, nil
}

var (
	vaapiDevRe            = regexp.MustCompile(`^/dev/dri/renderD1(2[89]|[3-9][0-9])$`)
	allowedColorPrimaries = map[string]bool{"bt2020": true, "bt709": true}
	allowedColorTransfer  = map[string]bool{"smpte2084": true, "arib-std-b67": true, "bt709": true}
	allowedColorSpace     = map[string]bool{"bt2020nc": true, "bt709": true}
)

// BuildFFmpegArgs constructs a strictly validated, injection-proof ffmpeg argv for the given preset, hardware, and inspected source.
// Pure function with no IO; never places user strings or probe metadata titles/languages verbatim in argv.
func BuildFFmpegArgs(preset OptimizerPreset, hw HWSelection, inPath, outTmpPath string, opts TranscodeOptions) ([]string, Plan, error) {
	if builtin, ok := FindPreset(preset.ID); ok {
		// Preserve built-in defaults if caller only filled ID/Container/VideoCodec/AudioAction.
		if preset.Name == "" {
			preset = builtin
		} else {
			if preset.MaxHeight == 0 && builtin.MaxHeight > 0 {
				preset.MaxHeight = builtin.MaxHeight
			}
			if preset.SubtitleMode == "" {
				preset.SubtitleMode = builtin.SubtitleMode
			}
			if preset.SizeGuard == "" {
				preset.SizeGuard = builtin.SizeGuard
			}
		}
	} else {
		// Allow validated custom conversion profiles.
		if preset.ID == "" || !rePresetSlug.MatchString(strings.ToLower(strings.TrimSpace(preset.ID))) {
			return nil, Plan{}, fmt.Errorf("unknown preset %q", preset.ID)
		}
		clean, verr := ValidatePreset(preset)
		if verr != nil {
			return nil, Plan{}, fmt.Errorf("invalid custom preset: %w", verr)
		}
		preset = clean
	}
	if err := validateAbsCleanPath(inPath); err != nil {
		return nil, Plan{}, fmt.Errorf("invalid input path: %w", err)
	}
	if err := validateAbsCleanPath(outTmpPath); err != nil {
		return nil, Plan{}, fmt.Errorf("invalid output path: %w", err)
	}
	inDemux, ok := DemuxerForExt(filepath.Ext(inPath))
	if !ok {
		return nil, Plan{}, errors.New("unsupported input extension")
	}
	if len(opts.Source.Video) == 0 {
		return nil, Plan{}, errors.New("source has no video stream")
	}

	v := opts.Source.Video[0]
	plan := Plan{Warnings: []string{}}

	// HDR / Dolby Vision guards
	if (preset.VideoCodec == "h264" || (preset.VideoCodec != "copy" && preset.BitDepth == 8)) && (v.HDR != "") {
		return nil, Plan{}, ErrHDRNeedsHEVC
	}
	if (preset.VideoCodec == "hevc" || preset.VideoCodec == "av1") && v.HDR == "DV" {
		if v.DVProfile == 5 {
			return nil, Plan{}, ErrDVP5Unsupported
		}
		plan.Warnings = append(plan.Warnings, "Dolby Vision RPU dropped; HDR10 base layer preserved.")
	}

	// Container / extension resolution
	outContainer := preset.Container
	if outContainer == "same" {
		if strings.EqualFold(filepath.Ext(inPath), ".mkv") || strings.EqualFold(filepath.Ext(inPath), ".webm") {
			outContainer = "mkv"
		} else {
			outContainer = "mp4"
		}
	}
	outFmt := "mp4"
	outExt := ".mp4"
	if outContainer == "mkv" {
		outFmt = "matroska"
		outExt = ".mkv"
	}
	plan.Container = outContainer
	plan.OutExt = outExt
	if preset.SizeGuard == SizeGuardKeepSmaller && opts.SampleDurationSec <= 0 {
		plan.KeepsOriginalIfNotSmaller = true
		plan.Warnings = append(plan.Warnings, "When replacing the original: if the converted file does not come out smaller, the original is kept and the conversion is discarded.")
	}

	// Resolve and validate audio/subtitle stream indexes strictly against inspected source
	audioMap := map[int]AudioStream{}
	for _, a := range opts.Source.Audio {
		audioMap[a.Index] = a
	}
	subMap := map[int]SubtitleStream{}
	for _, s := range opts.Source.Subtitles {
		subMap[s.Index] = s
	}

	selAudio, err := resolveAudioSelection(preset, opts.Source.Audio, audioMap, opts.AudioIndexes)
	if err != nil {
		return nil, Plan{}, err
	}
	selSubs, subWarn, err := resolveSubSelection(preset, outContainer, opts.Source.Subtitles, subMap, opts.SubtitleIndexes)
	if err != nil {
		return nil, Plan{}, err
	}
	plan.Warnings = append(plan.Warnings, subWarn...)
	plan.Expect = expectedOutput(opts.Source, v, selAudio)

	args := []string{
		"-hide_banner",
		"-nostdin",
		"-nostats",
		"-loglevel", "error",
		"-progress", "pipe:1",
	}

	if hw.Family == HWVAAPI && preset.VideoCodec != "copy" {
		dev := hw.VAAPIDevice
		if dev == "" {
			dev = "/dev/dri/renderD128"
		}
		if !vaapiDevRe.MatchString(dev) {
			return nil, Plan{}, errors.New("invalid VAAPI device path")
		}
		args = append(args, "-vaapi_device", dev)
	} else if hw.Family == HWQSV && preset.VideoCodec != "copy" && hw.VAAPIDevice != "" {
		if !vaapiDevRe.MatchString(hw.VAAPIDevice) {
			return nil, Plan{}, errors.New("invalid QSV device path")
		}
		args = append(args, "-init_hw_device", "qsv=hw,child_device="+hw.VAAPIDevice, "-filter_hw_device", "hw")
	}

	// Bounded test-sample clip seek (placed before -i for fast keyframe seek; never replaces original).
	sampleDur := opts.SampleDurationSec
	sampleStart := opts.SampleStartSec
	if sampleDur > 0 {
		if sampleDur < 5 {
			sampleDur = 5
		}
		if sampleDur > 60 {
			sampleDur = 60
		}
		if opts.Source.DurationSeconds > 0 && sampleDur > opts.Source.DurationSeconds {
			sampleDur = opts.Source.DurationSeconds
		}
		if sampleStart <= 0 && opts.Source.DurationSeconds > sampleDur+10 {
			// Skip black logos/intros by starting ~15% into the file (capped at 5 minutes).
			sampleStart = opts.Source.DurationSeconds * 0.15
			if sampleStart > 300 {
				sampleStart = 300
			}
			if sampleStart+sampleDur > opts.Source.DurationSeconds {
				sampleStart = opts.Source.DurationSeconds - sampleDur
			}
		}
		if sampleStart < 0 {
			sampleStart = 0
		}
		plan.SampleStartSec = sampleStart
		plan.SampleDurationSec = sampleDur
		if sampleStart > 0 {
			args = append(args, "-ss", fmt.Sprintf("%.2f", sampleStart))
		}
	}

	// Hardened input
	args = append(args, "-protocol_whitelist", "file", "-f", inDemux, "-i", "file:"+inPath)
	if sampleDur > 0 {
		args = append(args, "-t", fmt.Sprintf("%.2f", sampleDur))
	}

	// Stream mappings (absolute ffprobe stream indexes, numeric only)
	args = append(args, "-map", "0:"+strconv.Itoa(v.Index))
	for _, a := range selAudio {
		args = append(args, "-map", "0:"+strconv.Itoa(a.Index))
	}
	for _, s := range selSubs {
		args = append(args, "-map", "0:"+strconv.Itoa(s.Index))
	}
	// Attachments (mostly fonts that styled ASS/SSA subtitles depend on) only fit in Matroska.
	if opts.Source.Attachments > 0 {
		if outContainer == "mkv" {
			args = append(args, "-map", "0:t")
		} else {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("Dropped %d attachment(s) such as subtitle fonts (MP4 cannot store them; choose an MKV profile to keep them).", opts.Source.Attachments))
		}
	}
	if dropped := len(opts.Source.Audio) - len(selAudio); dropped > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d of %d audio track(s) are not kept.", dropped, len(opts.Source.Audio)))
	}
	if opts.Source.CoverArt > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d embedded cover image(s) are not kept.", opts.Source.CoverArt))
	}
	if extra := len(opts.Source.Video) - 1; extra > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d extra video stream(s) are not kept; only the first one is converted.", extra))
	}
	if opts.Source.DataStreams > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d data stream(s) such as timecode or camera metadata are not kept.", opts.Source.DataStreams))
	}
	args = append(args, "-map_metadata", "0", "-map_chapters", "0")

	// Video encoder args
	if preset.VideoCodec == "copy" {
		plan.Encoder = "copy"
		plan.VideoSummary = fmt.Sprintf("Copy %s %dx%d untouched", strings.ToUpper(v.Codec), v.Width, v.Height)
		args = append(args, "-c:v", "copy")
	} else {
		vfParts := []string{}
		scaled := false
		if preset.MaxHeight > 0 && v.Height > preset.MaxHeight {
			targetH := preset.MaxHeight
			if targetH%2 != 0 {
				targetH--
			}
			if targetH < 2 {
				targetH = 2
			}
			vfParts = append(vfParts, fmt.Sprintf("scale=-2:%d:flags=lanczos", targetH))
			scaled = true
		} else if (v.Width > 0 && v.Width%2 != 0) || (v.Height > 0 && v.Height%2 != 0) {
			// H.264/HEVC/AV1 4:2:0 encoders fail on odd width/height (e.g. cropped 1920x803 rips);
			// snap down by 1 pixel to guarantee even dimensions.
			vfParts = append(vfParts, "scale=trunc(iw/2)*2:trunc(ih/2)*2")
		}
		use10Bit := preset.BitDepth == 10 || (preset.BitDepth == 0 && (preset.VideoCodec == "hevc" || preset.VideoCodec == "av1"))
		if hw.Family == HWVAAPI {
			if use10Bit {
				vfParts = append(vfParts, "format=p010,hwupload")
			} else {
				vfParts = append(vfParts, "format=nv12,hwupload")
			}
		}
		if len(vfParts) > 0 {
			args = append(args, "-vf", strings.Join(vfParts, ","))
		}
		enc, vArgs := encoderArgsWithOptions(hw.Family, preset.VideoCodec, preset.Quality, preset.SpeedPreset, use10Bit)
		if hw.Family == HWNVENC && hw.DeviceIndex >= 0 {
			vArgs = append(vArgs, "-gpu", strconv.Itoa(hw.DeviceIndex))
		}
		plan.Encoder = enc
		args = append(args, vArgs...)

		resLabel := fmt.Sprintf("%dp (original)", v.Height)
		if scaled {
			resLabel = fmt.Sprintf("downscale %dp → %dp", v.Height, preset.MaxHeight)
		}
		qLabel := "auto quality"
		if preset.Quality > 0 {
			qLabel = fmt.Sprintf("Q%d", preset.Quality)
		}
		plan.VideoSummary = fmt.Sprintf("%s · %s · %s", enc, resLabel, qLabel)
		if sameVideoCodec(v.Codec, preset.VideoCodec) && !scaled {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("The video is already %s. Encoding it again lowers quality and often does not make the file smaller.", strings.ToUpper(preset.VideoCodec)))
		}

		// Preserve verified HDR10/HLG color tags on 10-bit HEVC and AV1 encodes
		if (preset.VideoCodec == "hevc" || preset.VideoCodec == "av1") && use10Bit && v.HDR != "" {
			if allowedColorPrimaries[v.ColorPrimaries] {
				args = append(args, "-color_primaries", v.ColorPrimaries)
			}
			if allowedColorTransfer[v.ColorTransfer] {
				args = append(args, "-color_trc", v.ColorTransfer)
			}
			if allowedColorSpace[v.ColorSpace] {
				args = append(args, "-colorspace", v.ColorSpace)
			}
		}
	}

	// Audio encoder args (output-relative ordinals -c:a:0, -c:a:1, ...)
	stereoRate := "192k"
	surroundRate := "448k"
	if preset.AudioBitrateK > 0 {
		stereoRate = fmt.Sprintf("%dk", preset.AudioBitrateK)
		surroundRate = fmt.Sprintf("%dk", preset.AudioBitrateK)
	}
	for outIdx, a := range selAudio {
		idxStr := strconv.Itoa(outIdx)
		switch preset.AudioAction {
		case "copy", "keep_eng_only":
			if outContainer == "mp4" && !isMP4SafeAudioCodec(a.Codec) {
				if a.Channels > 2 {
					args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, "6", "-b:a:"+idxStr, surroundRate)
				} else {
					args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, stereoOrMono(a), "-b:a:"+idxStr, stereoRate)
				}
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("Converted MP4-incompatible audio track #%d (%s) to AAC.", a.Index, strings.ToUpper(a.Codec)))
			} else {
				args = append(args, "-c:a:"+idxStr, "copy")
			}
		case "aac_stereo":
			if a.Codec == "aac" && a.Channels >= 1 && a.Channels <= 2 {
				args = append(args, "-c:a:"+idxStr, "copy")
			} else {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, stereoOrMono(a), "-b:a:"+idxStr, stereoRate)
			}
		case "aac_51":
			if a.Codec == "aac" && a.Channels >= 1 && a.Channels <= 6 {
				args = append(args, "-c:a:"+idxStr, "copy")
			} else if a.Channels > 0 && a.Channels <= 2 {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, stereoOrMono(a), "-b:a:"+idxStr, stereoRate)
			} else {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, "6", "-b:a:"+idxStr, surroundRate)
			}
		case "copy_or_aac":
			if a.Codec == "aac" || a.Codec == "ac3" || a.Codec == "eac3" {
				args = append(args, "-c:a:"+idxStr, "copy")
			} else if a.Channels <= 0 || a.Channels <= 2 {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, stereoOrMono(a), "-b:a:"+idxStr, stereoRate)
			} else {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, "6", "-b:a:"+idxStr, surroundRate)
			}
		case "aac_non_aac":
			if a.Codec == "aac" {
				args = append(args, "-c:a:"+idxStr, "copy")
			} else if a.Channels > 2 {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, "6", "-b:a:"+idxStr, surroundRate)
			} else {
				args = append(args, "-c:a:"+idxStr, "aac", "-ac:a:"+idxStr, stereoOrMono(a), "-b:a:"+idxStr, stereoRate)
			}
		default:
			args = append(args, "-c:a:"+idxStr, "copy")
		}
		alreadyReported := preset.AudioAction == "copy" || preset.AudioAction == "keep_eng_only"
		if outCh, encoded := aacOutputChannels(args, idxStr); encoded && !alreadyReported && (isLosslessAudio(a) || a.Channels > outCh) {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("Audio track #%d (%s, %d ch) is re-encoded to lossy AAC (%d ch); lossless or object audio such as Atmos and DTS:X is not preserved.", a.Index, strings.ToUpper(a.Codec), a.Channels, outCh))
		}
	}
	if len(selAudio) == 0 {
		plan.AudioSummary = "No audio streams"
	} else {
		plan.AudioSummary = fmt.Sprintf("%d track(s) (%s)", len(selAudio), preset.AudioAction)
	}

	// Subtitle codec args
	if len(selSubs) > 0 {
		if outContainer == "mp4" {
			args = append(args, "-c:s", "mov_text")
			plan.SubtitleSummary = fmt.Sprintf("%d text track(s) (mov_text)", len(selSubs))
		} else {
			args = append(args, "-c:s", "copy")
			// Matroska cannot hold MP4's own text subtitle format; those tracks become SRT, the rest are copied.
			for i, sub := range selSubs {
				if sub.Codec == "mov_text" {
					args = append(args, "-c:s:"+strconv.Itoa(i), "srt")
				}
			}
			plan.SubtitleSummary = fmt.Sprintf("%d track(s) (copy)", len(selSubs))
		}
	} else {
		plan.SubtitleSummary = "None"
	}

	if sampleDur <= 0 && rewritesNothing(args, preset, opts.Source, inPath, outExt, len(selAudio), selSubs) {
		plan.NothingToDo = true
		plan.Warnings = append(plan.Warnings, "This file already matches this profile: every stream would be copied unchanged into the same kind of file.")
	}

	args = append(args, "-max_muxing_queue_size", "4096")
	if outContainer == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, "-f", outFmt, "-y", "file:"+outTmpPath)
	return args, plan, nil
}

func sameVideoCodec(source, target string) bool {
	source = strings.ToLower(strings.TrimSpace(source))
	switch target {
	case "hevc":
		return source == "hevc" || source == "h265"
	case "h264":
		return source == "h264" || source == "avc"
	case "av1":
		return source == "av1"
	}
	return false
}

// rewritesNothing reports a conversion whose output would hold exactly the streams of its source, all of
// them copied, in the same container.
func rewritesNothing(args []string, preset OptimizerPreset, src InspectResult, inPath, outExt string, keptAudio int, keptSubs []SubtitleStream) bool {
	if preset.VideoCodec != "copy" || !strings.EqualFold(filepath.Ext(inPath), outExt) {
		return false
	}
	if keptAudio != len(src.Audio) || len(keptSubs) != len(src.Subtitles) {
		return false
	}
	if src.CoverArt > 0 || src.DataStreams > 0 || len(src.Video) > 1 || (src.Attachments > 0 && outExt != ".mkv") {
		return false
	}
	for i, a := range args {
		if strings.HasPrefix(a, "-c:a:") && i+1 < len(args) && args[i+1] != "copy" {
			return false
		}
	}
	if outExt != ".mkv" {
		for _, sub := range keptSubs {
			if sub.Codec != "mov_text" {
				return false
			}
		}
	}
	return true
}

// crfToVideoToolboxQ maps intuitive CRF (16=archival .. 38=smallest) to Apple VideoToolbox -q:v (82 .. 36).
func crfToVideoToolboxQ(crf int) int {
	q := 114 - crf*2
	if q < 30 {
		q = 30
	}
	if q > 85 {
		q = 85
	}
	return q
}

func encoderArgsWithOptions(fam HWFamily, codec string, quality int, speed string, use10Bit bool) (string, []string) {
	nvPreset := "p5"
	swPreset := "medium"
	qsvPreset := "medium"
	svtPreset := "6"
	switch speed {
	case "fast":
		nvPreset = "p3"
		swPreset = "fast"
		qsvPreset = "faster"
		svtPreset = "8"
	case "slow":
		nvPreset = "p7"
		swPreset = "slow"
		qsvPreset = "veryslow"
		svtPreset = "4"
	}

	if codec == "av1" {
		pixSW := "yuv420p10le"
		pixHW := "p010le"
		if !use10Bit {
			pixSW = "yuv420p"
			pixHW = "nv12"
		}
		switch fam {
		case HWVideoToolbox:
			if quality > 0 {
				return "av1_videotoolbox", []string{"-c:v", "av1_videotoolbox", "-q:v", strconv.Itoa(crfToVideoToolboxQ(quality)), "-pix_fmt", pixHW}
			}
			return "av1_videotoolbox", []string{"-c:v", "av1_videotoolbox", "-b:v", "4500k", "-maxrate", "7M", "-pix_fmt", pixHW}
		case HWNVENC:
			cq := 30
			if quality > 0 {
				cq = quality
			}
			return "av1_nvenc", []string{"-c:v", "av1_nvenc", "-preset", nvPreset, "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-pix_fmt", pixHW}
		case HWQSV:
			gq := 28
			if quality > 0 {
				gq = quality
			}
			return "av1_qsv", []string{"-c:v", "av1_qsv", "-global_quality", strconv.Itoa(gq), "-preset", qsvPreset, "-pix_fmt", pixHW}
		case HWVAAPI:
			// av1_vaapi has no -qp option; constant quality is -global_quality on the AV1 0-255 quantizer
			// index scale, four index steps per step of the 0-63 scale the other AV1 encoders use.
			q := 28
			if quality > 0 {
				q = quality
			}
			return "av1_vaapi", []string{"-c:v", "av1_vaapi", "-rc_mode", "CQP", "-global_quality", strconv.Itoa(q * 4)}
		default:
			crf := 30
			if quality > 0 {
				crf = quality
			}
			return "libsvtav1", []string{"-c:v", "libsvtav1", "-crf", strconv.Itoa(crf), "-preset", svtPreset, "-pix_fmt", pixSW}
		}
	}
	if codec == "hevc" {
		prof := "main10"
		pixSW := "yuv420p10le"
		pixHW := "p010le"
		if !use10Bit {
			prof = "main"
			pixSW = "yuv420p"
			pixHW = "nv12"
		}
		switch fam {
		case HWVideoToolbox:
			if quality > 0 {
				return "hevc_videotoolbox", []string{"-c:v", "hevc_videotoolbox", "-q:v", strconv.Itoa(crfToVideoToolboxQ(quality)), "-profile:v", prof, "-pix_fmt", pixHW, "-tag:v", "hvc1"}
			}
			return "hevc_videotoolbox", []string{"-c:v", "hevc_videotoolbox", "-b:v", "6M", "-maxrate", "9M", "-profile:v", prof, "-pix_fmt", pixHW, "-tag:v", "hvc1"}
		case HWNVENC:
			cq := 26
			if quality > 0 {
				cq = quality
			}
			return "hevc_nvenc", []string{"-c:v", "hevc_nvenc", "-preset", nvPreset, "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-profile:v", prof, "-pix_fmt", pixHW, "-tag:v", "hvc1"}
		case HWQSV:
			gq := 25
			if quality > 0 {
				gq = quality
			}
			return "hevc_qsv", []string{"-c:v", "hevc_qsv", "-global_quality", strconv.Itoa(gq), "-preset", qsvPreset, "-profile:v", prof, "-pix_fmt", pixHW, "-tag:v", "hvc1"}
		case HWVAAPI:
			qp := 25
			if quality > 0 {
				qp = quality
			}
			return "hevc_vaapi", []string{"-c:v", "hevc_vaapi", "-rc_mode", "CQP", "-qp", strconv.Itoa(qp), "-profile:v", prof, "-tag:v", "hvc1"}
		default:
			crf := 23
			if quality > 0 {
				crf = quality
			}
			return "libx265", []string{"-c:v", "libx265", "-preset", swPreset, "-crf", strconv.Itoa(crf), "-pix_fmt", pixSW, "-tag:v", "hvc1", "-x265-params", "log-level=error"}
		}
	}
	// h264
	switch fam {
	case HWVideoToolbox:
		if quality > 0 {
			return "h264_videotoolbox", []string{"-c:v", "h264_videotoolbox", "-q:v", strconv.Itoa(crfToVideoToolboxQ(quality)), "-profile:v", "high", "-pix_fmt", "yuv420p"}
		}
		return "h264_videotoolbox", []string{"-c:v", "h264_videotoolbox", "-b:v", "8M", "-maxrate", "12M", "-profile:v", "high", "-pix_fmt", "yuv420p"}
	case HWNVENC:
		cq := 23
		if quality > 0 {
			cq = quality
		}
		return "h264_nvenc", []string{"-c:v", "h264_nvenc", "-preset", nvPreset, "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-profile:v", "high", "-pix_fmt", "yuv420p"}
	case HWQSV:
		gq := 23
		if quality > 0 {
			gq = quality
		}
		return "h264_qsv", []string{"-c:v", "h264_qsv", "-global_quality", strconv.Itoa(gq), "-profile:v", "high", "-pix_fmt", "nv12"}
	case HWVAAPI:
		qp := 23
		if quality > 0 {
			qp = quality
		}
		return "h264_vaapi", []string{"-c:v", "h264_vaapi", "-rc_mode", "CQP", "-qp", strconv.Itoa(qp), "-profile:v", "high"}
	default:
		crf := 21
		if quality > 0 {
			crf = quality
		}
		return "libx264", []string{"-c:v", "libx264", "-preset", swPreset, "-crf", strconv.Itoa(crf), "-profile:v", "high", "-pix_fmt", "yuv420p"}
	}
}

// maxNamedTracks caps the track list of one conversion, well above what discs and streaming releases carry.
const maxNamedTracks = 256

func resolveAudioSelection(preset OptimizerPreset, all []AudioStream, byIdx map[int]AudioStream, explicit []int) ([]AudioStream, error) {
	if len(explicit) > maxNamedTracks {
		return nil, fmt.Errorf("too many audio streams selected (max %d)", maxNamedTracks)
	}
	if len(explicit) > 0 {
		seen := map[int]bool{}
		out := make([]AudioStream, 0, len(explicit))
		for _, idx := range explicit {
			if seen[idx] {
				continue
			}
			a, ok := byIdx[idx]
			if !ok {
				return nil, fmt.Errorf("audio stream index %d does not exist in source", idx)
			}
			seen[idx] = true
			out = append(out, a)
		}
		if preset.ID == "1080p-h264-compat" && len(out) > 1 {
			out = out[:1]
		}
		return out, nil
	}

	if preset.AudioAction == "keep_eng_only" {
		var eng []AudioStream
		for _, a := range all {
			if isEnglishOrUnd(a.Language) {
				eng = append(eng, a)
			}
		}
		if len(eng) == 0 {
			return nil, errors.New("keep-english-only found no English/undetermined audio track; select audio streams explicitly")
		}
		return eng, nil
	}
	if preset.ID == "1080p-h264-compat" && len(all) > 0 {
		for _, a := range all {
			if a.Default {
				return []AudioStream{a}, nil
			}
		}
		return all[:1], nil
	}
	return all, nil
}

func resolveSubSelection(preset OptimizerPreset, outContainer string, all []SubtitleStream, byIdx map[int]SubtitleStream, explicit []int) ([]SubtitleStream, []string, error) {
	if len(explicit) > maxNamedTracks {
		return nil, nil, fmt.Errorf("too many subtitle streams selected (max %d)", maxNamedTracks)
	}
	if preset.SubtitleMode == "drop" && len(explicit) == 0 {
		return nil, nil, nil
	}
	var chosen []SubtitleStream
	if len(explicit) > 0 {
		seen := map[int]bool{}
		for _, idx := range explicit {
			if seen[idx] {
				continue
			}
			s, ok := byIdx[idx]
			if !ok {
				return nil, nil, fmt.Errorf("subtitle stream index %d does not exist in source", idx)
			}
			seen[idx] = true
			chosen = append(chosen, s)
		}
	} else if preset.SubtitleMode == "english_only" || preset.ID == "strip-non-english" {
		for _, s := range all {
			if isEnglishOrUnd(s.Language) || s.Forced {
				chosen = append(chosen, s)
			}
		}
	} else {
		chosen = all
	}

	if outContainer != "mp4" {
		return chosen, nil, nil
	}
	// MP4 mov_text cannot carry image-based subtitles (PGS/DVD/DVB); drop them with a warning
	var kept []SubtitleStream
	droppedImg := 0
	for _, s := range chosen {
		if s.ImageBased {
			droppedImg++
			continue
		}
		kept = append(kept, s)
	}
	var warns []string
	if droppedImg > 0 {
		warns = append(warns, fmt.Sprintf("Dropped %d image-based subtitle track(s) (PGS/DVD not supported in MP4 mov_text).", droppedImg))
	}
	return kept, warns, nil
}

// stereoOrMono is the channel count for a stereo AAC encode: a mono source stays mono, since doubling
// its one channel only makes the track larger.
func stereoOrMono(a AudioStream) string {
	if a.Channels == 1 {
		return "1"
	}
	return "2"
}

func isEnglishOrUnd(lang string) bool {
	l := strings.ToLower(strings.TrimSpace(lang))
	return l == "eng" || l == "en" || l == "und" || l == ""
}

// aacOutputChannels reports whether the output audio track idxStr is encoded to AAC and with how many channels.
func aacOutputChannels(args []string, idxStr string) (int, bool) {
	encoded := false
	channels := 0
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-c:a:" + idxStr:
			encoded = args[i+1] == "aac"
		case "-ac:a:" + idxStr:
			channels, _ = strconv.Atoi(args[i+1])
		}
	}
	return channels, encoded
}

// isLosslessAudio reports whether re-encoding this track to AAC throws away a bit-exact master.
func isLosslessAudio(a AudioStream) bool {
	c := strings.ToLower(strings.TrimSpace(a.Codec))
	switch c {
	case "truehd", "mlp", "flac", "alac":
		return true
	case "dts":
		return strings.Contains(strings.ToUpper(a.Profile), "MA")
	}
	return strings.HasPrefix(c, "pcm_")
}

// isMP4SafeAudioCodec reports whether an audio codec can be stream-copied cleanly into an MP4 container.
// Codecs like TrueHD, DTS, MLP, PCM, Vorbis, and WMA fail MP4 muxing or break players and fall back to AAC.
func isMP4SafeAudioCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "aac", "ac3", "eac3", "mp3", "alac", "opus", "flac", "mp2":
		return true
	default:
		return false
	}
}

func validateAbsCleanPath(p string) error {
	if p == "" || strings.ContainsAny(p, "\x00\r\n") {
		return errors.New("path contains forbidden control characters or is empty")
	}
	if !filepath.IsAbs(p) {
		return errors.New("path must be absolute")
	}
	if filepath.Clean(p) != p {
		return errors.New("path must be clean")
	}
	return nil
}

func containsEnc(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
