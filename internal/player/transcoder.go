package player

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/procutil"
)

// Playback modes, from cheapest to most expensive.
const (
	ModeDirectPlay   = "direct_play"
	ModeDirectStream = "direct_stream"
	ModeTranscode    = "transcode"
	ModeUnavailable  = "unavailable"
)

// Delivery formats for a decision.
const (
	DeliveryFile = "file"
	DeliveryHLS  = "hls"
	DeliveryFMP4 = "fmp4"
)

const (
	hlsSegmentSec  = 4
	fmp4KeyframeS  = 2
	audioBitrate   = "192k"
	keepBehindSegs = 240
)

var (
	ErrSessionNotFound      = errors.New("playback session not found")
	ErrTooManyUserSessions  = errors.New("too many playback sessions for this account; close another player and try again")
	ErrTooManySessions      = errors.New("the server is busy with other playback sessions; try again shortly")
	ErrFFmpegMissing        = errors.New("ffmpeg is not installed on this server")
	ErrManagerClosed        = errors.New("the server is shutting down")
	ErrPlaybackUnavailable  = errors.New("this video cannot be played with the current playback settings")
	ErrInvalidSegmentName   = errors.New("invalid segment name")
	ErrStartTimeout         = errors.New("the video did not start in time")
	ErrLiveProcessFailed    = errors.New("ffmpeg could not prepare this video for playback")
	errNoSessionNeeded      = errors.New("this video plays directly and needs no playback session")
	segmentNameRe           = regexp.MustCompile(`^(init\.mp4|seg_\d{5}\.(ts|m4s))$`)
	sessionIDRe             = regexp.MustCompile(`^[a-f0-9]{32}$`)
	hlsDirRe                = regexp.MustCompile(`^vibarr-hls-[a-f0-9]{32}$`)
	playlistMapURIRe        = regexp.MustCompile(`URI="([^"]*)"`)
	defaultLiveIdleTimeout  = 5 * time.Minute
	defaultLiveStartTimeout = 15 * time.Second
	gpuFailCooldown         = 60 * time.Second
)

// ClientCaps describes what the requesting player can decode.
type ClientCaps struct {
	ContainerMP4         bool   `json:"container_mp4"`
	ContainerWebM        bool   `json:"container_webm,omitempty"`
	SupportsHEVC         bool   `json:"supports_hevc"`
	SupportsAV1          bool   `json:"supports_av1"`
	SupportsHLS          bool   `json:"supports_hls"`
	IsAppleSafari        bool   `json:"is_apple_safari"`
	MaxBitrateKbps       int    `json:"max_bitrate_kbps"`
	QualityPreset        string `json:"quality"`
	ForceTranscode       bool   `json:"force_transcode,omitempty"`
	PreferredAudioLang   string `json:"preferred_audio_lang,omitempty"`
	PreferredAudioStream *int   `json:"audio_stream,omitempty"`
}

// ClientCapsFromUserAgent guesses capabilities for players that do not report their own.
func ClientCapsFromUserAgent(ua string) ClientCaps {
	low := strings.ToLower(ua)
	caps := ClientCaps{ContainerMP4: true}
	iOS := strings.Contains(low, "iphone") || strings.Contains(low, "ipad") || strings.Contains(low, "ipod")
	coreMedia := strings.Contains(low, "applecoremedia") || strings.Contains(low, "appletv") || strings.Contains(low, "cfnetwork")
	chromium := strings.Contains(low, "chrome/") || strings.Contains(low, "chromium/") || strings.Contains(low, "edg/")
	safari := strings.Contains(low, "safari/") && !chromium && !strings.Contains(low, "android")
	if iOS || coreMedia || (safari && strings.Contains(low, "macintosh")) {
		caps.IsAppleSafari = true
		caps.SupportsHLS = true
		caps.SupportsHEVC = true
		return caps
	}
	if (chromium && !strings.Contains(low, "edg/")) || strings.Contains(low, "firefox/") {
		caps.SupportsAV1 = true
	}
	return caps
}

// QualityOption is one choice in the player's quality menu.
type QualityOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	MaxHeight   int    `json:"max_height,omitempty"`
	BitrateKbps int    `json:"bitrate_kbps,omitempty"`
	Available   bool   `json:"available"`
}

var qualityPresets = []QualityOption{
	{ID: "auto", Label: "Auto"},
	{ID: "original", Label: "Original"},
	{ID: "1080p-high", Label: "1080p High (12 Mbps)", MaxHeight: 1080, BitrateKbps: 12000},
	{ID: "1080p", Label: "1080p (8 Mbps)", MaxHeight: 1080, BitrateKbps: 8000},
	{ID: "720p", Label: "720p (4 Mbps)", MaxHeight: 720, BitrateKbps: 4000},
	{ID: "480p", Label: "480p (1.5 Mbps)", MaxHeight: 480, BitrateKbps: 1500},
}

// NormalizeQuality maps a quality id to a known preset; unknown ids become "auto".
func NormalizeQuality(id string) (QualityOption, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return qualityPresets[0], true
	}
	for _, q := range qualityPresets {
		if q.ID == id {
			return q, true
		}
	}
	return qualityPresets[0], false
}

// QualityOptions lists the quality menu for a source, marking presets above its height unavailable.
func QualityOptions(src media.InspectResult) []QualityOption {
	h := 0
	if v, ok := primaryVideo(src); ok {
		h = v.Height
	}
	out := make([]QualityOption, 0, len(qualityPresets))
	for _, q := range qualityPresets {
		q.Available = q.MaxHeight == 0 || h == 0 || q.MaxHeight <= h
		out = append(out, q)
	}
	return out
}

// PlaybackDecision is the result of DecidePlayback.
type PlaybackDecision struct {
	Mode              string   `json:"mode"`
	Reason            string   `json:"reason"`
	Reasons           []string `json:"reasons"`
	Quality           string   `json:"quality"`
	Delivery          string   `json:"delivery"`
	CopyVideo         bool     `json:"copy_video"`
	AudioCopy         bool     `json:"audio_copy"`
	VideoCodecs       []string `json:"video_codecs,omitempty"`
	VideoStream       int      `json:"video_stream"`
	AudioStream       int      `json:"audio_stream"`
	TargetHeight      int      `json:"target_height,omitempty"`
	TargetBitrateKbps int      `json:"target_bitrate_kbps,omitempty"`
	ToneMap           bool     `json:"tone_map"`
	HVC1Tag           bool     `json:"hvc1_tag"`
	SourceVideoCodec  string   `json:"source_video_codec"`
	SourceAudioCodec  string   `json:"source_audio_codec,omitempty"`
	SourceHDR         string   `json:"source_hdr,omitempty"`
}

func primaryVideo(src media.InspectResult) (media.VideoStream, bool) {
	if len(src.Video) == 0 {
		return media.VideoStream{}, false
	}
	for _, v := range src.Video {
		if v.Default {
			return v, true
		}
	}
	return src.Video[0], true
}

var audioLangAliases = map[string][]string{
	"en": {"en", "eng", "english"},
	"es": {"es", "spa", "esl", "spanish", "espanol", "castellano", "latino"},
	"fr": {"fr", "fre", "fra", "french", "francais"},
	"de": {"de", "ger", "deu", "german", "deutsch"},
	"pt": {"pt", "por", "portuguese", "portugues", "pt-br", "ptbr"},
	"it": {"it", "ita", "italian", "italiano"},
	"nl": {"nl", "nld", "dut", "dutch", "nederlands"},
	"ja": {"ja", "jpn", "japanese"},
	"ko": {"ko", "kor", "korean"},
	"zh": {"zh", "chi", "zho", "chinese", "mandarin", "cantonese"},
	"hi": {"hi", "hin", "hindi"},
	"ru": {"ru", "rus", "russian"},
	"pl": {"pl", "pol", "polish"},
	"tr": {"tr", "tur", "turkish", "turkce"},
	"sv": {"sv", "swe", "swedish"},
	"cs": {"cs", "ces", "cze", "czech", "cestina"},
	"uk": {"uk", "ukr", "ukrainian"},
	"hu": {"hu", "hun", "hungarian", "magyar"},
	"no": {"no", "nor", "nob", "nno", "norwegian"},
	"da": {"da", "dan", "danish"},
}

// NormalizeAudioLang normalizes a BCP-47 / ISO-639 language tag to a canonical 2-letter code.
func NormalizeAudioLang(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, "-_,;"); i > 0 {
		s = s[:i]
	}
	for canon, aliases := range audioLangAliases {
		for _, a := range aliases {
			if s == a {
				return canon
			}
		}
	}
	return s
}

