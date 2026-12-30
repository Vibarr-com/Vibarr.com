package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/procutil"
)

const maxTranscodeStderr = 16 * 1024

type Progress struct {
	OutTimeUS int64   `json:"out_time_us"`
	FPS       float64 `json:"fps"`
	Speed     float64 `json:"speed"`
	TotalSize int64   `json:"total_size"`
	Pct       float64 `json:"pct"`
	ETAS      int64   `json:"eta_s"`
	Done      bool    `json:"done"`
}

type Runner struct {
	FFmpeg  string
	FFprobe string
}

func DefaultRunner() Runner {
	ff, _ := exec.LookPath("ffmpeg")
	fp, _ := exec.LookPath("ffprobe")
	return Runner{FFmpeg: ff, FFprobe: fp}
}

// ParseProgress parses ffmpeg `-progress pipe:1` key=value blocks, clamping progress to 99.5% until verification completes.
func ParseProgress(r io.Reader, durationS float64, emit func(Progress)) error {
	sc := bufio.NewScanner(r)
	buf := make([]byte, 64*1024)
	sc.Buffer(buf, 64*1024)

	var cur Progress
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "out_time_us":
			if v != "N/A" {
				if us, err := strconv.ParseInt(v, 10, 64); err == nil && us >= 0 {
					cur.OutTimeUS = us
				}
			}
		case "fps":
			if v != "N/A" {
				if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
					cur.FPS = f
				}
			}
		case "speed":
			trimmed := strings.TrimSuffix(v, "x")
			if trimmed != "N/A" {
				if sp, err := strconv.ParseFloat(trimmed, 64); err == nil && sp >= 0 {
					cur.Speed = sp
				}
			}
		case "total_size":
			if v != "N/A" {
				if sz, err := strconv.ParseInt(v, 10, 64); err == nil && sz >= 0 {
					cur.TotalSize = sz
				}
			}
		case "progress":
			if durationS > 0 {
				tSec := float64(cur.OutTimeUS) / 1e6
				pct := (tSec / durationS) * 100.0
				if pct < 0 {
					pct = 0
				}
				if pct > 99.5 {
					pct = 99.5
				}
				cur.Pct = math.Round(pct*10) / 10
				if cur.Speed > 0.01 && durationS > tSec {
					cur.ETAS = int64(math.Round((durationS - tSec) / cur.Speed))
				} else {
					cur.ETAS = 0
				}
			}
			cur.Done = v == "end"
			if emit != nil {
				emit(cur)
			}
			cur = Progress{}
		}
	}
	return sc.Err()
}

// RunResult is what a finished ffmpeg run reported besides its exit status.
type RunResult struct {
	Stderr        string // bounded tail of ffmpeg's error output
	ReadFailed    bool   // ffmpeg could not read the input to its end (it still exits 0 in that case)
	SourceDamaged bool   // ffmpeg hit sections of the input it could not decode
}

var (
	readFailureMarkers = [][]byte{
		[]byte("file ended prematurely"), []byte("error during demuxing"), []byte("input/output error"),
		[]byte("i/o error"), []byte("stale file handle"), []byte("truncating packet"),
	}
	sourceDamageMarkers = [][]byte{
		[]byte("error while decoding"), []byte("error submitting packet to decoder"), []byte("error decoding"),
		[]byte("corrupt"), []byte("invalid data found when processing input"), []byte("invalid as first byte"),
		[]byte("concealing"),
	}
)

// stderrWatch keeps a bounded tail of ffmpeg's error output and remembers whether any line, including
// ones that have already scrolled out of the tail, reported an unreadable or damaged input.
type stderrWatch struct {
	tail          tailBuf
	carry         []byte
	readFailed    bool
	sourceDamaged bool
}

const stderrMarkerOverlap = 64

func (w *stderrWatch) Write(p []byte) (int, error) {
	window := bytes.ToLower(append(w.carry, p...))
	if !w.readFailed {
		for _, m := range readFailureMarkers {
			if bytes.Contains(window, m) {
				w.readFailed = true
				break
			}
		}
	}
	if !w.sourceDamaged {
		for _, m := range sourceDamageMarkers {
			if bytes.Contains(window, m) {
				w.sourceDamaged = true
				break
			}
		}
	}
	if len(window) > stderrMarkerOverlap {
		window = window[len(window)-stderrMarkerOverlap:]
	}
	w.carry = append(w.carry[:0], window...)
	return w.tail.Write(p)
}

func (w *stderrWatch) result() RunResult {
	return RunResult{Stderr: w.tail.String(), ReadFailed: w.readFailed, SourceDamaged: w.sourceDamaged}
}

type tailBuf struct {
	max int
	buf []byte
}

func (tb *tailBuf) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= tb.max {
		tb.buf = append(tb.buf[:0], p[len(p)-tb.max:]...)
		return n, nil
	}
	if len(tb.buf)+len(p) > tb.max {
		drop := len(tb.buf) + len(p) - tb.max
		tb.buf = append(tb.buf[:0], tb.buf[drop:]...)
	}
	tb.buf = append(tb.buf, p...)
	return n, nil
}

func (tb *tailBuf) String() string { return strings.TrimSpace(string(tb.buf)) }

