package media

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	MarkerSourceChapters   = "chapters"
	MarkerSourceBlackFrame = "blackframe"
	MarkerSourceNone       = "none"

	chapterProbeTimeout  = 20 * time.Second
	blackDetectTimeout   = 2 * time.Minute
	maxChapterProbeBytes = 1 << 20
	maxChapters          = 256
	maxBlackSegments     = 512
	maxIntroLengthS      = 600
	maxCreditsLengthS    = 1200
	minMarkerLengthS     = 5
	blackWindowS         = 600
)

// maxSkipMarkerRows caps the marker table; the least recently updated rows go first.
var maxSkipMarkerRows = 100000

// MarkerRange is a span of a file in seconds.
type MarkerRange struct {
	StartS float64 `json:"start_s"`
	EndS   float64 `json:"end_s"`
}

// SkipMarkers are the skip-intro and skip-credits spans stored for one library file.
type SkipMarkers struct {
	RootID    string       `json:"root_id"`
	RelPath   string       `json:"rel_path"`
	Intro     *MarkerRange `json:"intro"`
	Credits   *MarkerRange `json:"credits"`
	Source    string       `json:"source"`
	UpdatedAt string       `json:"updated_at,omitempty"`
}

// Chapter is one embedded chapter.
type Chapter struct {
	StartS float64 `json:"start_s"`
	EndS   float64 `json:"end_s"`
	Title  string  `json:"title"`
}

// BlackSegment is a stretch of black video reported by the black-frame filter.
type BlackSegment struct {
	StartS float64
	EndS   float64
}