func splitAudioTitleWords(s string) map[string]bool {
	words := map[string]bool{}
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words[cur.String()] = true
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func audioStreamMatchesLang(a media.AudioStream, wantCanon string) bool {
	if wantCanon == "" {
		return false
	}
	if got := NormalizeAudioLang(a.Language); got != "" && got != "und" && got == wantCanon {
		return true
	}
	titleLow := strings.TrimSpace(a.Title)
	if titleLow == "" {
		return false
	}
	words := splitAudioTitleWords(titleLow)
	if aliases, ok := audioLangAliases[wantCanon]; ok {
		for _, al := range aliases {
			if len(al) >= 3 && words[al] {
				return true
			}
		}
	}
	return false
}

func isSecondaryAudioTrack(a media.AudioStream) bool {
	t := strings.ToLower(strings.TrimSpace(a.Title))
	if t == "" {
		return false
	}
	return strings.Contains(t, "commentary") ||
		strings.Contains(t, "audio description") ||
		strings.Contains(t, "descriptive") ||
		strings.Contains(t, "visually impaired")
}

func selectPrimaryAudio(src media.InspectResult, preferredLang string) (media.AudioStream, bool, bool) {
	if len(src.Audio) == 0 {
		return media.AudioStream{}, false, false
	}
	want := NormalizeAudioLang(preferredLang)
	if want == "" {
		want = "en"
	}
	// Pass 1: if multiple audio tracks exist, prefer one matching the viewer's language (avoiding commentary/AD tracks).
	if len(src.Audio) > 1 {
		bestIdx := -1
		bestScore := -1000
		for i, a := range src.Audio {
			if !audioStreamMatchesLang(a, want) {
				continue
			}
			sc := 100
			if isSecondaryAudioTrack(a) {
				sc -= 80
			}
			if a.Default {
				sc += 15
			}
			if a.Channels >= 6 {
				sc += 6
			} else if a.Channels >= 2 {
				sc += 3
			}
			if sc > bestScore {
				bestScore = sc
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			picked := src.Audio[bestIdx]
			isNonFirst := bestIdx != 0 && !picked.Default
			return picked, true, isNonFirst
		}
		// Pass 2: if no track explicitly matched want, prefer untagged/"und" non-commentary tracks
		// over tracks explicitly tagged with a different foreign language (common in DUAL releases).
		for i, a := range src.Audio {
			lang := NormalizeAudioLang(a.Language)
			if (lang == "" || lang == "und") && !isSecondaryAudioTrack(a) {
				return a, true, i != 0
			}
		}
	}
	for i, a := range src.Audio {
		if a.Default {
			return a, true, i != 0
		}
	}
	return src.Audio[0], true, false
}

func isMP4Family(container string) bool {
	for _, part := range strings.Split(strings.ToLower(container), ",") {
		switch strings.TrimSpace(part) {
		case "mov", "mp4", "m4v":
			return true
		}
	}
	return false
}

// isAVI reports an AVI source. AVI stores frames in decode order without display times,
// so a copied video stream with B-frames reaches the player out of order.
func isAVI(container string) bool {
	for _, part := range strings.Split(strings.ToLower(container), ",") {
		if strings.TrimSpace(part) == "avi" {
			return true
		}
	}
	return false
}

// chroma420 reports a 4:2:0 pixel format, the only layout browser decoders accept. An unknown
// format counts as 4:2:0.
func chroma420(pix string) bool {
	if pix == "" {
		return true
	}
	for _, p := range []string{"yuv420p", "yuvj420p", "nv12", "nv21", "p010", "p016"} {
		if strings.HasPrefix(pix, p) {
			return true
		}
	}
	return false
}

func videoCompatible(v media.VideoStream, caps ClientCaps) (bool, string) {
	codec := strings.ToLower(v.Codec)
	pix := strings.ToLower(v.PixFmt)
	switch codec {
	case "h264", "avc":
		if v.BitDepth > 8 || strings.Contains(pix, "10") || strings.Contains(pix, "12") {
			return false, "10-bit H.264 video cannot be decoded by browsers"
		}
		if !chroma420(pix) {
			return false, "H.264 video with full colour resolution cannot be decoded by browsers"
		}
		return true, ""
	case "hevc", "h265":
		if !caps.SupportsHEVC {
			return false, "this player cannot decode HEVC video"
		}
		if v.BitDepth > 10 || strings.Contains(pix, "12") {
			return false, "12-bit HEVC video cannot be decoded by browsers"
		}
		if !chroma420(pix) {
			return false, "HEVC video with full colour resolution cannot be decoded by browsers"
		}
		if v.DVProfile == 5 {
			return false, "Dolby Vision profile 5 has no HDR10 base layer and shows wrong colours without conversion"
		}
		return true, ""
	case "av1":
		if !caps.SupportsAV1 {
			return false, "this player cannot decode AV1 video"
		}
		if !chroma420(pix) {
			return false, "AV1 video with full colour resolution cannot be decoded by browsers"
		}
		return true, ""
	case "":
		return false, "the video codec is unknown"
	default:
		return false, strings.ToUpper(codec) + " video cannot be played by browsers"
	}
}

// webmDirect reports whether a .webm file can be handed to the client as is.
func webmDirect(src media.InspectResult, v media.VideoStream, a media.AudioStream, hasAudio bool, caps ClientCaps) bool {
	if !caps.ContainerWebM || !strings.EqualFold(filepath.Ext(src.RelPath), ".webm") {
		return false
	}
	switch strings.ToLower(v.Codec) {
	case "vp8", "vp9":
	case "av1":
		if !caps.SupportsAV1 {
			return false
		}
	default:
		return false
	}
	if !hasAudio {
		return true
	}
	switch strings.ToLower(a.Codec) {
	case "opus", "vorbis":
		return true
	}
	return false
}

func audioCompatible(a media.AudioStream, caps ClientCaps) bool {
	switch strings.ToLower(a.Codec) {
	case "aac", "mp3":
		return true
	case "ac3", "eac3":
		return caps.IsAppleSafari
	}
	return false
}

func defaultBitrateForHeight(h int) int {
	switch {
	case h >= 2160:
		return 25000
	case h >= 1440:
		return 16000
	case h >= 1080:
		return 10000
	case h >= 720:
		return 5000
	case h >= 480:
		return 2500
	default:
		return 1500
	}
}

func heightForBitrate(kbps int) int {
	switch {
	case kbps >= 12000:
		return 2160
	case kbps >= 6000:
		return 1080
	case kbps >= 3000:
		return 720
	default:
		return 480
	}
}

func minPositive(vals ...int) int {
	out := 0
	for _, v := range vals {
		if v > 0 && (out == 0 || v < out) {
			out = v
		}
	}
	return out
}

func evenHeight(h int) int {
	if h%2 != 0 {
		h--
	}
	if h < 2 {
		h = 2
	}
	return h
}

// DecidePlayback picks direct play, direct stream (remux with AAC audio) or a full transcode.
func DecidePlayback(src media.InspectResult, caps ClientCaps, policy media.LiveTranscodePolicy) PlaybackDecision {
	q, _ := NormalizeQuality(caps.QualityPreset)
	d := PlaybackDecision{Quality: q.ID, Reasons: []string{}, VideoStream: -1, AudioStream: -1, Delivery: DeliveryFile}
	v, ok := primaryVideo(src)
	if !ok {
		d.Mode = ModeUnavailable
		d.Reason = "the file has no video stream"
		d.Reasons = append(d.Reasons, d.Reason)
		return d
	}
	d.VideoStream = v.Index
	d.SourceVideoCodec = strings.ToLower(v.Codec)
	d.SourceHDR = v.HDR
	var a media.AudioStream
	var hasAudio, nonDefaultAudio bool
	if caps.PreferredAudioStream != nil {
		wantIdx := *caps.PreferredAudioStream
		for i, cand := range src.Audio {
			if cand.Index == wantIdx {
				a, hasAudio, nonDefaultAudio = cand, true, i != 0
				break
			}
		}
	}
	if !hasAudio {
		a, hasAudio, nonDefaultAudio = selectPrimaryAudio(src, caps.PreferredAudioLang)
	}
	if nonDefaultAudio && !policy.Enabled {
		// Without live transcoding no other track can be muxed in, so the file's first track plays.
		a, nonDefaultAudio = src.Audio[0], false
	}
	if hasAudio {
		d.AudioStream = a.Index
		d.SourceAudioCodec = strings.ToLower(a.Codec)
	}

	containerOK := caps.ContainerMP4 && isMP4Family(src.Container)
	videoOK, videoWhy := videoCompatible(v, caps)
	audioOK := !hasAudio || audioCompatible(a, caps)
	if !nonDefaultAudio && webmDirect(src, v, a, hasAudio, caps) {
		containerOK, videoOK, audioOK = true, true, true
	}
	audioRemux := nonDefaultAudio && containerOK
	if audioRemux {
		// Browsers default to audio track 0 on direct MP4 files; remux to select the matching language track.
		containerOK = false
		d.Reasons = append(d.Reasons, "selecting matching language audio track")
	}

	srcKbps := int(v.BitrateBps / 1000)
	if srcKbps <= 0 {
		srcKbps = int(src.BitrateBps / 1000)
	}
	limitKbps := 0
	presetHeight := 0
	if q.ID != "original" {
		limit := []int{q.BitrateKbps, caps.MaxBitrateKbps}
		if q.ID == "auto" {
			limit = append(limit, policy.DefaultMaxBitrateKbps)
		}
		limitKbps = minPositive(limit...)
		presetHeight = q.MaxHeight
	}
	downscale := presetHeight > 0 && v.Height > presetHeight
	overBitrate := limitKbps > 0 && srcKbps > limitKbps
	needDown := downscale || overBitrate

	if !containerOK && !audioRemux {
		if caps.ContainerMP4 {
			d.Reasons = append(d.Reasons, "the "+containerLabel(src.Container)+" container is not supported by this player")
		} else {
			d.Reasons = append(d.Reasons, "this player needs a streaming format instead of a file")
		}
	}
	if !videoOK {
		d.Reasons = append(d.Reasons, videoWhy)
	}
	untimed := isAVI(src.Container)
	if untimed && videoOK {
		d.Reasons = append(d.Reasons, "AVI files do not store the order of their frames, so the video is re-encoded")
	}
	if !audioOK {
		d.Reasons = append(d.Reasons, strings.ToUpper(a.Codec)+" audio is not supported by this player")
	}
	if downscale {
		d.Reasons = append(d.Reasons, fmt.Sprintf("the %s quality setting lowers %dp video to %dp", q.ID, v.Height, presetHeight))
	} else if overBitrate {
		d.Reasons = append(d.Reasons, fmt.Sprintf("the source bitrate of %d kbps is above the %d kbps limit", srcKbps, limitKbps))
	}

	d.Delivery = DeliveryFMP4
	if caps.SupportsHLS {
		d.Delivery = DeliveryHLS
	}

	switch {
	case !caps.ForceTranscode && containerOK && videoOK && audioOK && (!needDown || !policy.Enabled):
		d.Mode = ModeDirectPlay
		d.Delivery = DeliveryFile
		d.Reasons = d.Reasons[:0]
		d.Reason = "the file plays directly in this player"
		if needDown {
			d.Reason = "the file plays directly; lower qualities need live transcoding, which is turned off"
		}
		return d
	case !policy.Enabled:
		d.Mode = ModeUnavailable
		d.Reason = "live transcoding is turned off, and this file cannot play directly: " + strings.Join(d.Reasons, "; ")
		return d
	case !caps.ForceTranscode && videoOK && !needDown && !untimed:
		d.Mode = ModeDirectStream
		d.CopyVideo = true
		d.AudioCopy = !hasAudio || strings.EqualFold(a.Codec, "aac")
		d.HVC1Tag = d.SourceVideoCodec == "hevc" || d.SourceVideoCodec == "h265"
		d.Reason = "the video is copied without quality loss; " + strings.Join(d.Reasons, "; ")
		return d
	case policy.HWMode == media.LiveHWRemuxOnly:
		d.Mode = ModeUnavailable
		d.Reason = "this video needs a full transcode, but playback is set to remux only: " + strings.Join(d.Reasons, "; ")
		return d
	}
	if caps.ForceTranscode && len(d.Reasons) == 0 {
		d.Reasons = append(d.Reasons, "transcoding for player compatibility")
	}

	d.Mode = ModeTranscode
	target := v.Height
	if presetHeight > 0 && presetHeight < target {
		target = presetHeight
	} else if q.ID == "auto" && limitKbps > 0 {
		if h := heightForBitrate(limitKbps); h < target {
			target = h
		}
	}
	if target <= 0 {
		target = 1080
	}
	if target > 2160 {
		target = 2160
	}
	d.TargetHeight = evenHeight(target)
	rate := limitKbps
	if rate == 0 {
		rate = defaultBitrateForHeight(d.TargetHeight)
	}
	if srcKbps > 0 && rate > srcKbps && !downscale {
		rate = srcKbps
	}
	if rate < 500 {
		rate = 500
	}
	d.TargetBitrateKbps = rate
	if v.HDR != "" {
		if policy.HDRToneMapping {
			d.ToneMap = true
			d.Reasons = append(d.Reasons, "HDR is converted to SDR for this player")
		} else {
			d.Reasons = append(d.Reasons, "HDR tone mapping is off, so colours may look washed out")
		}
	}
	d.VideoCodecs = []string{"h264"}
	if caps.IsAppleSafari && caps.SupportsHEVC && policy.PreferHEVCApple {
		d.VideoCodecs = []string{"hevc", "h264"}
	}
	if caps.ForceTranscode {
		d.AudioCopy = false
		d.VideoCodecs = []string{"h264"}
	} else {
		d.AudioCopy = !hasAudio || strings.EqualFold(a.Codec, "aac")
	}
	d.Reason = "live transcode: " + strings.Join(d.Reasons, "; ")
	return d
}

func containerLabel(c string) string {
	first := strings.TrimSpace(strings.Split(c, ",")[0])
	if first == "" {
		return "source"
	}
	return strings.ToUpper(first)
}

// LiveArgs is the input to the ffmpeg argument builders.
type LiveArgs struct {
	InPath        string
	InputURL      string // optional internal http://127.0.0.1:<port>/s/... virtual stream URL
	InputName     string // filename used to pin the container demuxer when InputURL is set
	OutDir        string
	Source        media.InspectResult
	Decision      PlaybackDecision
	Worker        media.AssignedWorker
	Policy        media.LiveTranscodePolicy
	StartS        float64
	ToneMapFilter bool
}

const toneMapChain = "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p"

func checkCleanAbs(p string) error {
	if p == "" || strings.ContainsAny(p, "\x00\r\n") || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return errors.New("path must be absolute and clean")
	}
	return nil
}

func isLoopbackStreamURL(raw string) bool {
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
	return strings.HasPrefix(u.Path, "/s/")
}

func buildLiveCore(a LiveArgs, keyframeSec int) ([]string, error) {
	useHTTP := strings.TrimSpace(a.InputURL) != ""
	var demux string
	if useHTTP {
		if !isLoopbackStreamURL(a.InputURL) {
			return nil, errors.New("invalid loopback stream input URL")
		}
		var ok bool
		demux, ok = media.DemuxerForExt(filepath.Ext(a.InputName))
		if !ok {
			return nil, errors.New("unsupported input container")
		}
	} else {
		if err := checkCleanAbs(a.InPath); err != nil {
			return nil, fmt.Errorf("invalid input path: %w", err)
		}
		var ok bool
		demux, ok = media.DemuxerForExt(filepath.Ext(a.InPath))
		if !ok {
			return nil, errors.New("unsupported input container")
		}
	}
	d := a.Decision
	if d.Mode != ModeDirectStream && d.Mode != ModeTranscode {
		return nil, errNoSessionNeeded
	}
	var v media.VideoStream
	found := false
	for _, s := range a.Source.Video {
		if s.Index == d.VideoStream {
			v, found = s, true
		}
	}
	if !found {
		return nil, errors.New("the chosen video stream is not in the source")
	}
	audioOK := d.AudioStream < 0
	for _, s := range a.Source.Audio {
		if s.Index == d.AudioStream {
			audioOK = true
		}
	}
	if !audioOK {
		return nil, errors.New("the chosen audio stream is not in the source")
	}

	args := []string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "error"}
	sel := a.Worker.Selection()
	if !d.CopyVideo {
		switch sel.Family {
		case media.HWVAAPI:
			if !media.ValidHWDevicePath(sel.VAAPIDevice) {
				return nil, errors.New("invalid VAAPI device path")
			}
			args = append(args, "-vaapi_device", sel.VAAPIDevice)
		case media.HWQSV:
			if sel.VAAPIDevice != "" {
				if !media.ValidHWDevicePath(sel.VAAPIDevice) {
					return nil, errors.New("invalid QSV device path")
				}
				args = append(args, "-init_hw_device", "qsv=hw,child_device="+sel.VAAPIDevice, "-filter_hw_device", "hw")
			}
		}
	}
	start := a.StartS
	if math.IsNaN(start) || math.IsInf(start, 0) || start < 0 {
		start = 0
	}
	if dur := a.Source.DurationSeconds; dur > 0 && start >= dur {
		start = math.Max(0, dur-1)
	}
	if start > 0 {
		args = append(args, "-ss", strconv.FormatFloat(start, 'f', 3, 64))
	}
	if useHTTP {
		args = append(args,
			"-fflags", "+genpts+discardcorrupt",
			"-protocol_whitelist", "http,tcp",
			"-rw_timeout", "60000000",
			"-seekable", "1",
			"-reconnect", "1",
			"-reconnect_streamed", "1",
			"-reconnect_on_network_error", "1",
			"-reconnect_delay_max", "10",
			"-f", demux,
			"-i", a.InputURL,
		)
	} else {
		args = append(args, "-protocol_whitelist", "file", "-f", demux, "-i", "file:"+a.InPath)
	}
	args = append(args, "-map", "0:"+strconv.Itoa(v.Index))
	if d.AudioStream >= 0 {
		args = append(args, "-map", "0:"+strconv.Itoa(d.AudioStream))
	}
	args = append(args, "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1")

	if d.CopyVideo {
		args = append(args, "-c:v", "copy")
		if d.HVC1Tag {
			args = append(args, "-tag:v", "hvc1")
		}
	} else {
		target := d.TargetHeight
		rate := d.TargetBitrateKbps
		if a.Worker.IsCPU && target > 1080 {
			target = 1080
			if rate > 10000 {
				rate = 10000
			}
		}
		if rate <= 0 {
			rate = defaultBitrateForHeight(target)
		}
		filters := []string{}
		if target > 0 && v.Height > target {
			filters = append(filters, "scale=-2:"+strconv.Itoa(evenHeight(target)))
		} else if v.Width%2 != 0 || v.Height%2 != 0 {
			filters = append(filters, "scale=trunc(iw/2)*2:trunc(ih/2)*2")
		}
		toneMapped := false
		if d.ToneMap && a.ToneMapFilter {
			filters = append(filters, toneMapChain)
			toneMapped = true
		} else if v.BitDepth > 8 || v.HDR != "" {
			filters = append(filters, "format=yuv420p")
		}
		if sel.Family == media.HWVAAPI {
			filters = append(filters, "format=nv12,hwupload")
		}
		if len(filters) > 0 {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		_, encArgs, err := media.LiveVideoEncoderArgs(sel, media.LiveEncodeOptions{
			Codec: a.Worker.Codec, BitrateKbps: rate, CPUPreset: a.Policy.CPUPreset, CPUThreads: a.Policy.CPUThreads,
		})
		if err != nil {
			return nil, err
		}
		args = append(args, encArgs...)
		args = append(args, "-force_key_frames", "expr:gte(t,n_forced*"+strconv.Itoa(keyframeSec)+")")
		if toneMapped {
			args = append(args, "-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
		}
	}
	if d.AudioStream >= 0 {
		if d.AudioCopy {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-af", "aresample=async=1:first_pts=0", "-c:a", "aac", "-ac", "2", "-b:a", audioBitrate, "-ar", "48000")
		}
	}
	args = append(args, "-max_muxing_queue_size", "4096")
	return args, nil
}

// BuildHLSArgs returns the ffmpeg argv for an fMP4 HLS session writing into a.OutDir.
// All codecs (H.264, HEVC, AV1) use fMP4 segments (init.mp4 + seg_NNNNN.m4s) for sample-accurate
// A/V continuity across segment boundaries and universal Safari + MSE (hls.js) compatibility.
func BuildHLSArgs(a LiveArgs) ([]string, error) {
	if err := checkCleanAbs(a.OutDir); err != nil {
		return nil, fmt.Errorf("invalid output folder: %w", err)
	}
	args, err := buildLiveCore(a, hlsSegmentSec)
	if err != nil {
		return nil, err
	}
	args = append(args,
		"-avoid_negative_ts", "make_zero",
		"-max_interleave_delta", "0",
		"-f", "hls",
		"-hls_time", strconv.Itoa(hlsSegmentSec),
		"-hls_list_size", "0",
		"-hls_playlist_type", "event",
		"-hls_flags", "independent_segments+temp_file",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join(a.OutDir, "seg_%05d.m4s"),
		filepath.Join(a.OutDir, "index.m3u8"),
	)
	return args, nil
}

// BuildFMP4Args returns the ffmpeg argv for a progressive fragmented MP4 written to stdout.
func BuildFMP4Args(a LiveArgs) ([]string, error) {
	args, err := buildLiveCore(a, fmp4KeyframeS)
	if err != nil {
		return nil, err
	}
	return append(args,
		"-avoid_negative_ts", "make_zero",
		"-max_interleave_delta", "0",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-f", "mp4",
		"pipe:1",
	), nil
}

// ValidSegmentName reports whether name is a segment file a session may serve.
func ValidSegmentName(name string) bool {
	return segmentNameRe.MatchString(name)
}

// LiveManagerConfig configures a LiveTranscodeManager. Zero values pick safe defaults.
type LiveManagerConfig struct {
	BaseDir      string
	FFmpegPath   string
	IdleTimeout  time.Duration
	StartTimeout time.Duration
	ReapInterval time.Duration
	MaxPerUser   int
	MaxSessions  int
	Inventory    func(ctx context.Context) []media.GPUDevice
	ToneMap      func(ctx context.Context) bool
}

// LiveStartRequest asks for one playback session.
type LiveStartRequest struct {
	UserID     int64
	Username   string
	AbsPath    string
	InputURL   string // optional internal 127.0.0.1 virtual stream URL
	InputName  string // virtual filename for demuxer pinning when InputURL is set
	RelPath    string
	Source     media.InspectResult
	Decision   PlaybackDecision
	Policy     media.LiveTranscodePolicy
	StartS     float64
	MaxStreams int    // optional per-user stream cap (0 = use server MaxPerUser)
	OnTouch    func() // optional hook invoked on HLS playlist/segment activity to keep virtual streams alive
}

// LiveSessionInfo describes a running session.
type LiveSessionInfo struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	Mode          string    `json:"mode"`
	Reason        string    `json:"reason"`
	WorkerName    string    `json:"worker_name"`
	WorkerBackend string    `json:"worker_backend"`
	DeviceID      string    `json:"device_id,omitempty"`
	Codec         string    `json:"codec"`
	PlaylistURL   string    `json:"playlist_url,omitempty"`
	DurationS     float64   `json:"duration_s"`
	StartS        float64   `json:"start_s"`
	UserID        int64     `json:"user_id"`
	Username      string    `json:"username,omitempty"`
	Title         string    `json:"title,omitempty"`
	Throttled     bool      `json:"throttled"`
	CreatedAt     time.Time `json:"created_at"`
	LastActiveAt  time.Time `json:"last_active_at"`
}

type liveSession struct {
	info    LiveSessionInfo
	absPath string
	done    chan struct{}
	stderr  *tailWriter

	// mu guards the resources below, which stop releases exactly once.
	mu      sync.Mutex
	halted  bool
	dir     string
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	release func()
	exitErr error
	// manualWait marks a session whose stream loop, or stop, collects the process exit.
	manualWait bool
	waitOnce   sync.Once

	lastTouch   atomic.Int64
	reqSeg      atomic.Int64
	maxRevealed atomic.Int64
	throttled   atomic.Bool
	onTouch     func()
	stopOnce    sync.Once
	stopped     chan struct{}
	pruned      atomic.Int32
	reserved    bool
}

func (s *liveSession) touch(seg int) {
	s.lastTouch.Store(time.Now().UnixNano())
	if s.onTouch != nil {
		s.onTouch()
	}
	for {
		cur := s.reqSeg.Load()
		if int64(seg) <= cur || s.reqSeg.CompareAndSwap(cur, int64(seg)) {
			return
		}
	}
}

// setRelease records the worker slot to free on stop, or frees it at once if the session already stopped.
func (s *liveSession) setRelease(fn func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted {
		fn()
		return false
	}
	s.release = fn
	return true
}

// freeWorker gives the worker slot back once ffmpeg has ended; stop may call the same release again.
func (s *liveSession) freeWorker() {
	s.mu.Lock()
	release := s.release
	s.mu.Unlock()
	if release != nil {
		release()
	}
}

func (s *liveSession) makeDir(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted {
		return ErrManagerClosed
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("could not create the session folder: %w", err)
	}
	_ = os.Chmod(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, hlsOwnerFile), []byte(hlsOwner), 0o600)
	s.dir = dir
	return nil
}

