package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
	"github.com/vibarr/vibarr/internal/subtext"
)

const (
	maxEmbeddedSubtitleBytes = 10 << 20 // 10 MiB hard cap
	minSubtitleTimeout       = 2 * time.Minute
	maxSubtitleTimeout       = time.Hour
	slowDiskBytesPerSecond   = 25 << 20
	// maxAbandonedSubtitleRuns limits the extractions that go on after their viewer has left.
	maxAbandonedSubtitleRuns = 2
)

// subtitleTimeout is how long reading one track may take: ffmpeg has to read the whole video for it.
var subtitleTimeout = func(size int64) time.Duration {
	d := time.Duration(size/slowDiskBytesPerSecond) * time.Second
	return min(max(d, minSubtitleTimeout), maxSubtitleTimeout)
}

var (
	ErrSubtitleTrackNotFound   = errors.New("embedded subtitle track not found")
	errSubtitleNotUTF8         = errors.New("extract embedded subtitle: track text is not valid UTF-8")
	ErrSubtitleTrackImageBased = errors.New("bitmap/image-based subtitle tracks (PGS/VobSub) cannot be converted to WebVTT text")
)

// TextSubtitleTrack describes a single embedded text subtitle track ready for WebVTT extraction.
type TextSubtitleTrack struct {
	Index           int    `json:"index"`
	Codec           string `json:"codec"`
	Language        string `json:"language"`
	Title           string `json:"title"`
	Label           string `json:"label"`
	Forced          bool   `json:"forced"`
	Default         bool   `json:"default"`
	HearingImpaired bool   `json:"hearing_impaired"`
}

// ListEmbeddedTextSubtitles probes absPath using pinned demuxer + file-only protocol and returns
// all text-based subtitle streams (SubRip/SRT, ASS/SSA, WebVTT, mov_text) suitable for WebVTT playback.
func ListEmbeddedTextSubtitles(ctx context.Context, absPath, relPath string) ([]TextSubtitleTrack, error) {
	insp, err := InspectFile(ctx, absPath, relPath)
	if err != nil {
		return nil, err
	}
	out := make([]TextSubtitleTrack, 0, len(insp.Subtitles))
	for _, st := range insp.Subtitles {
		if st.ImageBased {
			continue
		}
		out = append(out, TextSubtitleTrack{
			Index:           st.Index,
			Codec:           st.Codec,
			Language:        st.Language,
			Title:           st.Title,
			Label:           formatEmbeddedSubLabel(st),
			Forced:          st.Forced,
			Default:         st.Default,
			HearingImpaired: st.HearingImpaired,
		})
	}
	return out, nil
}

func formatEmbeddedSubLabel(st SubtitleStream) string {
	parts := make([]string, 0, 3)
	lang := strings.ToUpper(strings.TrimSpace(st.Language))
	if lang == "" || lang == "UND" {
		lang = "Track " + strconv.Itoa(st.Index)
	}
	parts = append(parts, lang)
	if title := strings.TrimSpace(st.Title); title != "" && !strings.EqualFold(title, lang) {
		parts = append(parts, title)
	}
	var tags []string
	if st.Forced {
		tags = append(tags, "Forced")
	}
	if st.HearingImpaired {
		tags = append(tags, "SDH")
	}
	tags = append(tags, "Embedded")
	return strings.Join(parts, " · ") + " (" + strings.Join(tags, ", ") + ")"
}

