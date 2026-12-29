package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/procutil"
)

const maxProbeBytes = 8 << 20 // 8 MiB stdout cap

// DemuxerForExt pins the ffprobe/ffmpeg demuxer from the verified file extension so disguised HLS/concat playlists fail to parse.
func DemuxerForExt(ext string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mkv", ".webm":
		return "matroska", true
	case ".mp4", ".m4v", ".mov":
		return "mov", true
	case ".avi":
		return "avi", true
	default:
		return "", false
	}
}

type ProbeResult struct {
	Path               string   `json:"path"`
	SizeBytes          int64    `json:"size_bytes"`
	DurationSeconds    float64  `json:"duration_seconds"`
	Width              int      `json:"width"`
	Height             int      `json:"height"`
	MeasuredResolution string   `json:"measured_resolution"`
	VideoCodec         string   `json:"video_codec"`
	IsHDR              bool     `json:"is_hdr"`
	HasDolbyVision     bool     `json:"has_dolby_vision"`
	AudioLanguages     []string `json:"audio_languages"`
	SubtitleLanguages  []string `json:"subtitle_languages"`
	Warnings           []string `json:"warnings"`
	VerifiedOK         bool     `json:"verified_ok"`
}

type VideoStream struct {
	Index          int     `json:"index"`
	Codec          string  `json:"codec"`
	Profile        string  `json:"profile"`
	PixFmt         string  `json:"pix_fmt"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	BitDepth       int     `json:"bit_depth"`
	ColorTransfer  string  `json:"color_transfer"`
	ColorPrimaries string  `json:"color_primaries"`
	ColorSpace     string  `json:"color_space"`
	HDR            string  `json:"hdr"` // "" | "HDR10" | "HLG" | "DV"
	DVProfile      int     `json:"dv_profile"`
	BitrateBps     int64   `json:"bitrate_bps"`
	FPS            float64 `json:"fps"`
	Default        bool    `json:"default"`
	// DurationSeconds is this stream's own length (0 when the container does not record it).
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
}

type AudioStream struct {
	Index         int    `json:"index"`
	Codec         string `json:"codec"`
	Profile       string `json:"profile"`
	Channels      int    `json:"channels"`
	ChannelLayout string `json:"channel_layout"`
	Language      string `json:"language"`
	Title         string `json:"title"`
	BitrateBps    int64  `json:"bitrate_bps"`
	Default       bool   `json:"default"`
	Forced        bool   `json:"forced"`
	// DurationSeconds is this stream's own length (0 when the container does not record it).
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
}

type SubtitleStream struct {
	Index           int    `json:"index"`
	Codec           string `json:"codec"`
	Language        string `json:"language"`
	Title           string `json:"title"`
	Forced          bool   `json:"forced"`
	Default         bool   `json:"default"`
	HearingImpaired bool   `json:"hearing_impaired"`
	ImageBased      bool   `json:"image_based"`
}

type Hint struct {
	Level             string `json:"level"` // ok | info | warn
	Code              string `json:"code"`
	Message           string `json:"message"`
	RecommendedPreset string `json:"recommended_preset,omitempty"`
}

type InspectResult struct {
	RelPath         string           `json:"rel_path"`
	Container       string           `json:"container"`
	ContainerLong   string           `json:"container_long"`
	DurationSeconds float64          `json:"duration_seconds"`
	SizeBytes       int64            `json:"size_bytes"`
	BitrateBps      int64            `json:"bitrate_bps"`
	Video           []VideoStream    `json:"video"`
	Audio           []AudioStream    `json:"audio"`
	Subtitles       []SubtitleStream `json:"subtitles"`
	Attachments     int              `json:"attachments"`  // embedded files such as subtitle fonts
	CoverArt        int              `json:"cover_art"`    // embedded poster or thumbnail images
	DataStreams     int              `json:"data_streams"` // timecode, camera metadata and similar
	Verdict         string           `json:"verdict"`      // direct_play | remux | transcode_audio | transcode_video
	Hints           []Hint           `json:"hints"`
	Probe           ProbeResult      `json:"probe"`
}

type ffprobeOutput struct {
	Format struct {
		FormatName     string `json:"format_name"`
		FormatLongName string `json:"format_long_name"`
		Duration       string `json:"duration"`
		Size           string `json:"size"`
		BitRate        string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		Index            int               `json:"index"`
		CodecType        string            `json:"codec_type"`
		CodecName        string            `json:"codec_name"`
		Profile          string            `json:"profile"`
		PixFmt           string            `json:"pix_fmt"`
		BitsPerRawSample string            `json:"bits_per_raw_sample"`
		Width            int               `json:"width"`
		Height           int               `json:"height"`
		ColorTransfer    string            `json:"color_transfer"`
		ColorPrimaries   string            `json:"color_primaries"`
		ColorSpace       string            `json:"color_space"`
		BitRate          string            `json:"bit_rate"`
		AvgFrameRate     string            `json:"avg_frame_rate"`
		Duration         string            `json:"duration"`
		Channels         int               `json:"channels"`
		ChannelLayout    string            `json:"channel_layout"`
		Disposition      map[string]int    `json:"disposition"`
		Tags             map[string]string `json:"tags"`
		SideDataList     []map[string]any  `json:"side_data_list"`
	} `json:"streams"`
}

func runHardenedFFprobe(ctx context.Context, ffprobeBin, absPath string, forcedDemuxer string) ([]byte, error) {
	if strings.ContainsAny(absPath, "\x00\r\n") {
		return nil, errors.New("invalid path")
	}
	demux := forcedDemuxer
	if demux == "" {
		var ok bool
		demux, ok = DemuxerForExt(filepath.Ext(absPath))
		if !ok {
			return nil, errors.New("unsupported video container extension")
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		pctx, ffprobeBin,
		"-v", "error",
		"-probesize", "10M",
		"-analyzeduration", "10M",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-protocol_whitelist", "file",
		"-f", demux,
		"-i", "file:"+absPath,
	)
	cmd.Env = childEnv()
	procutil.Configure(cmd)
	stderr := &tailBuf{max: 8192}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxProbeBytes))
	_, _ = io.Copy(io.Discard, stdout) // drain any excess output so ffprobe never blocks writing to pipe
	waitErr := cmd.Wait()
	if waitErr != nil {
		if pctx.Err() != nil {
			return nil, fmt.Errorf("reading the file took too long and was stopped: %w", pctx.Err())
		}
		return nil, unreadableFileError(absPath, stderr.String())
	}
	if readErr != nil {
		return nil, readErr
	}
	return bytes.TrimSpace(raw), nil
}

// unreadableFileError explains an ffprobe failure in plain words. ffprobe's own lines are kept as detail,
// minus the host path and the memory addresses that make them unreadable.
func unreadableFileError(absPath, stderr string) error {
	const msg = "this file could not be read as a video; it may be empty, cut off, damaged, or not the kind of file its extension says"
	detail := strings.ReplaceAll(stderr, "file:"+absPath, "")
	detail = strings.ReplaceAll(detail, absPath, "")
	lines := []string{}
	for _, line := range strings.Split(detail, "\n") {
		if at := strings.Index(line, " @ 0x"); strings.HasPrefix(line, "[") && at > 0 {
			if end := strings.Index(line, "]"); end > at {
				line = line[:at] + line[end:]
			}
		}
		line = strings.Trim(strings.TrimSpace(line), ": ")
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return errors.New(msg)
	}
	detail = strings.Join(lines, "; ")
	if len(detail) > 180 {
		detail = detail[:180] + "…"
	}
	return fmt.Errorf("%s (%s)", msg, detail)
}

// ProbeFile runs hardened ffprobe on a local media file and cross-checks measured facts against filename claims.
func ProbeFile(ctx context.Context, filePath string, expectedMinMinutes float64) (ProbeResult, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("file not accessible: %w", err)
	}
	if !info.Mode().IsRegular() {
		return ProbeResult{}, errors.New("path is not a regular media file")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		return ProbeResult{}, errors.New("ffprobe not found in PATH")
	}
	raw, err := runHardenedFFprobe(ctx, ffprobeBin, filePath, "")
	if err != nil {
		return ProbeResult{}, err
	}
	return AnalyzeProbeJSON(filePath, info.Size(), raw, expectedMinMinutes)
}

// InspectFile runs hardened ffprobe and returns full Video/Audio/Subtitle streams + playback compatibility analysis.
func InspectFile(ctx context.Context, absPath, relPath string) (InspectResult, error) {
	return InspectFileWithBin(ctx, "", absPath, relPath, "")
}

func isValidLoopbackHTTPURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n \t") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil {
		return false
	}
	if u.Hostname() != "127.0.0.1" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return false
	}
	return true
}

// InspectLoopbackHTTP probes a Vibarr-owned 127.0.0.1 HTTP Range stream URL using an extension-pinned
// demuxer so virtual on-demand streams get the exact same Video/Audio/Subtitle analysis as local files.
func InspectLoopbackHTTP(ctx context.Context, loopbackURL, fileName string, fileSize int64) (InspectResult, error) {
	if !isValidLoopbackHTTPURL(loopbackURL) {
		return InspectResult{}, errors.New("only internal loopback stream URLs may be probed")
	}
	demux, ok := DemuxerForExt(filepath.Ext(fileName))
	if !ok {
		return InspectResult{}, errors.New("unsupported video container extension")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		return InspectResult{}, errors.New("ffprobe not found in PATH")
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		pctx, ffprobeBin,
		"-v", "error",
		"-probesize", "5M",
		"-analyzeduration", "3M",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-protocol_whitelist", "http,tcp",
		"-seekable", "1",
		"-f", demux,
		"-i", loopbackURL,
	)
	cmd.Env = childEnv()
	procutil.Configure(cmd)
	stderr := &tailBuf{max: 8192}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return InspectResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return InspectResult{}, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxProbeBytes))
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if waitErr != nil {
		if pctx.Err() != nil {
			return InspectResult{}, fmt.Errorf("probing stream timed out: %w", pctx.Err())
		}
		return InspectResult{}, unreadableFileError(fileName, stderr.String())
	}
	if readErr != nil {
		return InspectResult{}, readErr
	}
	return AnalyzeStreamsJSON(fileName, fileSize, bytes.TrimSpace(raw))
}

// InspectFileWithBin allows injecting ffprobe path (for unit tests) and optional forced demuxer.
func InspectFileWithBin(ctx context.Context, ffprobeBin, absPath, relPath, forcedDemuxer string) (InspectResult, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return InspectResult{}, fmt.Errorf("file not accessible: %w", err)
	}
	if !info.Mode().IsRegular() {
		return InspectResult{}, errors.New("path is not a regular media file")
	}
	if ffprobeBin == "" {
		ffprobeBin, err = exec.LookPath("ffprobe")
		if err != nil {
			return InspectResult{}, errors.New("ffprobe not found in PATH")
		}
	}
	key := probeKey{bin: ffprobeBin, path: absPath, demuxer: forcedDemuxer, size: info.Size(), modNano: info.ModTime().UnixNano()}
	raw, cached := probeResults.get(key)
	if !cached {
		raw, err = runHardenedFFprobe(ctx, ffprobeBin, absPath, forcedDemuxer)
		if err != nil {
			return InspectResult{}, err
		}
		// A file changed moments ago may still be changing within its timestamp's resolution.
		if time.Since(info.ModTime()) > probeSettleTime {
			probeResults.put(key, raw)
		}
	}
	return AnalyzeStreamsJSON(relPath, info.Size(), raw)
}

// probeKey identifies one version of a file: a rewrite changes its size or modification time.
type probeKey struct {
	bin, path, demuxer string
	size, modNano      int64
}

const (
	probeCacheEntries  = 256
	probeCacheMaxBytes = 256 << 10
	probeCacheTTL      = 10 * time.Minute
	probeSettleTime    = 3 * time.Second
)

type probeEntry struct {
	raw   []byte
	added time.Time
}

// probeCache remembers ffprobe's answer for files that have not changed, so the dry run, queueing and
// starting of one conversion read the file once instead of three times.
type probeCache struct {
	mu      sync.Mutex
	entries map[probeKey]probeEntry
	order   []probeKey
}

var probeResults = &probeCache{entries: map[probeKey]probeEntry{}}

func (c *probeCache) get(k probeKey) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok || time.Since(e.added) > probeCacheTTL {
		return nil, false
	}
	return e.raw, true
}

func (c *probeCache) put(k probeKey, raw []byte) {
	if len(raw) > probeCacheMaxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[k]; !ok {
		if len(c.order) >= probeCacheEntries {
			delete(c.entries, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, k)
	}
	c.entries[k] = probeEntry{raw: raw, added: time.Now()}
}

// AnalyzeStreamsJSON parses ffprobe JSON into structured Video/Audio/Subtitle streams + compatibility verdict & hints.
func AnalyzeStreamsJSON(relPath string, sizeBytes int64, rawJSON []byte) (InspectResult, error) {
	var parsed ffprobeOutput
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		return InspectResult{}, fmt.Errorf("parse ffprobe json: %w", err)
	}
	probeRes := analyzeProbe(relPath, sizeBytes, parsed, 0)

	dur := parseFinite(parsed.Format.Duration)
	bps, _ := strconv.ParseInt(parsed.Format.BitRate, 10, 64)
	if sizeBytes == 0 {
		sizeBytes, _ = strconv.ParseInt(parsed.Format.Size, 10, 64)
	}

	out := InspectResult{
		RelPath:         relPath,
		Container:       parsed.Format.FormatName,
		ContainerLong:   parsed.Format.FormatLongName,
		DurationSeconds: dur,
		SizeBytes:       sizeBytes,
		BitrateBps:      bps,
		Video:           []VideoStream{},
		Audio:           []AudioStream{},
		Subtitles:       []SubtitleStream{},
		Hints:           []Hint{},
		Probe:           probeRes,
	}

	limit := len(parsed.Streams)
	if limit > 256 {
		limit = 256
	}

	for _, st := range parsed.Streams[:limit] {
		sBps, _ := strconv.ParseInt(st.BitRate, 10, 64)
		if sBps == 0 {
			if rawBPS := tagCI(st.Tags, "BPS"); rawBPS != "" {
				sBps, _ = strconv.ParseInt(rawBPS, 10, 64)
			}
		}
		lang := strings.ToLower(strings.TrimSpace(tagCI(st.Tags, "language")))
		if lang == "" {
			lang = "und"
		}
		title := strings.TrimSpace(tagCI(st.Tags, "title"))

		switch st.CodecType {
		case "video":
			if st.Disposition["attached_pic"] == 1 {
				out.CoverArt++
				continue
			}
			hdr := ""
			dvProfile := 0
			ct := strings.ToLower(st.ColorTransfer)
			if ct == "smpte2084" {
				hdr = "HDR10"
			} else if ct == "arib-std-b67" {
				hdr = "HLG"
			}
			for _, sd := range st.SideDataList {
				if t, ok := sd["side_data_type"].(string); ok && strings.Contains(strings.ToLower(t), "dovi") {
					hdr = "DV"
					if p, ok := sd["dv_profile"].(float64); ok {
						dvProfile = int(p)
					}
				}
			}
			out.Video = append(out.Video, VideoStream{
				Index:           st.Index,
				Codec:           strings.ToLower(st.CodecName),
				Profile:         st.Profile,
				PixFmt:          strings.ToLower(st.PixFmt),
				Width:           st.Width,
				Height:          st.Height,
				BitDepth:        inferBitDepth(st.PixFmt, st.BitsPerRawSample),
				ColorTransfer:   strings.ToLower(st.ColorTransfer),
				ColorPrimaries:  strings.ToLower(st.ColorPrimaries),
				ColorSpace:      strings.ToLower(st.ColorSpace),
				HDR:             hdr,
				DVProfile:       dvProfile,
				BitrateBps:      sBps,
				FPS:             parseFPS(st.AvgFrameRate),
				Default:         st.Disposition["default"] == 1,
				DurationSeconds: streamDurationSeconds(st.Duration, st.Tags),
			})
		case "audio":
			out.Audio = append(out.Audio, AudioStream{
				Index:           st.Index,
				Codec:           strings.ToLower(st.CodecName),
				Profile:         st.Profile,
				Channels:        st.Channels,
				ChannelLayout:   st.ChannelLayout,
				Language:        lang,
				Title:           title,
				BitrateBps:      sBps,
				Default:         st.Disposition["default"] == 1,
				Forced:          st.Disposition["forced"] == 1,
				DurationSeconds: streamDurationSeconds(st.Duration, st.Tags),
			})
		case "subtitle":
			c := strings.ToLower(st.CodecName)
			img := c == "hdmv_pgs_subtitle" || c == "dvd_subtitle" || c == "dvb_subtitle" || c == "xsub"
			out.Subtitles = append(out.Subtitles, SubtitleStream{
				Index:           st.Index,
				Codec:           c,
				Language:        lang,
				Title:           title,
				Forced:          st.Disposition["forced"] == 1,
				Default:         st.Disposition["default"] == 1,
				HearingImpaired: st.Disposition["hearing_impaired"] == 1,
				ImageBased:      img,
			})
		case "attachment":
			out.Attachments++
		case "data":
			out.DataStreams++
		}
	}

	out.Verdict, out.Hints = Compat(out)
	return out, nil
}

// Compat computes structured playback compatibility hints and an overall verdict.
func Compat(in InspectResult) (string, []Hint) {
	hints := []Hint{}
	rank := 0 // 0=direct_play, 1=remux, 2=transcode_audio, 3=transcode_video
	bump := func(r int) {
		if r > rank {
			rank = r
		}
	}

	if len(in.Video) == 0 || in.DurationSeconds <= 0 {
		hints = append(hints, Hint{Level: "warn", Code: "not_playable", Message: "No playable video stream or zero duration detected."})
		return "transcode_video", hints
	}

	v := in.Video[0]
	isMP4 := strings.Contains(strings.ToLower(in.Container), "mp4") || strings.Contains(strings.ToLower(in.Container), "mov")
	isMKV := strings.Contains(strings.ToLower(in.Container), "matroska")

	switch v.Codec {
	case "h264":
		if v.BitDepth > 8 || strings.Contains(strings.ToLower(v.Profile), "10") {
			bump(3)
			hints = append(hints, Hint{Level: "warn", Code: "video_transcode", Message: "10-bit H.264 (Hi10P) is unsupported by most hardware decoders.", RecommendedPreset: "1080p-h264-compat"})
		} else if isMKV {
			bump(1)
			hints = append(hints, Hint{Level: "info", Code: "remux_browser", Message: "H.264 video in MKV container — remux to MP4 for universal browser playback.", RecommendedPreset: "audio-aac-remux"})
		}
	case "hevc":
		hints = append(hints, Hint{Level: "info", Code: "hevc_client", Message: "HEVC direct-plays on Apple/TV apps; older web browsers may need H.264."})
	case "mpeg2video", "vc1", "mpeg4":
		bump(3)
		hints = append(hints, Hint{Level: "warn", Code: "video_transcode", Message: fmt.Sprintf("Legacy codec (%s) is a strong candidate for H.264 conversion.", strings.ToUpper(v.Codec)), RecommendedPreset: "1080p-h264-compat"})
	}

	if v.Height > 1080 && in.SizeBytes > 20*1024*1024*1024 {
		hints = append(hints, Hint{Level: "info", Code: "space_saver", Message: "Large 4K file (>20 GB) — Compact HEVC 1080p can save significant disk space.", RecommendedPreset: "1080p-hevc-direct"})
	}
	if v.HDR == "HDR10" || v.HDR == "HLG" {
		hints = append(hints, Hint{Level: "info", Code: "hdr_tonemap", Message: fmt.Sprintf("%s stream — SDR displays require tone-mapping.", v.HDR)})
	}
	if v.HDR == "DV" && v.DVProfile == 5 {
		hints = append(hints, Hint{Level: "warn", Code: "dv_p5", Message: "Dolby Vision Profile 5 lacks an HDR10 base layer and renders wrong colors on non-DV devices."})
	}

	nonEngAudio := 0
	for _, a := range in.Audio {
		if a.Codec == "truehd" || a.Codec == "dts" || a.Codec == "mlp" {
			bump(2)
			hints = append(hints, Hint{Level: "warn", Code: "audio_transcode", Message: fmt.Sprintf("Stream #%d (%s) is a DTS-HD/TrueHD transcode candidate for web/TV clients.", a.Index, strings.ToUpper(a.Codec)), RecommendedPreset: "audio-aac-remux"})
		} else if (a.Codec == "flac" || strings.HasPrefix(a.Codec, "pcm_")) && isMP4 {
			bump(2)
			hints = append(hints, Hint{Level: "info", Code: "audio_container", Message: fmt.Sprintf("Stream #%d (%s) needs AAC conversion for MP4 compatibility.", a.Index, strings.ToUpper(a.Codec)), RecommendedPreset: "audio-aac-remux"})
		}
		if a.Language != "eng" && a.Language != "en" && a.Language != "und" {
			nonEngAudio++
		}
	}

	nonEngSubs := 0
	hasImgSubs := false
	hasStyledSubs := false
	for _, s := range in.Subtitles {
		if s.ImageBased {
			hasImgSubs = true
		}
		if s.Codec == "ass" || s.Codec == "ssa" {
			hasStyledSubs = true
		}
		if s.Language != "eng" && s.Language != "en" && s.Language != "und" {
			nonEngSubs++
		}
	}
	if hasImgSubs {
		hints = append(hints, Hint{Level: "warn", Code: "image_subs", Message: "PGS/DVD image subtitles force burn-in on most web players."})
	}
	if hasStyledSubs {
		hints = append(hints, Hint{Level: "info", Code: "styled_subs", Message: "ASS/SSA subtitle styling is flattened if converted to MP4 mov_text."})
	}
	if nonEngAudio > 1 || nonEngSubs > 3 {
		hints = append(hints, Hint{Level: "info", Code: "strip_candidate", Message: fmt.Sprintf("Contains %d non-English audio and %d non-English subtitle tracks.", nonEngAudio, nonEngSubs), RecommendedPreset: "strip-non-english"})
	}

	verdict := "direct_play"
	switch rank {
	case 1:
		verdict = "remux"
	case 2:
		verdict = "transcode_audio"
	case 3:
		verdict = "transcode_video"
	}
	if verdict == "direct_play" && len(hints) == 0 {
		hints = append(hints, Hint{Level: "ok", Code: "direct_play", Message: "Direct-Play Ready across modern browsers, TVs, and mobile clients."})
	}
	return verdict, hints
}

// AnalyzeProbeJSON parses ffprobe JSON and compares measured reality against release-name claims.
func AnalyzeProbeJSON(filePath string, sizeBytes int64, rawJSON []byte, expectedMinMinutes float64) (ProbeResult, error) {
	var parsed ffprobeOutput
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		return ProbeResult{}, fmt.Errorf("parse ffprobe json: %w", err)
	}
	return analyzeProbe(filePath, sizeBytes, parsed, expectedMinMinutes), nil
}

func analyzeProbe(filePath string, sizeBytes int64, parsed ffprobeOutput, expectedMinMinutes float64) ProbeResult {
	dur := parseFinite(parsed.Format.Duration)
	res := ProbeResult{
		Path:              filePath,
		SizeBytes:         sizeBytes,
		DurationSeconds:   dur,
		AudioLanguages:    []string{},
		SubtitleLanguages: []string{},
		Warnings:          []string{},
		VerifiedOK:        true,
	}

	seenAudio := map[string]bool{}
	seenSub := map[string]bool{}

	for _, st := range parsed.Streams {
		switch st.CodecType {
		case "video":
			if st.Disposition["attached_pic"] == 1 {
				continue
			}
			if res.Width == 0 {
				res.Width = st.Width
				res.Height = st.Height
				res.VideoCodec = st.CodecName
				res.MeasuredResolution = classifyResolution(st.Width, st.Height)
			}
			ct := strings.ToLower(st.ColorTransfer)
			if ct == "smpte2084" || ct == "arib-std-b67" {
				res.IsHDR = true
			}
			for _, sd := range st.SideDataList {
				if t, ok := sd["side_data_type"].(string); ok && strings.Contains(strings.ToLower(t), "dovi") {
					res.HasDolbyVision = true
					res.IsHDR = true
				}
			}
		case "audio":
			lang := strings.ToLower(strings.TrimSpace(tagCI(st.Tags, "language")))
			if lang == "" {
				lang = "und"
			}
			if !seenAudio[lang] {
				seenAudio[lang] = true
				res.AudioLanguages = append(res.AudioLanguages, lang)
			}
		case "subtitle":
			lang := strings.ToLower(strings.TrimSpace(tagCI(st.Tags, "language")))
			if lang == "" {
				lang = "und"
			}
			if !seenSub[lang] {
				seenSub[lang] = true
				res.SubtitleLanguages = append(res.SubtitleLanguages, lang)
			}
		}
	}

	claimed := decision.Parse(filepath.Base(filePath), float64(sizeBytes)/(1024*1024*1024))
	// Accept cropped ultrawide 4K cinema encodes (e.g. 3840x1588 / 3840x1392) whose width is true 4K
	// (MeasuredResolution == "2160p"), while still rejecting fake 4K files (e.g. 1920x1080 labeled 2160p).
	if claimed.Resolution == "2160p" && res.Height > 0 && res.MeasuredResolution != "2160p" && res.Height < 1600 {
		res.VerifiedOK = false
		res.Warnings = append(res.Warnings, fmt.Sprintf("Filename claims 2160p but measured %dx%d (%s)", res.Width, res.Height, res.MeasuredResolution))
	}
	for _, h := range claimed.HDR {
		if h == "DV" && !res.HasDolbyVision {
			res.Warnings = append(res.Warnings, "Filename claims Dolby Vision (DV) but no DoVi RPU side-data found")
		}
	}
	if expectedMinMinutes > 0 && dur > 0 && (dur/60.0) < expectedMinMinutes {
		res.VerifiedOK = false
		res.Warnings = append(res.Warnings, fmt.Sprintf("Truncated or wrong file: duration %.1f min is below expected %.1f min", dur/60.0, expectedMinMinutes))
	}
	if res.Width == 0 || res.Height == 0 {
		res.VerifiedOK = false
		res.Warnings = append(res.Warnings, "No playable video stream detected")
	}

	return res
}

func tagCI(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// streamDurationSeconds returns one stream's length: MP4/MOV report it as a number, Matroska stores it
// in a per-stream DURATION tag ("01:58:03.120000000"). Returns 0 when neither is present.
func streamDurationSeconds(raw string, tags map[string]string) float64 {
	if d := parseFinite(raw); d > 0 {
		return d
	}
	for k, v := range tags {
		if !strings.HasPrefix(strings.ToUpper(k), "DURATION") {
			continue
		}
		parts := strings.Split(strings.TrimSpace(v), ":")
		if len(parts) != 3 {
			continue
		}
		h, err1 := strconv.ParseFloat(parts[0], 64)
		m, err2 := strconv.ParseFloat(parts[1], 64)
		sec, err3 := strconv.ParseFloat(parts[2], 64)
		if err1 == nil && err2 == nil && err3 == nil && h >= 0 && m >= 0 && sec >= 0 {
			if d := h*3600 + m*60 + sec; d > 0 && !math.IsInf(d, 0) {
				return d
			}
		}
	}
	return 0
}

func inferBitDepth(pixFmt, bitsRaw string) int {
	if b, err := strconv.Atoi(strings.TrimSpace(bitsRaw)); err == nil && b >= 8 && b <= 16 {
		return b
	}
	low := strings.ToLower(pixFmt)
	switch {
	case strings.Contains(low, "12le") || strings.Contains(low, "12be"):
		return 12
	case strings.Contains(low, "10le") || strings.Contains(low, "10be") || strings.Contains(low, "p010"):
		return 10
	default:
		return 8
	}
}

func parseFPS(raw string) float64 {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	if len(parts) == 2 {
		num, err1 := strconv.ParseFloat(parts[0], 64)
		den, err2 := strconv.ParseFloat(parts[1], 64)
		if err1 == nil && err2 == nil && den > 0 {
			if q := num / den; !math.IsNaN(q) && math.Abs(q) < 1e6 {
				return float64(int(q*1000+0.5)) / 1000
			}
			return 0
		}
	}
	return parseFinite(raw)
}

// parseFinite reads a number from ffprobe output; text that is not a finite number counts as 0,
// because NaN and infinity cannot be written to JSON.
func parseFinite(raw string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func classifyResolution(w, h int) string {
	switch {
	case w >= 3600 || h >= 2000:
		return "2160p"
	case w >= 1800 || h >= 1000:
		return "1080p"
	case w >= 1200 || h >= 700:
		return "720p"
	case h > 0:
		return "480p"
	default:
		return "unknown"
	}
}