// launch starts cmd unless the session was stopped while it was being prepared.
func (s *liveSession) launch(cmd *exec.Cmd, cancel context.CancelFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted {
		cancel()
		return ErrManagerClosed
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return ErrLiveProcessFailed
	}
	s.cmd, s.cancel = cmd, cancel
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.exitErr = err
		s.mu.Unlock()
		close(s.done)
	}()
	return nil
}

// launchManualWait starts cmd without spawning cmd.Wait so callers reading cmd.StdoutPipe
// finish draining stdout before waiting (per os/exec.Cmd.StdoutPipe contract).
func (s *liveSession) launchManualWait(cmd *exec.Cmd, cancel context.CancelFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted {
		cancel()
		return ErrManagerClosed
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return ErrLiveProcessFailed
	}
	s.cmd, s.cancel, s.manualWait = cmd, cancel, true
	return nil
}

func (s *liveSession) finishManualWait(cmd *exec.Cmd) error {
	s.waitOnce.Do(func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.exitErr = err
		s.mu.Unlock()
		close(s.done)
	})
	return s.getExitErr()
}

func (s *liveSession) getExitErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitErr
}

func (s *liveSession) folder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dir
}

func (s *liveSession) snapshot() LiveSessionInfo {
	info := s.info
	info.Throttled = s.throttled.Load()
	info.LastActiveAt = time.Unix(0, s.lastTouch.Load()).UTC()
	return info
}