// ExtractEmbeddedSubtitleVTT extracts a verified text-based subtitle stream from absPath as WebVTT
// using a pinned demuxer and strict file-only protocol whitelist, applying optional millisecond offset sync.
func ExtractEmbeddedSubtitleVTT(ctx context.Context, absPath, relPath string, streamIndex int, offsetMs int64) ([]byte, error) {
	if streamIndex < 0 {
		return nil, ErrSubtitleTrackNotFound
	}
	fi, err := os.Stat(absPath)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("media file not found")
	}
	demuxer, ok := DemuxerForExt(filepath.Ext(absPath))
	if !ok {
		return nil, errors.New("unsupported video container")
	}
	key := subtitleKey{path: absPath, stream: streamIndex, size: fi.Size(), modNano: fi.ModTime().UnixNano()}
	if text, ok := extractedSubtitles.get(key); ok {
		return []byte(subtext.RenderVTT(text, offsetMs)), nil
	}

	// Verify streamIndex is an actual text-based subtitle track in this file (never map video/audio/data streams).
	insp, err := InspectFile(ctx, absPath, relPath)
	if err != nil {
		return nil, err
	}
	found, styled := false, false
	for _, st := range insp.Subtitles {
		if st.Index == streamIndex {
			if st.ImageBased {
				return nil, ErrSubtitleTrackImageBased
			}
			found = true
			styled = st.Codec == "ass" || st.Codec == "ssa"
			break
		}
	}
	if !found {
		return nil, ErrSubtitleTrackNotFound
	}

	text, err := runningSubtitles.do(ctx, key, subtitleTimeout(fi.Size()), func(runCtx context.Context) (string, error) {
		raw, err := runSubtitleExtract(runCtx, demuxer, absPath, streamIndex, "")
		if errors.Is(err, errSubtitleNotUTF8) {
			// Tracks muxed from legacy Western European files are not UTF-8.
			raw, err = runSubtitleExtract(runCtx, demuxer, absPath, streamIndex, "WINDOWS-1252")
		}
		partial := false
		if err != nil {
			// Out of time: the lines read so far are better than none.
			end := bytes.LastIndex(raw, []byte("\n\n"))
			if !errors.Is(runCtx.Err(), context.DeadlineExceeded) || end < 0 || !bytes.Contains(raw[:end], []byte("-->")) {
				return "", err
			}
			raw, partial = raw[:end+2], true
		}
		text := subtext.DecodeSubtitleText(raw)
		if styled {
			text = dropDrawingCues(text)
		}
		if !partial && time.Since(fi.ModTime()) > probeSettleTime {
			extractedSubtitles.put(key, text)
		}
		return text, nil
	})
	if err != nil {
		return nil, err
	}
	return []byte(subtext.RenderVTT(text, offsetMs)), nil
}

// subtitleRun is one extraction in progress, shared by everyone asking for the same track.
type subtitleRun struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiting int
	text    string
	err     error
}

type subtitleRuns struct {
	mu        sync.Mutex
	runs      map[subtitleKey]*subtitleRun
	abandoned int
}

var runningSubtitles = &subtitleRuns{runs: map[subtitleKey]*subtitleRun{}}