type chapterProbeOutput struct {
	Chapters []struct {
		StartTime string            `json:"start_time"`
		EndTime   string            `json:"end_time"`
		Tags      map[string]string `json:"tags"`
	} `json:"chapters"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

func finiteNonNeg(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }

// ParseChaptersJSON reads chapters and the file length from the prober's JSON answer.
// Chapters with impossible times are dropped.
func ParseChaptersJSON(raw []byte) ([]Chapter, float64, error) {
	var parsed chapterProbeOutput
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, fmt.Errorf("parse chapter list: %w", err)
	}
	dur, _ := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64)
	if !finiteNonNeg(dur) {
		dur = 0
	}
	out := make([]Chapter, 0, len(parsed.Chapters))
	for i, c := range parsed.Chapters {
		if i >= maxChapters {
			break
		}
		start, err1 := strconv.ParseFloat(strings.TrimSpace(c.StartTime), 64)
		end, err2 := strconv.ParseFloat(strings.TrimSpace(c.EndTime), 64)
		if err1 != nil || err2 != nil || !finiteNonNeg(start) || !finiteNonNeg(end) || end <= start {
			continue
		}
		out = append(out, Chapter{StartS: start, EndS: end, Title: cleanFlowText(tagCI(c.Tags, "title"), 120)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartS < out[j].StartS })
	return out, dur, nil
}

func chapterWords(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return " " + strings.Join(strings.Fields(b.String()), " ") + " "
}

func hasPhrase(words string, phrases ...string) bool {
	for _, p := range phrases {
		if strings.Contains(words, " "+p+" ") {
			return true
		}
	}
	return false
}

func isIntroChapter(title string) bool {
	w := chapterWords(title)
	if hasPhrase(w, "cold open") {
		return false
	}
	switch strings.TrimSpace(w) {
	case "op", "opening", "intro":
		return true
	}
	return hasPhrase(w, "intro", "opening credits", "opening titles", "opening theme", "opening song",
		"title sequence", "main title", "main titles", "theme song", "recap", "previously on")
}

func isCreditsChapter(title string) bool {
	w := chapterWords(title)
	if hasPhrase(w, "post", "mid", "after credits", "scene", "stinger", "bonus") {
		return false
	}
	switch strings.TrimSpace(w) {
	case "ed", "ending", "outro":
		return true
	}
	return hasPhrase(w, "credits", "end credits", "closing credits", "outro", "end titles",
		"ending theme", "ending song", "ending credits")
}

// MarkersFromChapters picks the intro span (intro, opening or recap chapters in the first half,
// joined when back to back) and the credits span (credits, outro or ending chapters in the second
// half). Post-credits scenes are not treated as credits.
func MarkersFromChapters(chs []Chapter, durationS float64) (intro, credits *MarkerRange) {
	if len(chs) == 0 {
		return nil, nil
	}
	if durationS <= 0 {
		durationS = chs[len(chs)-1].EndS
	}
	half := durationS / 2
	for i := 0; i < len(chs); i++ {
		if chs[i].StartS >= half {
			break
		}
		if !isIntroChapter(chs[i].Title) {
			continue
		}
		j := i
		for j+1 < len(chs) && isIntroChapter(chs[j+1].Title) && chs[j+1].StartS-chs[j].EndS <= 1 {
			j++
		}
		r := MarkerRange{StartS: chs[i].StartS, EndS: chs[j].EndS}
		if l := r.EndS - r.StartS; l >= minMarkerLengthS && l <= maxIntroLengthS {
			intro = &r
		}
		break
	}
	for k := len(chs) - 1; k >= 0; k-- {
		if chs[k].StartS < half {
			break
		}
		if !isCreditsChapter(chs[k].Title) {
			continue
		}
		i := k
		for i-1 >= 0 && chs[i-1].StartS >= half && isCreditsChapter(chs[i-1].Title) && chs[i].StartS-chs[i-1].EndS <= 1 {
			i--
		}
		r := MarkerRange{StartS: chs[i].StartS, EndS: chs[k].EndS}
		if l := r.EndS - r.StartS; l >= minMarkerLengthS && l <= maxCreditsLengthS {
			credits = &r
		}
		break
	}
	return intro, credits
}

// ParseBlackDetectLine reads one black-frame filter line ("black_start:1.2 black_end:2.0 ...").
func ParseBlackDetectLine(line string, offsetS float64) (BlackSegment, bool) {
	if !strings.Contains(line, "black_start:") {
		return BlackSegment{}, false
	}
	var seg BlackSegment
	var haveStart, haveEnd bool
	for _, f := range strings.Fields(line) {
		k, v, ok := strings.Cut(f, ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || !finiteNonNeg(n) {
			continue
		}
		switch k {
		case "black_start":
			seg.StartS, haveStart = n+offsetS, true
		case "black_end":
			seg.EndS, haveEnd = n+offsetS, true
		}
	}
	if !haveStart || !haveEnd || seg.EndS <= seg.StartS {
		return BlackSegment{}, false
	}
	return seg, true
}

// MarkersFromBlackSegments guesses the intro as the first 20-150 s stretch framed by two black
// gaps near the start, and the credits as starting after the first black gap near the end that
// leaves 30 s to 10 min of video.
func MarkersFromBlackSegments(head, tail []BlackSegment, durationS float64) (intro, credits *MarkerRange) {
	headLimit := math.Min(blackWindowS, durationS*0.25)
	for i := 0; i < len(head) && intro == nil; i++ {
		if head[i].EndS > headLimit {
			break
		}
		for j := i + 1; j < len(head); j++ {
			gap := head[j].StartS - head[i].EndS
			if gap > 150 || head[j].StartS > headLimit {
				break
			}
			if gap >= 20 {
				intro = &MarkerRange{StartS: head[i].EndS, EndS: head[j].StartS}
				break
			}
		}
	}
	if durationS > 0 {
		tailFrom := math.Max(durationS-blackWindowS, durationS*0.75)
		for _, s := range tail {
			if s.StartS < tailFrom {
				continue
			}
			if left := durationS - s.EndS; left >= 30 && left <= blackWindowS {
				credits = &MarkerRange{StartS: s.EndS, EndS: durationS}
				break
			}
		}
	}
	return intro, credits
}

// DetectSkipMarkers finds intro and credits spans using the tools on PATH.
func DetectSkipMarkers(ctx context.Context, absPath string) (SkipMarkers, error) {
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		return SkipMarkers{}, errors.New("ffprobe not found in PATH")
	}
	ff, _ := exec.LookPath("ffmpeg")
	return DetectSkipMarkersWithBins(ctx, probe, ff, absPath)
}

// DetectSkipMarkersWithBins reads embedded chapters first. When they name no intro or credits and
// ffmpegBin is set, it scans the first and last minutes for black frames instead.
func DetectSkipMarkersWithBins(ctx context.Context, ffprobeBin, ffmpegBin, absPath string) (SkipMarkers, error) {
	if err := checkMarkerSource(absPath); err != nil {
		return SkipMarkers{}, err
	}
	demux, ok := DemuxerForExt(filepath.Ext(absPath))
	if !ok {
		return SkipMarkers{}, errors.New("unsupported video container extension")
	}
	raw, err := runChapterProbe(ctx, ffprobeBin, absPath, demux)
	if err != nil {
		return SkipMarkers{}, err
	}
	chs, dur, err := ParseChaptersJSON(raw)
	if err != nil {
		return SkipMarkers{}, err
	}
	out := SkipMarkers{Source: MarkerSourceNone}
	if out.Intro, out.Credits = MarkersFromChapters(chs, dur); out.Intro != nil || out.Credits != nil {
		out.Source = MarkerSourceChapters
		return out, nil
	}
	if ffmpegBin == "" || dur <= 0 {
		return out, nil
	}
	headWin := math.Min(blackWindowS, dur*0.25)
	head, herr := runBlackDetect(ctx, ffmpegBin, absPath, demux, 0, headWin)
	tailStart := math.Max(dur-blackWindowS, dur*0.75)
	tail, terr := runBlackDetect(ctx, ffmpegBin, absPath, demux, tailStart, dur-tailStart)
	if herr != nil && terr != nil {
		return out, nil
	}
	if out.Intro, out.Credits = MarkersFromBlackSegments(head, tail, dur); out.Intro != nil || out.Credits != nil {
		out.Source = MarkerSourceBlackFrame
	}
	return out, nil
}

func checkMarkerSource(absPath string) error {
	if absPath == "" || strings.ContainsAny(absPath, "\x00\r\n") || !filepath.IsAbs(absPath) {
		return errors.New("invalid path")
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		return fmt.Errorf("file not accessible: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return errors.New("path is not a regular media file")
	}
	return nil
}

func runChapterProbe(ctx context.Context, bin, absPath, demux string) ([]byte, error) {
	pctx, cancel := context.WithTimeout(ctx, chapterProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin,
		"-v", "error",
		"-print_format", "json",
		"-show_chapters",
		"-show_entries", "format=duration",
		"-protocol_whitelist", "file",
		"-f", demux,
		"-i", "file:"+absPath,
	)
	procutil.Configure(cmd)
	stderr := &tailBuf{max: 4096}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	release := procutil.TieToParentLifetime(cmd)
	defer release()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxChapterProbeBytes))
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		if pctx.Err() != nil {
			return nil, fmt.Errorf("reading chapters took too long and was stopped: %w", pctx.Err())
		}
		return nil, unreadableFileError(absPath, stderr.String())
	}
	if readErr != nil {
		return nil, readErr
	}
	return raw, nil
}

func runBlackDetect(ctx context.Context, bin, absPath, demux string, startS, windowS float64) ([]BlackSegment, error) {
	if windowS <= 0 {
		return nil, nil
	}
	pctx, cancel := context.WithTimeout(ctx, blackDetectTimeout)
	defer cancel()
	args := []string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "info", "-protocol_whitelist", "file"}
	if startS > 0 {
		args = append(args, "-ss", strconv.FormatFloat(startS, 'f', 3, 64))
	}
	args = append(args,
		"-t", strconv.FormatFloat(windowS, 'f', 3, 64),
		"-f", demux, "-i", "file:"+absPath,
		"-map", "0:v:0", "-an", "-sn", "-dn", "-threads", "2",
		"-vf", "blackdetect=d=0.4:pix_th=0.10",
		"-f", "null", "-",
	)
	cmd := exec.CommandContext(pctx, bin, args...)
	procutil.Configure(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	release := procutil.TieToParentLifetime(cmd)
	defer release()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	segs := []BlackSegment{}
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for sc.Scan() {
		if len(segs) >= maxBlackSegments {
			continue
		}
		if seg, ok := ParseBlackDetectLine(sc.Text(), startS); ok {
			segs = append(segs, seg)
		}
	}
	_, _ = io.Copy(io.Discard, stderr)
	if err := cmd.Wait(); err != nil {
		if pctx.Err() != nil {
			return nil, fmt.Errorf("black-frame scan took too long and was stopped: %w", pctx.Err())
		}
		return nil, errors.New("black-frame scan failed")
	}
	return segs, nil
}

func validRange(r *MarkerRange) *MarkerRange {
	if r == nil || !finiteNonNeg(r.StartS) || !finiteNonNeg(r.EndS) || r.EndS <= r.StartS {
		return nil
	}
	return r
}

// SaveSkipMarkers stores markers for one file, replacing earlier ones, and keeps the table under its cap.
func SaveSkipMarkers(ctx context.Context, dbm *db.Manager, m SkipMarkers) (SkipMarkers, error) {
	if dbm == nil {
		return SkipMarkers{}, errors.New("database unavailable")
	}
	m.RelPath = strings.TrimSpace(m.RelPath)
	if m.RelPath == "" || len(m.RelPath) > 1024 || strings.ContainsAny(m.RelPath, "\x00\r\n") || len(m.RootID) > 128 {
		return SkipMarkers{}, errors.New("invalid marker file")
	}
	m.Intro, m.Credits = validRange(m.Intro), validRange(m.Credits)
	switch m.Source {
	case MarkerSourceChapters, MarkerSourceBlackFrame, MarkerSourceNone:
	default:
		return SkipMarkers{}, fmt.Errorf("invalid marker source %q", m.Source)
	}
	m.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	nullable := func(r *MarkerRange, end bool) any {
		if r == nil {
			return nil
		}
		if end {
			return r.EndS
		}
		return r.StartS
	}
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO media_skip_markers (root_id, rel_path, intro_start_s, intro_end_s, credits_start_s, credits_end_s, source, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(root_id, rel_path) DO UPDATE SET intro_start_s = excluded.intro_start_s, intro_end_s = excluded.intro_end_s,
			   credits_start_s = excluded.credits_start_s, credits_end_s = excluded.credits_end_s,
			   source = excluded.source, updated_at = excluded.updated_at`,
			m.RootID, m.RelPath, nullable(m.Intro, false), nullable(m.Intro, true),
			nullable(m.Credits, false), nullable(m.Credits, true), m.Source, m.UpdatedAt,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`DELETE FROM media_skip_markers WHERE rowid IN (
			   SELECT rowid FROM media_skip_markers ORDER BY updated_at ASC
			   LIMIT MAX(0, (SELECT COUNT(*) FROM media_skip_markers) - ?))`,
			maxSkipMarkerRows,
		)
		return err
	})
	if err != nil {
		return SkipMarkers{}, err
	}
	return m, nil
}

// LoadSkipMarkers returns the stored markers for one file; found is false when none were saved.
func LoadSkipMarkers(ctx context.Context, dbm *db.Manager, rootID, relPath string) (SkipMarkers, bool, error) {
	if dbm == nil {
		return SkipMarkers{}, false, errors.New("database unavailable")
	}
	var is, ie, cs, ce sql.NullFloat64
	m := SkipMarkers{RootID: rootID, RelPath: relPath}
	err := dbm.ReadMain().QueryRowContext(ctx,
		`SELECT intro_start_s, intro_end_s, credits_start_s, credits_end_s, source, updated_at
		 FROM media_skip_markers WHERE root_id = ? AND rel_path = ?`, rootID, relPath,
	).Scan(&is, &ie, &cs, &ce, &m.Source, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return SkipMarkers{}, false, err
	}
	if is.Valid && ie.Valid {
		m.Intro = validRange(&MarkerRange{StartS: is.Float64, EndS: ie.Float64})
	}
	if cs.Valid && ce.Valid {
		m.Credits = validRange(&MarkerRange{StartS: cs.Float64, EndS: ce.Float64})
	}
	return m, true, nil
}
