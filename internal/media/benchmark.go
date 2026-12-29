package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	benchmarkDurationSec = 10.0
	benchmarkTargetFPS   = 30.0
	benchmarkHardTimeout = 25 * time.Second
	defaultBenchCooldown = 5 * time.Second
)

var (
	ErrInvalidBenchmarkEncoder = errors.New("encoder is not supported or unavailable on this system")
	ErrInvalidBenchmarkDevice  = errors.New("invalid hardware device path")
	ErrBenchmarkInProgress     = errors.New("a GPU benchmark is already running")
	ErrBenchmarkCooldown       = errors.New("please wait a few seconds before running another benchmark")
	ErrBenchmarkBusy           = errors.New("cannot run a GPU benchmark while media transcoding is active")
)

var allowedBenchmarkEncoders = map[string]bool{
	"av1_videotoolbox": true, "hevc_videotoolbox": true, "h264_videotoolbox": true,
	"av1_nvenc": true, "hevc_nvenc": true, "h264_nvenc": true,
	"av1_qsv": true, "hevc_qsv": true, "h264_qsv": true,
	"av1_vaapi": true, "hevc_vaapi": true, "h264_vaapi": true,
	"libsvtav1": true, "libx265": true, "libx264": true,
}

// BenchmarkResult holds measured throughput from a 10-second 1080p30 synthetic encode.
type BenchmarkResult struct {
	Encoder               string  `json:"encoder"`
	DevicePath            string  `json:"device_path,omitempty"`
	AvgFPS                float64 `json:"avg_fps"`
	SpeedX                float64 `json:"speed_x"`
	ElapsedMS             int64   `json:"elapsed_ms"`
	Estimated1080pStreams int     `json:"estimated_1080p_streams"`
}

type benchmarkState struct {
	mu            sync.Mutex
	running       bool
	cooldownUntil time.Time
	cooldownDur   time.Duration
	nowFn         func() time.Time
	detectFn      func(ctx context.Context) HardwareCapabilities
}

var benchGate = benchmarkState{
	cooldownDur: defaultBenchCooldown,
	nowFn:       time.Now,
	detectFn:    DetectHardware,
}

func (g *benchmarkState) now() time.Time {
	if g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

func (g *benchmarkState) detect(ctx context.Context) HardwareCapabilities {
	g.mu.Lock()
	fn := g.detectFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return DetectHardware(ctx)
}

func (g *benchmarkState) acquire() (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running {
		return nil, ErrBenchmarkInProgress
	}
	now := g.now()
	if now.Before(g.cooldownUntil) {
		rem := g.cooldownUntil.Sub(now)
		sec := max(int((rem+time.Second-1)/time.Second), 1)
		return nil, fmt.Errorf("%w (%ds remaining)", ErrBenchmarkCooldown, sec)
	}
	g.running = true
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.running = false
			if g.cooldownDur > 0 {
				g.cooldownUntil = g.now().Add(g.cooldownDur)
			}
			g.mu.Unlock()
		})
	}, nil
}

func validateBenchmarkDevice(encoder, devicePath string, caps HardwareCapabilities) (string, error) {
	dev := strings.TrimSpace(devicePath)
	switch {
	case strings.HasSuffix(encoder, "_vaapi"):
		if dev == "" {
			dev = strings.TrimSpace(caps.VAAPIDevice)
			if dev == "" {
				dev = "/dev/dri/renderD128"
			}
		}
		if !ValidHWDevicePath(dev) {
			return "", fmt.Errorf("%w: %q is not a valid Linux render node", ErrInvalidBenchmarkDevice, dev)
		}
		return dev, nil

	case strings.HasSuffix(encoder, "_qsv"):
		if dev != "" && !ValidHWDevicePath(dev) {
			return "", fmt.Errorf("%w: %q is not a valid Linux render node", ErrInvalidBenchmarkDevice, dev)
		}
		return dev, nil

	case strings.HasSuffix(encoder, "_nvenc"):
		if dev == "" {
			return "", nil
		}
		idx, err := strconv.Atoi(dev)
		if err != nil || idx < 0 || idx > 15 || strconv.Itoa(idx) != dev {
			return "", fmt.Errorf("%w: NVENC device index must be 0..15", ErrInvalidBenchmarkDevice)
		}
		return dev, nil

	default:
		if dev != "" && dev != "0" {
			return "", fmt.Errorf("%w: encoder %s does not accept device_path %q", ErrInvalidBenchmarkDevice, encoder, dev)
		}
		return "", nil
	}
}