// do joins the extraction already running for k or starts one. The extraction goes on when the
// request ends, so that a later request finds the track ready.
func (s *subtitleRuns) do(ctx context.Context, k subtitleKey, limit time.Duration, extract func(context.Context) (string, error)) (string, error) {
	s.mu.Lock()
	run, ok := s.runs[k]
	if ok {
		if run.waiting == 0 {
			s.abandoned--
		}
	} else {
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		run = &subtitleRun{done: make(chan struct{}), cancel: cancel}
		s.runs[k] = run
		go func() {
			defer cancel()
			text, err := extract(runCtx)
			s.mu.Lock()
			defer s.mu.Unlock()
			run.text, run.err = text, err
			if s.runs[k] == run {
				delete(s.runs, k)
				if run.waiting == 0 {
					s.abandoned--
				}
			}
			close(run.done)
		}()
	}
	run.waiting++
	s.mu.Unlock()

	select {
	case <-run.done:
		return run.text, run.err
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run.waiting--
	if run.waiting == 0 && s.runs[k] == run {
		if s.abandoned < maxAbandonedSubtitleRuns {
			s.abandoned++
		} else {
			delete(s.runs, k)
			run.cancel()
		}
	}
	return "", ctx.Err()
}

// drawingLineRe matches the vector path commands that styled tracks use to draw shapes.
var drawingLineRe = regexp.MustCompile(`^m\s+-?[\d.]+\s+-?[\d.]+(\s+([mnlbspc]|-?[\d.]+))*$`)

// dropDrawingCues removes cues that hold only drawing commands, which would otherwise show as text.
func dropDrawingCues(vtt string) string {
	blocks := strings.Split(strings.ReplaceAll(vtt, "\r\n", "\n"), "\n\n")
	kept := blocks[:0]
	for _, block := range blocks {
		lines := strings.Split(block, "\n")
		textLines, drawn, timed := 0, 0, false
		for _, line := range lines {
			line = strings.TrimSpace(line)
			switch {
			case !timed:
				timed = strings.Contains(line, "-->")
			case line != "":
				textLines++
				if drawingLineRe.MatchString(strings.ToLower(line)) {
					drawn++
				}
			}
		}
		if timed && textLines > 0 && drawn == textLines {
			continue
		}
		kept = append(kept, block)
	}
	return strings.Join(kept, "\n\n")
}

// runSubtitleExtract returns the track as WebVTT; when ffmpeg stops early it returns what was read along with the error.
func runSubtitleExtract(ctx context.Context, demuxer, absPath string, streamIndex int, charenc string) ([]byte, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file"}
	if charenc != "" {
		args = append(args, "-sub_charenc", charenc)
	}
	args = append(args,
		"-f", demuxer,
		"-i", "file:"+absPath,
		"-map", fmt.Sprintf("0:%d", streamIndex),
		"-c:s", "webvtt",
		"-f", "webvtt",
		"pipe:1",
	)
	cmd := exec.CommandContext(runCtx, "ffmpeg", args...)
	procutil.Configure(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &tailBuf{max: 16384}
	cmd.Stderr = stderr
	release := procutil.TieToParentLifetime(cmd)
	defer release()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("launch ffmpeg subtitle extract: %w", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxEmbeddedSubtitleBytes+1))
	if readErr != nil || int64(len(raw)) > maxEmbeddedSubtitleBytes {
		cancel()
		_ = cmd.Wait()
		if int64(len(raw)) > maxEmbeddedSubtitleBytes {
			return nil, errors.New("extracted subtitle exceeds 10 MiB limit")
		}
		return nil, readErr
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() == nil && strings.Contains(stderr.String(), "Invalid UTF-8") {
			return nil, errSubtitleNotUTF8
		}
		detail := strings.ReplaceAll(stderr.String(), "file:"+absPath, "")
		detail = strings.ReplaceAll(detail, absPath, "")
		detail = strings.TrimSpace(detail)
		if len(detail) > 180 {
			detail = detail[:180] + "…"
		}
		if detail == "" {
			return raw, errors.New("extract embedded subtitle failed")
		}
		return raw, fmt.Errorf("extract embedded subtitle: %s", detail)
	}
	return raw, nil
}

// subtitleKey identifies one subtitle track of one version of a file.
type subtitleKey struct {
	path          string
	stream        int
	size, modNano int64
}

const (
	subtitleCacheEntries  = 24
	subtitleCacheMaxBytes = 16 << 20
	subtitleCacheTTL      = 30 * time.Minute
)

type subtitleEntry struct {
	text  string
	added time.Time
}

// subtitleCache remembers extracted tracks so re-requesting one (a seek, a sync offset change,
// switching back to a track) does not read the whole video again.
type subtitleCache struct {
	mu      sync.Mutex
	entries map[subtitleKey]subtitleEntry
	order   []subtitleKey
	bytes   int
}

var extractedSubtitles = &subtitleCache{entries: map[subtitleKey]subtitleEntry{}}

func (c *subtitleCache) get(k subtitleKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok || time.Since(e.added) > subtitleCacheTTL {
		return "", false
	}
	return e.text, true
}

func (c *subtitleCache) put(k subtitleKey, text string) {
	if len(text) > subtitleCacheMaxBytes/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[k]; ok {
		c.bytes -= len(old.text)
	} else {
		c.order = append(c.order, k)
	}
	c.entries[k] = subtitleEntry{text: text, added: time.Now()}
	c.bytes += len(text)
	for len(c.order) > 1 && (len(c.order) > subtitleCacheEntries || c.bytes > subtitleCacheMaxBytes) {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= len(c.entries[oldest].text)
		delete(c.entries, oldest)
	}
}