// childEnv is the process environment without Vibarr's own VIBARR_* settings, which can hold secrets.
func childEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if len(kv) >= 7 && strings.EqualFold(kv[:7], "VIBARR_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Run executes ffmpeg with argv only (no shell), streaming live progress and capturing a bounded stderr tail.
func (rn Runner) Run(ctx context.Context, args []string, durationS float64, onProgress func(Progress)) (RunResult, error) {
	bin := rn.FFmpeg
	if bin == "" {
		var err error
		bin, err = exec.LookPath("ffmpeg")
		if err != nil {
			return RunResult{}, errors.New("ffmpeg not found in PATH")
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(childEnv(), "CUDA_DEVICE_ORDER=PCI_BUS_ID")
	procutil.Configure(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunResult{}, err
	}
	watch := &stderrWatch{tail: tailBuf{max: maxTranscodeStderr}}
	cmd.Stderr = watch

	release := procutil.TieToParentLifetime(cmd)
	defer release()
	if err := cmd.Start(); err != nil {
		return watch.result(), err
	}
	_ = ParseProgress(stdout, durationS, onProgress)
	_, _ = io.Copy(io.Discard, stdout) // drain pipe even if parser stopped early so ffmpeg never blocks
	waitErr := cmd.Wait()
	if waitErr != nil {
		return watch.result(), fmt.Errorf("ffmpeg exited with error: %w", waitErr)
	}
	return watch.result(), nil
}

// durationToleranceSec is how much shorter than its source a converted stream may be. Encoder priming,
// container rounding and a final partial frame stay well under a second; anything more is missing content.
const durationToleranceSec = 1.0

// VerifyOutput probes the finished temp file before placement, rejecting truncated or streamless encodes.
// Lengths are compared per kept stream with an absolute tolerance, because a percentage of a feature film
// is minutes of lost video.
func (rn Runner) VerifyOutput(ctx context.Context, tmpAbs string, expect OutputExpectation, outContainer string) (int64, error) {
	outInfo, size, err := rn.inspectOutput(ctx, tmpAbs, outContainer, expect.Audio)
	if err != nil {
		return 0, err
	}
	outVideo := outInfo.Video[0].DurationSeconds
	if outVideo <= 0 {
		outVideo = outInfo.DurationSeconds
	}
	if expect.VideoSec > 0 && outVideo < expect.VideoSec-durationToleranceSec {
		return 0, shortOutputError("video", outVideo, expect.VideoSec)
	}
	switch {
	case expect.LongestSec <= 0:
		if outInfo.DurationSeconds <= 0 {
			return 0, errors.New("output duration is zero")
		}
	case outInfo.DurationSeconds < expect.LongestSec-durationToleranceSec:
		return 0, shortOutputError("file", outInfo.DurationSeconds, expect.LongestSec)
	case outInfo.DurationSeconds > expect.LongestSec+math.Max(3.0, expect.LongestSec*0.05):
		return 0, fmt.Errorf("the converted file is longer than the source (%.1fs vs %.1fs), which means its timing is broken", outInfo.DurationSeconds, expect.LongestSec)
	}
	return size, nil
}

func shortOutputError(what string, got, want float64) error {
	return fmt.Errorf("the converted %s is %.1fs shorter than the source (%.1fs of %.1fs); the source is probably damaged or cut off, so nothing was replaced", what, want-got, got, want)
}

// VerifyOutputDuration verifies a bounded test sample clip, whose length depends on where the nearest
// keyframe to the requested start falls.
func (rn Runner) VerifyOutputDuration(ctx context.Context, tmpAbs string, expectedDurSec, maxDriftFrac float64, outContainer string, expectAudio bool) (int64, error) {
	outInfo, size, err := rn.inspectOutput(ctx, tmpAbs, outContainer, expectAudio)
	if err != nil {
		return 0, err
	}
	if expectedDurSec > 0 {
		if maxDriftFrac <= 0 {
			maxDriftFrac = 0.05
		}
		diff := math.Abs(outInfo.DurationSeconds-expectedDurSec) / expectedDurSec
		if diff > maxDriftFrac && math.Abs(outInfo.DurationSeconds-expectedDurSec) > 3.0 {
			return 0, fmt.Errorf("output duration mismatch (%.1fs vs expected %.1fs)", outInfo.DurationSeconds, expectedDurSec)
		}
	} else if outInfo.DurationSeconds <= 0 {
		return 0, errors.New("output duration is zero")
	}
	return size, nil
}

func (rn Runner) inspectOutput(ctx context.Context, tmpAbs, outContainer string, expectAudio bool) (InspectResult, int64, error) {
	fi, err := os.Stat(tmpAbs)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return InspectResult{}, 0, errors.New("transcoded output file is missing or empty")
	}
	demux := "mov"
	if outContainer == "mkv" {
		demux = "matroska"
	}
	outInfo, err := InspectFileWithBin(ctx, rn.FFprobe, tmpAbs, tmpAbs, demux)
	if err != nil {
		return InspectResult{}, 0, fmt.Errorf("verify ffprobe failed: %w", err)
	}
	if len(outInfo.Video) == 0 || outInfo.Video[0].Width <= 0 || outInfo.Video[0].Height <= 0 {
		return InspectResult{}, 0, errors.New("verified output has no playable video stream")
	}
	if expectAudio && len(outInfo.Audio) == 0 {
		return InspectResult{}, 0, errors.New("verified output is missing expected audio stream")
	}
	return outInfo, fi.Size(), nil
}