// LiveTranscodeManager runs and cleans up live HLS and fragmented MP4 sessions.
type LiveTranscodeManager struct {
	cfg           LiveManagerConfig
	balancer      *media.LiveGPUBalancer
	mu            sync.Mutex
	sessions      map[string]*liveSession
	closed        bool
	reaperRunning bool
	stopReaper    chan struct{}
	wg            sync.WaitGroup
}

func NewLiveTranscodeManager(cfg LiveManagerConfig) *LiveTranscodeManager {
	if cfg.BaseDir == "" {
		cfg.BaseDir = os.TempDir()
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultLiveIdleTimeout
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = defaultLiveStartTimeout
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = min(cfg.IdleTimeout/3, 10*time.Second)
	}
	if cfg.MaxPerUser <= 0 {
		cfg.MaxPerUser = 3
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 16
	}
	if cfg.Inventory == nil {
		cfg.Inventory = media.DetectGPUs
	}
	if cfg.ToneMap == nil {
		cfg.ToneMap = func(ctx context.Context) bool { return media.FFmpegHasFilter(ctx, "zscale") }
	}
	m := &LiveTranscodeManager{
		cfg:        cfg,
		balancer:   media.NewLiveGPUBalancer(),
		sessions:   map[string]*liveSession{},
		stopReaper: make(chan struct{}),
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		cleanStaleHLSDirs(cfg.BaseDir, staleHLSAge)
	}()
	return m
}

