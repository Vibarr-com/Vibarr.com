package media

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

// LiveEncodeOptions describes one real-time video encode for playback.
type LiveEncodeOptions struct {
	Codec       string // h264 | hevc
	BitrateKbps int
	CPUPreset   string
	CPUThreads  int
}

// LiveVideoEncoderArgs returns the encoder name and its arguments for a bitrate-capped,
// real-time 8-bit encode. VAAPI input must already be uploaded with format=nv12,hwupload.
func LiveVideoEncoderArgs(hw HWSelection, o LiveEncodeOptions) (string, []string, error) {
	codec := strings.ToLower(strings.TrimSpace(o.Codec))
	if codec != "h264" && codec != "hevc" {
		return "", nil, errors.New("live encode supports h264 or hevc only")
	}
	if o.BitrateKbps < 200 || o.BitrateKbps > 120000 {
		return "", nil, errors.New("live encode bitrate is out of range")
	}
	rate := strconv.Itoa(o.BitrateKbps) + "k"
	bufsize := strconv.Itoa(o.BitrateKbps*2) + "k"
	prof := "high"
	if codec == "hevc" {
		prof = "main"
	}
	var enc string
	var args []string
	switch hw.Family {
	case HWNVENC:
		enc = codec + "_nvenc"
		args = []string{"-c:v", enc, "-preset", "p4", "-tune", "ll", "-rc", "vbr", "-b:v", rate, "-maxrate", rate, "-bufsize", bufsize, "-profile:v", prof, "-pix_fmt", "yuv420p", "-forced-idr", "1"}
		if hw.DeviceIndex >= 0 {
			args = append(args, "-gpu", strconv.Itoa(hw.DeviceIndex))
		}
	case HWQSV:
		enc = codec + "_qsv"
		args = []string{"-c:v", enc, "-preset", "veryfast", "-b:v", rate, "-maxrate", rate, "-bufsize", bufsize, "-profile:v", prof, "-pix_fmt", "nv12", "-forced-idr", "1"}
	case HWVAAPI:
		enc = codec + "_vaapi"
		args = []string{"-c:v", enc, "-rc_mode", "VBR", "-b:v", rate, "-maxrate", rate, "-bufsize", bufsize, "-profile:v", prof}
	case HWVideoToolbox:
		enc = codec + "_videotoolbox"
		args = []string{"-c:v", enc, "-realtime", "1", "-b:v", rate, "-maxrate", rate, "-bufsize", bufsize, "-profile:v", prof, "-pix_fmt", "yuv420p"}
	default:
		if codec != "h264" {
			return "", nil, errors.New("CPU live encode supports h264 only")
		}
		preset := o.CPUPreset
		switch preset {
		case "ultrafast", "superfast", "veryfast", "faster", "fast":
		default:
			preset = "veryfast"
		}
		enc = "libx264"
		args = []string{"-c:v", "libx264", "-preset", preset, "-crf", "21", "-maxrate", rate, "-bufsize", bufsize, "-profile:v", "high", "-pix_fmt", "yuv420p"}
		if o.CPUThreads > 0 && o.CPUThreads <= 32 {
			args = append(args, "-threads", strconv.Itoa(o.CPUThreads))
		}
	}
	if codec == "hevc" {
		args = append(args, "-tag:v", "hvc1")
	}
	return enc, args, nil
}

// ValidHWDevicePath reports whether p is a Linux render node accepted on an ffmpeg command line.
func ValidHWDevicePath(p string) bool {
	return vaapiDevRe.MatchString(p)
}

var (
	filterCacheMu sync.Mutex
	filterCache   map[string]bool
	filterExpiry  time.Time
)

// FFmpegHasFilter reports whether the local ffmpeg build includes the named filter (cached 10 minutes).
func FFmpegHasFilter(ctx context.Context, name string) bool {
	filterCacheMu.Lock()
	defer filterCacheMu.Unlock()
	if filterCache != nil && time.Now().Before(filterExpiry) {
		return filterCache[name]
	}
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "-hide_banner", "-filters")
	procutil.Configure(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	found := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			found[f[1]] = true
		}
	}
	filterCache, filterExpiry = found, time.Now().Add(10*time.Minute)
	return found[name]
}