func buildBenchmarkArgs(encoder, dev string) []string {
	args := []string{
		"-hide_banner",
		"-nostdin",
		"-nostats",
		"-loglevel", "error",
		"-progress", "pipe:1",
	}
	switch {
	case strings.HasSuffix(encoder, "_vaapi"):
		args = append(args,
			"-vaapi_device", dev,
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30",
			"-t", "10",
			"-vf", "format=nv12,hwupload",
			"-c:v", encoder,
			"-b:v", "8000k",
			"-f", "null", "-",
		)
	case strings.HasSuffix(encoder, "_qsv"):
		if dev != "" {
			args = append(args, "-init_hw_device", "qsv=hw,child_device="+dev, "-filter_hw_device", "hw")
		}
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30",
			"-t", "10",
			"-c:v", encoder,
			"-preset", "veryfast",
			"-b:v", "8000k",
			"-pix_fmt", "nv12",
			"-f", "null", "-",
		)
	case strings.HasSuffix(encoder, "_nvenc"):
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30",
			"-t", "10",
			"-c:v", encoder,
			"-preset", "p4",
			"-b:v", "8000k",
			"-pix_fmt", "yuv420p",
		)
		if dev != "" {
			args = append(args, "-gpu", dev)
		}
		args = append(args, "-f", "null", "-")
	case strings.HasSuffix(encoder, "_videotoolbox"):
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30",
			"-t", "10",
			"-c:v", encoder,
			"-b:v", "8000k",
			"-pix_fmt", "yuv420p",
			"-f", "null", "-",
		)
	default:
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30",
			"-t", "10",
			"-c:v", encoder,
			"-preset", "veryfast",
			"-pix_fmt", "yuv420p",
			"-f", "null", "-",
		)
	}
	return args
}

// BenchmarkEncoder runs a 10-second 1080p30 synthetic lavfi encode to null output through Runner.Run,
// enforcing a strict encoder/device allowlist, active-transcode refusal, 1-at-a-time mutex, 5s cooldown,
// and a 25s hard timeout.
func BenchmarkEncoder(ctx context.Context, runner Runner, dbm *db.Manager, encoder, devicePath string) (BenchmarkResult, error) {
	enc := strings.ToLower(strings.TrimSpace(encoder))
	if !allowedBenchmarkEncoders[enc] {
		return BenchmarkResult{}, fmt.Errorf("%w: %q", ErrInvalidBenchmarkEncoder, encoder)
	}
	caps := benchGate.detect(ctx)
	if !containsEnc(caps.WorkingEncoders, enc) {
		return BenchmarkResult{}, fmt.Errorf("%w: %s is not available on this host", ErrInvalidBenchmarkEncoder, enc)
	}
	cleanDev, err := validateBenchmarkDevice(enc, devicePath, caps)
	if err != nil {
		return BenchmarkResult{}, err
	}

	if dbm != nil && dbm.Main != nil {
		var runningJobs int
		if err := dbm.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM transcode_jobs WHERE state = 'running'",
		).Scan(&runningJobs); err == nil && runningJobs > 0 {
			return BenchmarkResult{}, ErrBenchmarkBusy
		}
	}

	release, err := benchGate.acquire()
	if err != nil {
		return BenchmarkResult{}, err
	}
	defer release()

	bctx, cancel := context.WithTimeout(ctx, benchmarkHardTimeout)
	defer cancel()

	var lastFPS, lastSpeed float64
	var lastOutUS int64
	started := time.Now()
	args := buildBenchmarkArgs(enc, cleanDev)
	res, runErr := runner.Run(bctx, args, benchmarkDurationSec, func(p Progress) {
		if p.FPS > 0 {
			lastFPS = p.FPS
		}
		if p.Speed > 0 {
			lastSpeed = p.Speed
		}
		if p.OutTimeUS > 0 {
			lastOutUS = p.OutTimeUS
		}
	})
	elapsedMS := max(time.Since(started).Milliseconds(), 1)
	if runErr != nil {
		if errors.Is(bctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return BenchmarkResult{}, errors.New("GPU benchmark timed out after 25s")
		}
		if res.Stderr != "" {
			return BenchmarkResult{}, fmt.Errorf("%w (%s)", runErr, res.Stderr)
		}
		return BenchmarkResult{}, runErr
	}

	elapsedSec := float64(elapsedMS) / 1000.0
	encodedFrames := benchmarkDurationSec * benchmarkTargetFPS
	if lastOutUS > 0 {
		if sec := float64(lastOutUS) / 1e6; sec > 0 {
			encodedFrames = sec * benchmarkTargetFPS
		}
	}

	avgFPS := lastFPS
	if avgFPS <= 0 && elapsedSec > 0 {
		avgFPS = encodedFrames / elapsedSec
	}
	speedX := lastSpeed
	if speedX <= 0 && avgFPS > 0 {
		speedX = avgFPS / benchmarkTargetFPS
	}

	avgFPS = math.Round(avgFPS*10) / 10
	speedX = math.Round(speedX*100) / 100
	estStreams := max(int(math.Floor(speedX)), 0)

	return BenchmarkResult{
		Encoder:               enc,
		DevicePath:            cleanDev,
		AvgFPS:                avgFPS,
		SpeedX:                speedX,
		ElapsedMS:             elapsedMS,
		Estimated1080pStreams: estStreams,
	}, nil
}