// Balancer exposes the GPU balancer for telemetry.
func (m *LiveTranscodeManager) Balancer() *media.LiveGPUBalancer { return m.balancer }

func (m *LiveTranscodeManager) ffmpeg() (string, error) {
	if m.cfg.FFmpegPath != "" {
		return m.cfg.FFmpegPath, nil
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ErrFFmpegMissing
	}
	return p, nil
}

func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// reserve claims a session slot for the user, first stopping the user's older sessions of the
// same file (a seek starts a new session).
func (m *LiveTranscodeManager) reserve(kind string, req LiveStartRequest) (*liveSession, error) {
	var replaced []*liveSession
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
	sessionKey := req.AbsPath
	if sessionKey == "" {
		sessionKey = req.InputURL
	}
	if kind == "hls" || kind == "fmp4" {
		for _, s := range m.sessions {
			if s.info.Kind == kind && s.info.UserID == req.UserID && s.absPath == sessionKey {
				replaced = append(replaced, s)
			}
		}
	}
	userCount := 0
	var staleUser []*liveSession
	staleCutoff := time.Now().Add(-8 * time.Second).UnixNano()
	for _, s := range m.sessions {
		if s.info.UserID == req.UserID && !containsSession(replaced, s) {
			userCount++
			if !s.reserved && s.lastTouch.Load() < staleCutoff {
				staleUser = append(staleUser, s)
			}
		}
	}
	userLimit := m.cfg.MaxPerUser
	if req.MaxStreams > 0 && req.MaxStreams < userLimit {
		userLimit = req.MaxStreams
	}
	if userCount >= userLimit && len(staleUser) > 0 {
		// Evict oldest inactive session(s) for this same user (e.g. closed/reloaded tab or prior episode)
		// before rejecting with ErrTooManyUserSessions.
		sort.Slice(staleUser, func(i, j int) bool {
			return staleUser[i].lastTouch.Load() < staleUser[j].lastTouch.Load()
		})
		for _, cand := range staleUser {
			if userCount < userLimit {
				break
			}
			replaced = append(replaced, cand)
			userCount--
		}
	}
	if userCount >= userLimit {
		m.mu.Unlock()
		return nil, ErrTooManyUserSessions
	}
	if len(m.sessions)-len(replaced) >= m.cfg.MaxSessions {
		m.mu.Unlock()
		return nil, ErrTooManySessions
	}
	id, err := newSessionID()
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	s := &liveSession{
		absPath:  sessionKey,
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
		stderr:   &tailWriter{max: 8 << 10},
		onTouch:  req.OnTouch,
		reserved: true,
	}
	s.info = LiveSessionInfo{
		ID: id, Kind: kind, Mode: req.Decision.Mode, Reason: req.Decision.Reason,
		DurationS: req.Source.DurationSeconds, StartS: math.Max(0, req.StartS),
		UserID: req.UserID, Username: req.Username, Title: path.Base(filepath.ToSlash(req.RelPath)),
		CreatedAt: time.Now().UTC(),
	}
	s.lastTouch.Store(time.Now().UnixNano())
	s.reqSeg.Store(-1)
	m.sessions[id] = s
	m.mu.Unlock()
	for _, old := range replaced {
		m.stop(old)
	}
	return s, nil
}

func containsSession(list []*liveSession, s *liveSession) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (m *LiveTranscodeManager) forget(s *liveSession) {
	m.mu.Lock()
	if cur, ok := m.sessions[s.info.ID]; ok && cur == s {
		delete(m.sessions, s.info.ID)
	}
	m.mu.Unlock()
}

// prepare turns a decision into a worker assignment and fills the session's worker fields.
func (m *LiveTranscodeManager) prepare(ctx context.Context, s *liveSession, req *LiveStartRequest) (LiveArgs, error) {
	d := req.Decision
	if d.Mode == ModeDirectPlay {
		d.Mode = ModeDirectStream
		d.CopyVideo = true
		d.AudioCopy = d.AudioStream < 0 || d.SourceAudioCodec == "aac"
		d.HVC1Tag = d.SourceVideoCodec == "hevc" || d.SourceVideoCodec == "h265"
		d.Reason = "the video is copied without quality loss into a streaming format"
	}
	if d.Mode != ModeDirectStream && d.Mode != ModeTranscode {
		return LiveArgs{}, fmt.Errorf("%w: %s", ErrPlaybackUnavailable, d.Reason)
	}
	if !req.Policy.Enabled {
		return LiveArgs{}, media.ErrLiveTranscodeDisabled
	}
	req.Decision = d
	s.info.Mode = d.Mode
	s.info.Reason = d.Reason
	la := LiveArgs{InPath: req.AbsPath, InputURL: req.InputURL, InputName: req.InputName, Source: req.Source, Decision: d, Policy: req.Policy, StartS: req.StartS}
	if d.CopyVideo {
		s.info.WorkerName = "Stream copy"
		s.info.WorkerBackend = "copy"
		s.info.Codec = d.SourceVideoCodec
		return la, nil
	}
	w, release, err := m.balancer.AcquireAny(req.Policy, m.cfg.Inventory(ctx), d.VideoCodecs)
	if err != nil {
		return LiveArgs{}, err
	}
	if !s.setRelease(release) {
		return LiveArgs{}, ErrManagerClosed
	}
	la.Worker = w
	la.ToneMapFilter = d.ToneMap && m.cfg.ToneMap(ctx)
	s.info.WorkerName = w.Device.Name
	s.info.WorkerBackend = string(w.Selection().Family)
	s.info.DeviceID = w.Device.ID
	s.info.Codec = w.Codec
	s.info.Reason = d.Reason + " (" + w.Reason + ")"
	return la, nil
}

// copySeekMargin puts the seek a little past the keyframe, because ffmpeg looks up to 0.13 s earlier
// in videos with B-frames and would otherwise land on the keyframe before it.
const copySeekMargin = 0.2

// CopySeek returns where a copy of the first video stream that is asked to begin at the given time
// really begins, and the seek that makes ffmpeg begin there.
func CopySeek(ctx context.Context, absPath string, at float64) (start, seek float64) {
	if at <= 0 {
		return 0, 0
	}
	key, ok := copyStart(ctx, absPath, "v:0", at)
	switch {
	case !ok:
		return at, at
	case key == 0:
		return 0, 0
	}
	return key, key + copySeekMargin
}

// copyStart returns the time of the keyframe a copied video begins with when playback is asked to
// start at the given time.
func copyStart(ctx context.Context, absPath, videoStream string, at float64) (float64, bool) {
	demux, ok := media.DemuxerForExt(filepath.Ext(absPath))
	if !ok || checkCleanAbs(absPath) != nil {
		return 0, false
	}
	bin, err := exec.LookPath("ffprobe")
	if err != nil {
		return 0, false
	}
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// The leading "+" counts from the file's own first timestamp, which is not always 0.
	cmd := exec.CommandContext(pctx, bin, "-v", "error", "-protocol_whitelist", "file", "-f", demux,
		"-select_streams", videoStream, "-read_intervals", "+"+strconv.FormatFloat(at, 'f', 3, 64)+"%+#1",
		"-show_entries", "packet=pts_time,flags:format=start_time", "-of", "json", "file:"+absPath)
	procutil.Configure(cmd)
	raw, err := cmd.Output()
	if err != nil {
		return 0, false
	}
	var out struct {
		Packets []struct {
			PTS   string `json:"pts_time"`
			Flags string `json:"flags"`
		} `json:"packets"`
		Format struct {
			Start string `json:"start_time"`
		} `json:"format"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Packets) == 0 || !strings.Contains(out.Packets[0].Flags, "K") {
		return 0, false
	}
	pts, err := strconv.ParseFloat(out.Packets[0].PTS, 64)
	if err != nil {
		return 0, false
	}
	first, _ := strconv.ParseFloat(out.Format.Start, 64)
	key := math.Max(0, pts-first)
	return key, key < at+1
}

// StartHLS starts an HLS session and waits until its playlist and first segment exist.
// When a hardware GPU fails to launch, that GPU is cooled down and StartHLS retries once on the
// next healthy GPU or CPU fallback.
func (m *LiveTranscodeManager) StartHLS(ctx context.Context, req LiveStartRequest) (LiveSessionInfo, error) {
	info, failedGPU, err := m.startHLSOnce(ctx, req)
	if err == nil || failedGPU == "" || ctx.Err() != nil || errors.Is(err, ErrManagerClosed) {
		return info, err
	}
	m.balancer.MarkUnhealthy(failedGPU, gpuFailCooldown)
	slog.Warn("GPU live HLS transcode failed to start; cooling down GPU and retrying", "gpu", failedGPU, "err", err)
	retryInfo, _, retryErr := m.startHLSOnce(ctx, req)
	if retryErr != nil {
		return LiveSessionInfo{}, retryErr
	}
	return retryInfo, nil
}

func isHardwareGPUWorker(w media.AssignedWorker) bool {
	if w.IsCPU || w.Device.ID == "" || strings.EqualFold(w.Device.ID, "cpu") {
		return false
	}
	b := strings.ToLower(strings.TrimSpace(string(w.Device.Backend)))
	return b != "" && b != "cpu" && b != "software"
}

func (m *LiveTranscodeManager) startHLSOnce(ctx context.Context, req LiveStartRequest) (LiveSessionInfo, string, error) {
	bin, err := m.ffmpeg()
	if err != nil {
		return LiveSessionInfo{}, "", err
	}
	s, err := m.reserve("hls", req)
	if err != nil {
		return LiveSessionInfo{}, "", err
	}
	fail := func(gpuID string, e error) (LiveSessionInfo, string, error) {
		m.stop(s)
		return LiveSessionInfo{}, gpuID, e
	}
	la, err := m.prepare(ctx, s, &req)
	if err != nil {
		return fail("", err)
	}
	if la.Decision.CopyVideo && la.StartS > 0 && la.InputURL == "" {
		if key, ok := copyStart(ctx, la.InPath, strconv.Itoa(la.Decision.VideoStream), la.StartS); ok {
			s.info.StartS = key
			la.StartS = 0
			if key > 0 {
				la.StartS = key + copySeekMargin
			}
		}
	}
	gpuID := ""
	if isHardwareGPUWorker(la.Worker) {
		gpuID = la.Worker.Device.ID
	}
	dir := filepath.Join(m.cfg.BaseDir, "vibarr-hls-"+s.info.ID)
	if abs, aerr := filepath.Abs(dir); aerr == nil {
		dir = filepath.Clean(abs)
	}
	if err := s.makeDir(dir); err != nil {
		return fail("", err)
	}
	la.OutDir = dir
	args, err := BuildHLSArgs(la)
	if err != nil {
		return fail("", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, bin, args...)
	procutil.Configure(cmd)
	releaseParentTie := procutil.TieToParentLifetime(cmd)
	cmd.Stderr = s.stderr
	launchErr := s.launch(cmd, cancel)
	releaseParentTie()
	if launchErr != nil {
		if errors.Is(launchErr, ErrManagerClosed) {
			return fail("", launchErr)
		}
		return fail(gpuID, launchErr)
	}
	s.info.PlaylistURL = "/api/v1/player/hls/" + s.info.ID + "/index.m3u8"

	startTimeout := m.cfg.StartTimeout
	if la.InputURL != "" && startTimeout < 45*time.Second {
		startTimeout = 45 * time.Second
	}
	if la.Decision.ToneMap && la.Worker.IsCPU && startTimeout < 30*time.Second {
		startTimeout = 30 * time.Second
	}
	if err := m.waitReady(ctx, s, dir, startTimeout); err != nil {
		if tail := s.stderr.String(); tail != "" {
			slog.Warn("live playback session failed to start", "session", s.info.ID, "stderr", tail)
		}
		// Only blame the hardware GPU when ffmpeg actually failed; client cancellation,
		// intentional session replacement/shutdown, or a slow virtual upstream timing out before
		// first segment is not a broken GPU.
		blameGPU := gpuID
		sessionStopped := false
		select {
		case <-s.stopped:
			sessionStopped = true
		default:
		}
		if ctx.Err() != nil || sessionStopped || errors.Is(err, ErrManagerClosed) || (errors.Is(err, ErrStartTimeout) && la.InputURL != "") {
			blameGPU = ""
		}
		return fail(blameGPU, err)
	}
	s.lastTouch.Store(time.Now().UnixNano())
	startReaper, ok := m.markReady(s, true)
	if !ok {
		return fail("", ErrManagerClosed)
	}
	go m.monitor(s, cmd, dir, req.Policy.ThrottleBufferSec)
	if startReaper {
		go m.reaper()
	}
	slog.Info("live HLS session started",
		"session", s.info.ID, "user", req.Username, "file", s.info.Title,
		"mode", la.Decision.Mode, "codec", s.info.Codec,
		"video_stream", la.Decision.VideoStream, "audio_stream", la.Decision.AudioStream,
		"start_s", s.info.StartS, "worker", s.info.WorkerName, "virtual", la.InputURL != "")
	return s.snapshot(), "", nil
}

// markReady makes a prepared session visible to lookups, telemetry and the idle reaper. With
// background set it registers the session monitor, and the reaper when it is not running yet.
func (m *LiveTranscodeManager) markReady(s *liveSession, background bool) (startReaper, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.sessions[s.info.ID] != s {
		return false, false
	}
	s.reserved = false
	if background {
		m.wg.Add(1)
		if !m.reaperRunning {
			m.reaperRunning = true
			m.wg.Add(1)
			startReaper = true
		}
	}
	return startReaper, true
}

func (m *LiveTranscodeManager) waitReady(ctx context.Context, s *liveSession, dir string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = m.cfg.StartTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if hlsReady(dir) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return ErrStartTimeout
		case <-s.stopped:
			return ErrManagerClosed
		case <-s.done:
			if hlsReady(dir) {
				return nil
			}
			return ErrLiveProcessFailed
		case <-tick.C:
		}
	}
}

// hlsReady reports whether the playlist lists a segment that is on disk, plus the init segment
// for fMP4 playlists.
func hlsReady(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		return false
	}
	text := string(raw)
	if strings.Contains(text, "#EXT-X-MAP") {
		if fi, err := os.Stat(filepath.Join(dir, "init.mp4")); err != nil || fi.Size() == 0 {
			return false
		}
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := path.Base(filepath.ToSlash(line))
		if !ValidSegmentName(name) {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		return err == nil && fi.Size() > 0
	}
	return false
}

func (m *LiveTranscodeManager) lookup(sessionID string, userID int64) (*liveSession, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return nil, ErrSessionNotFound
	}
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if !ok || s.info.UserID != userID || s.info.Kind != "hls" || s.reserved {
		m.mu.Unlock()
		return nil, ErrSessionNotFound
	}
	m.mu.Unlock()
	return s, nil
}

// TouchSession refreshes the idle timestamp of an active HLS session (used by keepalive while paused).
func (m *LiveTranscodeManager) TouchSession(sessionID string, userID int64) bool {
	s, err := m.lookup(sessionID, userID)
	if err != nil {
		return false
	}
	s.touch(-1)
	return true
}

// ServeHLSPlaylist returns the session's playlist with every URI reduced to a bare file name.
func (m *LiveTranscodeManager) ServeHLSPlaylist(sessionID string, userID int64) ([]byte, error) {
	s, err := m.lookup(sessionID, userID)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(s.folder(), "index.m3u8"))
	if err != nil {
		return nil, ErrSessionNotFound
	}
	// If ffmpeg exited unexpectedly before writing #EXT-X-ENDLIST, surface an error immediately
	// so players trigger recovery instead of spinning forever on a frozen EVENT playlist.
	hasEndlist := bytes.Contains(raw, []byte("#EXT-X-ENDLIST"))
	if !hasEndlist {
		select {
		case <-s.done:
			if s.getExitErr() != nil {
				return nil, ErrLiveProcessFailed
			}
		default:
		}
	}
	s.touch(-1)
	// Progressive append-only reveal while the EVENT playlist is still growing:
	// before seg_00000 is requested, reveal at most 3 segments so Safari/AVPlayer's
	// "3 target durations from live edge" rule lands squarely on seg_00000 (0:00).
	maxSegs := 0
	if !hasEndlist {
		req := s.reqSeg.Load()
		want := int64(3)
		if req >= 0 {
			want = req + 12
		}
		for {
			prev := s.maxRevealed.Load()
			if want < prev {
				want = prev
			}
			if s.maxRevealed.CompareAndSwap(prev, want) {
				break
			}
		}
		maxSegs = int(want)
	}
	return sanitizePlaylist(raw, maxSegs), nil
}

func sanitizePlaylist(raw []byte, maxSegments int) []byte {
	var out bytes.Buffer
	var pending []string
	hasStartTag := bytes.Contains(raw, []byte("#EXT-X-START:"))
	wroteStartTag := hasStartTag
	hasEndlist := bytes.Contains(raw, []byte("#EXT-X-ENDLIST"))
	emittedSegs := 0
	flushPending := func() {
		for _, pl := range pending {
			out.WriteString(pl)
			out.WriteByte('\n')
		}
		pending = pending[:0]
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case strings.HasPrefix(line, "#EXT-X-PLAYLIST-TYPE:"):
			flushPending()
			out.WriteString(line)
			out.WriteByte('\n')
			if !wroteStartTag {
				// RFC 8216 §4.3.5.2: positive non-zero TIME-OFFSET ensures Safari/AVPlayer starts at 0:00.
				out.WriteString("#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n")
				wroteStartTag = true
			}
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			flushPending()
			out.WriteString(line)
			out.WriteByte('\n')
			if !wroteStartTag {
				out.WriteString("#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n")
				wroteStartTag = true
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			pending = append(pending, line)
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			flushPending()
			line = playlistMapURIRe.ReplaceAllStringFunc(line, func(m string) string {
				name := path.Base(filepath.ToSlash(strings.TrimSuffix(strings.TrimPrefix(m, `URI="`), `"`)))
				if !ValidSegmentName(name) {
					name = "init.mp4"
				}
				return `URI="` + name + `"`
			})
			out.WriteString(line)
			out.WriteByte('\n')
		case line != "" && !strings.HasPrefix(line, "#"):
			name := path.Base(filepath.ToSlash(line))
			if !ValidSegmentName(name) {
				pending = pending[:0]
				continue
			}
			if !hasEndlist && maxSegments > 0 && emittedSegs >= maxSegments {
				pending = pending[:0]
				continue
			}
			flushPending()
			out.WriteString(name)
			out.WriteByte('\n')
			emittedSegs++
		default:
			flushPending()
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	flushPending()
	return out.Bytes()
}

// ServeHLSSegment opens one segment of the user's session. The caller closes the file.
func (m *LiveTranscodeManager) ServeHLSSegment(sessionID string, userID int64, filename string) (*os.File, os.FileInfo, error) {
	if !ValidSegmentName(filename) {
		return nil, nil, ErrInvalidSegmentName
	}
	s, err := m.lookup(sessionID, userID)
	if err != nil {
		return nil, nil, err
	}
	seg := -1
	if strings.HasPrefix(filename, "seg_") {
		seg, _ = strconv.Atoi(filename[4:9])
	}
	full := filepath.Join(s.folder(), filename)
	if fi, err := os.Lstat(full); err != nil || !fi.Mode().IsRegular() {
		return nil, nil, ErrSessionNotFound
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, nil, ErrSessionNotFound
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrSessionNotFound
	}
	// Only advance reqSeg after the segment file actually exists so requesting a bogus future
	// segment (e.g. seg_99999.m4s) cannot defeat backpressure throttling or segment pruning.
	s.touch(seg)
	return f, fi, nil
}

// SegmentContentType returns the MIME type for a valid segment name.
func SegmentContentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".ts"):
		return "video/mp2t"
	case strings.HasSuffix(name, ".m4s"):
		return "video/iso.segment"
	default:
		return "video/mp4"
	}
}

// StopSession stops a session owned by userID.
func (m *LiveTranscodeManager) StopSession(sessionID string, userID int64) error {
	s, err := m.lookupAny(sessionID)
	if err != nil || s.info.UserID != userID {
		return ErrSessionNotFound
	}
	m.stop(s)
	return nil
}

// StopSessionAsOwner stops any session.
func (m *LiveTranscodeManager) StopSessionAsOwner(sessionID string) error {
	s, err := m.lookupAny(sessionID)
	if err != nil {
		return err
	}
	m.stop(s)
	return nil
}

// StopUserSessions stops every active or reserved playback session belonging to userID.
func (m *LiveTranscodeManager) StopUserSessions(userID int64) int {
	if m == nil || userID <= 0 {
		return 0
	}
	var doomed []*liveSession
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.info.UserID == userID {
			doomed = append(doomed, s)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range doomed {
		wg.Add(1)
		go func(ls *liveSession) {
			defer wg.Done()
			m.stop(ls)
		}(s)
	}
	wg.Wait()
	return len(doomed)
}

func (m *LiveTranscodeManager) lookupAny(sessionID string) (*liveSession, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return nil, ErrSessionNotFound
	}
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return nil, ErrSessionNotFound
	}
	return s, nil
}

// ListActiveSessions returns every running session, oldest first.
func (m *LiveTranscodeManager) ListActiveSessions() []LiveSessionInfo {
	m.mu.Lock()
	out := make([]LiveSessionInfo, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s.reserved {
			continue
		}
		out = append(out, s.snapshot())
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// stop ends a session's ffmpeg process group, frees its worker and removes its folder.
func (m *LiveTranscodeManager) stop(s *liveSession) {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.halted = true
		cmd, cancel, release, dir, manualWait := s.cmd, s.cancel, s.release, s.dir, s.manualWait
		s.mu.Unlock()
		close(s.stopped)
		if cmd != nil && s.throttled.Load() {
			resumeProcessGroup(cmd)
		}
		if cancel != nil {
			cancel()
		}
		if manualWait {
			// The stream loop can be stuck writing to a client that stopped reading.
			go func() { _ = s.finishManualWait(cmd) }()
		}
		exited := true
		if cmd != nil {
			select {
			case <-s.done:
			case <-time.After(15 * time.Second):
				exited = false
				slog.Warn("live playback process did not exit in time; deferring worker slot release until exit", "session", s.info.ID)
			}
		}
		cleanup := func() {
			if release != nil {
				release()
			}
			if dir != "" {
				if err := os.RemoveAll(dir); err != nil {
					slog.Warn("could not remove a playback session folder", "session", s.info.ID, "err", err)
				}
			}
		}
		if exited {
			cleanup()
		} else {
			go func() {
				<-s.done
				cleanup()
			}()
		}
		m.forget(s)
	})
}

func (m *LiveTranscodeManager) reaper() {
	defer m.wg.Done()
	t := time.NewTicker(m.cfg.ReapInterval)
	defer t.Stop()
	swept := time.Now()
	for {
		select {
		case <-m.stopReaper:
			return
		case <-t.C:
			m.ReapIdle()
			if time.Since(swept) >= staleHLSAge {
				swept = time.Now()
				cleanStaleHLSDirs(m.cfg.BaseDir, staleHLSAge)
			}
		}
	}
}

// ReapIdle stops HLS sessions that no client has touched within the idle timeout and returns how many it stopped.
func (m *LiveTranscodeManager) ReapIdle() int {
	cutoff := time.Now().Add(-m.cfg.IdleTimeout).UnixNano()
	var idle []*liveSession
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.info.Kind == "hls" && !s.reserved && s.lastTouch.Load() < cutoff {
			idle = append(idle, s)
		}
	}
	m.mu.Unlock()
	for _, s := range idle {
		m.stop(s)
	}
	return len(idle)
}

// monitor pauses ffmpeg while it is far ahead of the viewer and removes very old on-disk
// segments to cap temp space without mutating the append-only EVENT playlist.
func (m *LiveTranscodeManager) monitor(s *liveSession, cmd *exec.Cmd, dir string, bufferSec int) {
	defer m.wg.Done()
	if bufferSec < 30 {
		bufferSec = 30
	}
	ahead := bufferSec / hlsSegmentSec
	// Stream-copy muxes much faster than real time; cap its read-ahead to ~64s (16 segments)
	// so it doesn't flood temp storage or Usenet bandwidth immediately at playback start.
	if s.info.WorkerBackend == "copy" && ahead > 16 {
		ahead = 16
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	loggedDone := false
	for {
		select {
		case <-s.stopped:
			return
		case <-t.C:
		}
		produced := countPlaylistSegments(filepath.Join(dir, "index.m3u8")) - 1
		req := int(s.reqSeg.Load())
		if req < 0 {
			req = 0
		}
		select {
		case <-s.done:
			if s.throttled.Swap(false) {
				resumeProcessGroup(cmd)
			}
			if !loggedDone {
				loggedDone = true
				s.freeWorker()
				tail := s.stderr.String()
				if exitErr := s.getExitErr(); exitErr != nil || tail != "" {
					slog.Warn("live HLS ffmpeg exited with errors",
						"session", s.info.ID, "file", s.info.Title, "segments", produced+1, "err", exitErr, "stderr", tail)
				} else {
					slog.Info("live HLS ffmpeg finished",
						"session", s.info.ID, "file", s.info.Title, "segments", produced+1)
				}
			}
		default:
			if !s.throttled.Load() && produced-req > ahead {
				if suspendProcessGroup(cmd) {
					s.throttled.Store(true)
				}
			} else if s.throttled.Load() && produced-req <= ahead/2 {
				resumeProcessGroup(cmd)
				s.throttled.Store(false)
			}
		}
		for next := int(s.pruned.Load()); next < req-keepBehindSegs; next++ {
			for _, ext := range []string{".ts", ".m4s"} {
				_ = os.Remove(filepath.Join(dir, fmt.Sprintf("seg_%05d%s", next, ext)))
			}
			s.pruned.Store(int32(next + 1))
		}
	}
}

func countPlaylistSegments(p string) int {
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "#EXTINF") {
			n++
		}
	}
	return n
}

// StreamFMP4 writes a progressive fragmented MP4 to w until the source ends or ctx is cancelled.
// Nothing is written when ffmpeg fails before producing output, so a failing GPU can cool down and
// fail over once to another GPU or CPU before reporting an error.
func (m *LiveTranscodeManager) StreamFMP4(ctx context.Context, w io.Writer, req LiveStartRequest) error {
	failedGPU, err := m.streamFMP4Once(ctx, w, req)
	if err == nil || failedGPU == "" || ctx.Err() != nil || errors.Is(err, ErrManagerClosed) {
		return err
	}
	m.balancer.MarkUnhealthy(failedGPU, gpuFailCooldown)
	slog.Warn("GPU live fMP4 transcode failed to start; cooling down GPU and retrying", "gpu", failedGPU, "err", err)
	_, retryErr := m.streamFMP4Once(ctx, w, req)
	return retryErr
}

func (m *LiveTranscodeManager) streamFMP4Once(ctx context.Context, w io.Writer, req LiveStartRequest) (string, error) {
	bin, err := m.ffmpeg()
	if err != nil {
		return "", err
	}
	s, err := m.reserve("fmp4", req)
	if err != nil {
		return "", err
	}
	defer m.stop(s)
	la, err := m.prepare(ctx, s, &req)
	if err != nil {
		return "", err
	}
	gpuID := ""
	if isHardwareGPUWorker(la.Worker) {
		gpuID = la.Worker.Device.ID
	}
	args, err := BuildFMP4Args(la)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(runCtx, bin, args...)
	procutil.Configure(cmd)
	defer procutil.TieToParentLifetime(cmd)()
	cmd.Stderr = s.stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return gpuID, ErrLiveProcessFailed
	}
	if err := s.launchManualWait(cmd, cancel); err != nil {
		_ = stdout.Close()
		if errors.Is(err, ErrManagerClosed) {
			return "", err
		}
		return gpuID, err
	}
	lastTouchNano := time.Now().UnixNano()
	s.lastTouch.Store(lastTouchNano)
	if _, ok := m.markReady(s, false); !ok {
		cancel()
		_ = s.finishManualWait(cmd)
		return "", ErrManagerClosed
	}

	startedAt := time.Now()
	slog.Info("live fMP4 stream started",
		"session", s.info.ID, "user", req.Username, "file", s.info.Title,
		"mode", la.Decision.Mode, "codec", s.info.Codec,
		"video_stream", la.Decision.VideoStream, "audio_stream", la.Decision.AudioStream,
		"start_s", la.StartS, "worker", s.info.WorkerName, "virtual", la.InputURL != "")

	buf := make([]byte, 256<<10)
	wrote := false
	var totalBytes int64
	flusher, _ := w.(interface{ Flush() })
	const fmp4TouchInterval = int64(2 * time.Second)
	for {
		n, rerr := stdout.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				cancel()
				_ = s.finishManualWait(cmd)
				slog.Info("live fMP4 stream client closed",
					"session", s.info.ID, "file", s.info.Title,
					"bytes_mb", totalBytes>>20, "elapsed_s", int(time.Since(startedAt).Seconds()), "write_err", werr)
				return "", nil
			}
			wrote = true
			totalBytes += int64(n)
			if now := time.Now().UnixNano(); now-lastTouchNano >= fmp4TouchInterval {
				s.lastTouch.Store(now)
				lastTouchNano = now
				if s.onTouch != nil {
					s.onTouch()
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			waitErr := s.finishManualWait(cmd)
			tail := s.stderr.String()
			elapsedS := int(time.Since(startedAt).Seconds())
			if !wrote && ctx.Err() == nil {
				sessionStopped := false
				select {
				case <-s.stopped:
					sessionStopped = true
				default:
				}
				if sessionStopped {
					return "", ErrManagerClosed
				}
				if tail != "" {
					slog.Warn("live fMP4 stream failed before first byte",
						"session", s.info.ID, "file", s.info.Title, "err", waitErr, "stderr", tail)
				}
				return gpuID, ErrLiveProcessFailed
			}
			if waitErr != nil && ctx.Err() == nil {
				slog.Warn("live fMP4 stream exited with error",
					"session", s.info.ID, "file", s.info.Title,
					"bytes_mb", totalBytes>>20, "elapsed_s", elapsedS, "err", waitErr, "stderr", tail)
				return "", ErrLiveProcessFailed
			}
			slog.Info("live fMP4 stream finished",
				"session", s.info.ID, "file", s.info.Title,
				"bytes_mb", totalBytes>>20, "elapsed_s", elapsedS, "client_canceled", ctx.Err() != nil)
			return "", nil
		}
	}
}

// Shutdown stops every session, kills their ffmpeg processes and removes their folders.
func (m *LiveTranscodeManager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	all := make([]*liveSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		all = append(all, s)
	}
	m.mu.Unlock()
	close(m.stopReaper)
	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func(s *liveSession) {
			defer wg.Done()
			m.stop(s)
		}(s)
	}
	wg.Wait()
	m.wg.Wait()
}

const (
	hlsOwnerFile = "owner"
	staleHLSAge  = 30 * time.Minute
)

// hlsOwner names this process inside its session folders: process id, start time and, on Linux,
// the process namespace, because ids from another container mean nothing here.
var hlsOwner = func() string {
	ns, _ := os.Readlink("/proc/self/ns/pid")
	return fmt.Sprintf("%d %d %s", os.Getpid(), time.Now().UnixNano(), ns)
}()

func readHLSOwner(dir string) string {
	p := filepath.Join(dir, hlsOwnerFile)
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() > 256 {
		return ""
	}
	raw, _ := os.ReadFile(p)
	return string(raw)
}

// hlsOwnerGone reports whether the server that wrote owner is known to have ended.
func hlsOwnerGone(owner string) bool {
	theirs, ours := strings.Split(owner, " "), strings.Split(hlsOwner, " ")
	if len(theirs) != 3 || theirs[2] != ours[2] {
		return false
	}
	pid, err := strconv.Atoi(theirs[0])
	if err != nil || pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return theirs[1] != ours[1]
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return !errors.Is(err, os.ErrPermission)
	}
	defer func() { _ = p.Release() }()
	if runtime.GOOS == "windows" {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

// cleanStaleHLSDirs removes session folders a previous run left behind: at once when the server that
// made them has ended, otherwise by age. An ffmpeg still writing into a removed folder ends itself.
func cleanStaleHLSDirs(base string, olderThan time.Duration) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-olderThan)
	for _, e := range entries {
		if !e.IsDir() || !hlsDirRe.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(base, e.Name())
		owner := readHLSOwner(dir)
		if owner == hlsOwner {
			continue
		}
		fi, err := e.Info()
		if err != nil || (fi.ModTime().After(cutoff) && !hlsOwnerGone(owner)) {
			continue
		}
		// A running ffmpeg can add a file while the folder is being emptied.
		for try := 0; try < 5 && os.RemoveAll(dir) != nil; try++ {
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailWriter) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
