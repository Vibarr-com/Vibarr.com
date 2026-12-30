package iptv

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

const (
	maxHLSPlaylistBytes = 4 << 20
	segTokenTTL         = 12 * time.Hour
)

func defaultFFmpegPath() string {
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return ""
	}
	return p
}

func newSegmentAEAD() cipher.AEAD {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(fmt.Sprintf("iptv: crypto/rand failed: %v", err))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead
}

type openedSegment struct {
	upstream        string
	sourceChannelID int64
	publicOrigin    bool
}

func targetKindCode(logical bool) string {
	if logical {
		return "L"
	}
	return "C"
}

// sealSegment encrypts an upstream URL bound to a raw channel so HLS clients never see (or choose) upstream URLs.
func (s *Service) sealSegment(channelID int64, upstream string) string {
	return s.sealSegmentForTarget(StreamTarget{ID: channelID, SourceChannelID: channelID}, upstream)
}

func (s *Service) sealSegmentForTarget(t StreamTarget, upstream string) string {
	nonce := make([]byte, s.segAEAD.NonceSize())
	_, _ = rand.Read(nonce)
	exp := s.now().Add(segTokenTTL).Unix()
	srcID := t.SourceChannelID
	if srcID <= 0 {
		srcID = t.ID
	}
	pub := "0"
	if t.PublicOrigin {
		pub = "1"
	}
	plain := targetKindCode(t.Logical) + "\n" +
		strconv.FormatInt(t.ID, 10) + "\n" +
		strconv.FormatInt(srcID, 10) + "\n" +
		pub + "\n" +
		strconv.FormatInt(exp, 10) + "\n" +
		upstream
	out := s.segAEAD.Seal(nonce, nonce, []byte(plain), nil)
	return base64.RawURLEncoding.EncodeToString(out)
}

func (s *Service) openSegmentForTarget(t StreamTarget, token string) (openedSegment, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	ns := s.segAEAD.NonceSize()
	if err != nil || len(raw) < ns+s.segAEAD.Overhead() {
		return openedSegment{}, errors.New("invalid segment token")
	}
	plain, err := s.segAEAD.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return openedSegment{}, errors.New("invalid segment token")
	}
	parts := strings.SplitN(string(plain), "\n", 6)
	if len(parts) != 6 || parts[0] != targetKindCode(t.Logical) || parts[1] != strconv.FormatInt(t.ID, 10) {
		return openedSegment{}, errors.New("segment token does not belong to this channel")
	}
	srcID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || srcID <= 0 {
		return openedSegment{}, errors.New("invalid segment token")
	}
	pub := parts[3] == "1"
	exp, _ := strconv.ParseInt(parts[4], 10, 64)
	if s.now().Unix() > exp {
		return openedSegment{}, errors.New("segment token expired")
	}
	if _, err := ValidateURL(parts[5]); err != nil {
		return openedSegment{}, err
	}
	return openedSegment{
		upstream:        parts[5],
		sourceChannelID: srcID,
		publicOrigin:    pub,
	}, nil
}

func streamError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": msg})
}

func urlExt(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(path.Ext(u.Path))
}

var directExts = map[string]bool{".mp4": true, ".m4v": true, ".webm": true, ".mov": true, ".mp3": true, ".aac": true, ".m4a": true}

// isPublicStreamURL reports whether rawURL targets a non-private host, where external tools like
// ffmpeg must never open network sockets directly because playlist entries or redirects could
// reach local addresses.
func isPublicStreamURL(ctx context.Context, rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	return !hostIsAllPrivate(ctx, u.Hostname())
}

// ServeStream streams a channel the caller is already authorized for.
//   - ?seg=<token>: proxy an HLS sub-playlist/segment referenced by a rewritten playlist
//   - ?remux=1: force ffmpeg remux to fragmented MP4 (503 if ffmpeg is missing; public HLS falls back to guarded proxy)
//   - ?remux=0: never remux; plain proxy
//   - default: HLS playlists are rewritten and proxied, MP4/WebM are proxied with Range support,
//     MPEG-TS and other live formats are remuxed when ffmpeg is available, else proxied as-is.
func (s *Service) ServeStream(w http.ResponseWriter, r *http.Request, t StreamTarget) {
	if tok := r.URL.Query().Get("seg"); tok != "" {
		seg, err := s.openSegmentForTarget(t, tok)
		if err != nil {
			streamError(w, http.StatusForbidden, err.Error())
			return
		}
		// Keep segment guard pinned to the exact source channel that issued the playlist
		// so a failover source coming off cooldown can never widen a public stream's access.
		if t.Logical && seg.sourceChannelID > 0 && seg.sourceChannelID != t.SourceChannelID {
			lc, lerr := s.GetLogicalChannel(r.Context(), t.ID)
			if lerr != nil || !lc.Enabled {
				streamError(w, http.StatusForbidden, "logical channel is no longer available")
				return
			}
			attached := false
			for _, src := range lc.Sources {
				if src.ChannelID == seg.sourceChannelID {
					attached = true
					break
				}
			}
			if !attached {
				streamError(w, http.StatusForbidden, "stream source is no longer attached to channel")
				return
			}
			srcTarget, gerr := s.GetChannelForStream(r.Context(), seg.sourceChannelID, false)
			if gerr != nil {
				streamError(w, http.StatusForbidden, "stream source is no longer available")
				return
			}
			t.URL = srcTarget.URL
			t.SourceChannelID = srcTarget.ID
			t.PublicOrigin = srcTarget.PublicOrigin || seg.publicOrigin
		} else {
			t.PublicOrigin = t.PublicOrigin || seg.publicOrigin
		}
		s.proxy(w, r, t, seg.upstream)
		return
	}
	if _, err := ValidateURL(t.URL); err != nil {
		streamError(w, http.StatusBadGateway, "channel has an invalid stream url")
		return
	}
	ext := urlExt(t.URL)
	isHLS := ext == ".m3u8" || ext == ".m3u"
	if isHLS && (t.PublicOrigin || isPublicStreamURL(r.Context(), t.URL)) {
		s.proxy(w, r, t, t.URL)
		return
	}
	mode := r.URL.Query().Get("remux")
	switch {
	case mode == "1" || mode == "true":
		ff := s.FFmpegPath()
		if ff == "" {
			streamError(w, http.StatusServiceUnavailable, "ffmpeg is not available on this server for remuxing")
			return
		}
		s.remux(w, r, ff, t)
	case mode != "0" && mode != "false" && !isHLS && !directExts[ext]:
		if ff := s.FFmpegPath(); ff != "" {
			s.remux(w, r, ff, t)
			return
		}
		s.proxy(w, r, t, t.URL)
	default:
		s.proxy(w, r, t, t.URL)
	}
}

func clientUA(r *http.Request) string {
	if ua := strings.TrimSpace(r.UserAgent()); ua != "" && len(ua) < 512 {
		return ua
	}
	return userAgent
}

// proxy fetches the upstream and relays it. HLS playlists are rewritten so every URI points back here.
func (s *Service) proxy(w http.ResponseWriter, r *http.Request, t StreamTarget, upstream string) {
	channelID := t.ID
	ctx, cancel := context.WithCancel(withStreamGuardForTarget(r.Context(), t.URL, t.PublicOrigin))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil)
	if err != nil {
		streamError(w, http.StatusBadGateway, "invalid upstream url")
		return
	}
	if err := checkStreamTarget(ctx, req.URL); err != nil {
		slog.Warn("iptv stream target refused", "channel_id", channelID, "reason", err.Error())
		streamError(w, http.StatusBadGateway, "upstream stream is unreachable")
		return
	}
	req.Header.Set("User-Agent", clientUA(r))
	if rg := r.Header.Get("Range"); rg != "" {
		req.Header.Set("Range", rg)
	}
	resp, err := s.streamClient.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return // client went away
		}
		slog.Warn("iptv stream upstream error", "channel_id", channelID, "err", redactToolOutput(redactErr(upstream, err), t.URL))
		streamError(w, http.StatusBadGateway, "upstream stream is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		streamError(w, http.StatusBadGateway, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode))
		return
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	ext := urlExt(resp.Request.URL.String())
	upstreamBody := newStallReader(resp.Body, s.stallLimit(), cancel)
	defer upstreamBody.stop()
	stalled := func() bool { return ctx.Err() != nil && r.Context().Err() == nil }
	bodyReader := io.Reader(upstreamBody)
	isHLSPlaylist := ext == ".m3u8" || ext == ".m3u" || strings.Contains(ct, "mpegurl")
	if !isHLSPlaylist && (ct == "" || strings.Contains(ct, "text/plain") || strings.Contains(ct, "octet-stream")) {
		// Extensionless IPTV endpoints (Xtream/Pluto/Dispatcharr) often serve HLS playlists as text/plain;
		// sniff the leading bytes for #EXTM3U so relative/upstream URIs are still rewritten safely.
		br := bufio.NewReaderSize(upstreamBody, 4096)
		if peek, _ := br.Peek(64); len(peek) > 0 {
			trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))
			if bytes.HasPrefix(bytes.ToUpper(trimmed), []byte("#EXTM3U")) {
				isHLSPlaylist = true
			}
		}
		bodyReader = br
	}
	// A byte range may start anywhere in a binary file, including inside embedded ASCII atoms, so
	// generic responses skip body sniffing on 206 — unless the upstream explicitly declares a
	// non-media text/API Content-Type (JSON/HTML/XML/JS), which is always checked.
	if !isHLSPlaylist && !relayableType(ct) && (resp.StatusCode != http.StatusPartialContent || nonMediaTextType(ct)) {
		br, ok := bodyReader.(*bufio.Reader)
		if !ok {
			br = bufio.NewReaderSize(upstreamBody, 4096)
			bodyReader = br
		}
		if head, _ := br.Peek(512); looksLikeText(head) {
			streamError(w, http.StatusBadGateway, "upstream did not return a stream")
			return
		}
	}
	if stalled() {
		slog.Warn("iptv stream upstream went silent", "channel_id", channelID)
		streamError(w, http.StatusBadGateway, "upstream stream is unreachable")
		return
	}
	if isHLSPlaylist {
		body, err := io.ReadAll(newCapReader(bodyReader, maxHLSPlaylistBytes))
		if err != nil {
			streamError(w, http.StatusBadGateway, "upstream playlist is too large or unreadable")
			return
		}
		out := s.rewriteHLSForTarget(body, resp.Request.URL, t, r)
		if out == nil {
			streamError(w, http.StatusBadGateway, "upstream playlist is too large")
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Content-Length", strconv.Itoa(len(out)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return
	}

	h := w.Header()
	switch {
	case relayableType(ct):
		h.Set("Content-Type", resp.Header.Get("Content-Type"))
	case ext == ".ts" || ct == "":
		h.Set("Content-Type", "video/mp2t")
	default:
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("Content-Security-Policy", "sandbox")
	for _, k := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	status := http.StatusOK
	if resp.StatusCode == http.StatusPartialContent {
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	copyFlush(w, bodyReader)
	if stalled() {
		slog.Warn("iptv stream upstream went silent", "channel_id", channelID)
	}
}

// streamStallTimeout is how long a relayed stream may deliver nothing before it is ended, so the
// player can retry or move on and the provider connection is freed.
const streamStallTimeout = 20 * time.Second

func (s *Service) stallLimit() time.Duration {
	if s.streamStall > 0 {
		return s.streamStall
	}
	return streamStallTimeout
}

// stallReader calls onStall when one read from the upstream waits longer than limit. Time the viewer
// spends not reading (a paused player) is not counted.
type stallReader struct {
	r     io.Reader
	limit time.Duration
	timer *time.Timer
}

func newStallReader(r io.Reader, limit time.Duration, onStall func()) *stallReader {
	t := time.AfterFunc(limit, onStall)
	t.Stop()
	return &stallReader{r: r, limit: limit, timer: t}
}

func (s *stallReader) Read(p []byte) (int, error) {
	s.timer.Reset(s.limit)
	n, err := s.r.Read(p)
	s.timer.Stop()
	return n, err
}

func (s *stallReader) stop() { s.timer.Stop() }

// copyFlush relays data and flushes so live streams reach the player promptly. Stops on client disconnect.
func copyFlush(w http.ResponseWriter, src io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 64*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

// rewriteHLS points every URI in a playlist at this endpoint with an encrypted, channel-bound token.
func (s *Service) rewriteHLS(body []byte, base *url.URL, channelID int64) []byte {
	return s.rewriteHLSForChannel(body, base, channelID, "")
}

func (s *Service) rewriteHLSForChannel(body []byte, base *url.URL, channelID int64, channelURL string) []byte {
	return s.rewriteHLSForRequest(body, base, channelID, channelURL, nil)
}

func (s *Service) rewriteHLSForRequest(body []byte, base *url.URL, channelID int64, channelURL string, r *http.Request) []byte {
	return s.rewriteHLSForTarget(body, base, StreamTarget{ID: channelID, SourceChannelID: channelID, URL: channelURL}, r)
}

func (s *Service) rewriteHLSForTarget(body []byte, base *url.URL, t StreamTarget, r *http.Request) []byte {
	baseSeg := strconv.FormatInt(t.ID, 10)
	if t.Logical && r != nil && strings.HasSuffix(r.URL.Path, "/stream") {
		baseSeg = "stream"
	}
	tokSuffix := ""
	if r != nil {
		if tok := strings.TrimSpace(r.URL.Query().Get("token")); tok != "" {
			tokSuffix = "&token=" + url.QueryEscape(tok)
		}
	}
	return s.rewriteHLSWithMapperForTarget(body, base, t, func(target *url.URL, sealed string) string {
		return baseSeg + "?seg=" + sealed + tokSuffix
	})
}

var relaySafeExts = map[string]bool{
	".ts": true, ".m3u8": true, ".m3u": true, ".m4s": true,
	".mp4": true, ".aac": true, ".vtt": true, ".key": true,
}

func (s *Service) rewriteHLSWithMapper(body []byte, base *url.URL, channelID int64, channelURL string, mapURL func(target *url.URL, sealed string) string) []byte {
	return s.rewriteHLSWithMapperForTarget(body, base, StreamTarget{ID: channelID, SourceChannelID: channelID, URL: channelURL}, mapURL)
}

const maxRewrittenHLSPlaylistBytes = 16 << 20

func (s *Service) rewriteHLSWithMapperForTarget(body []byte, base *url.URL, t StreamTarget, mapURL func(target *url.URL, sealed string) string) []byte {
	var out bytes.Buffer
	// Players also end a line at a lone carriage return or NUL, so an address behind one is its own line.
	body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
	body = bytes.ReplaceAll(body, []byte("\r"), []byte("\n"))
	body = bytes.ReplaceAll(body, []byte{0}, []byte("\n"))
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), maxHLSPlaylistBytes)
	secrets := urlSecrets(base.String())
	if t.URL != "" && t.URL != base.String() {
		secrets = append(secrets, urlSecrets(t.URL)...)
	}
	mapped := 0 // bytes of the addresses made so far, counted at once: one tag may hold thousands
	proxied := func(ref string) (string, bool) {
		if mapped > maxRewrittenHLSPlaylistBytes {
			return "", false
		}
		ref = strings.TrimSpace(ref)
		u, err := base.Parse(ref)
		if err != nil || checkScheme(u) != nil {
			return "", false
		}
		p := mapURL(u, s.sealSegmentForTarget(t, u.String()))
		mapped += len(p)
		return p, true
	}
	// Lines seen since the last URI line that started with a URI-bound tag (#EXTINF, #EXT-X-BYTERANGE,
	// #EXT-X-STREAM-INF). They are held until the URI arrives so a dropped URI also drops its tags.
	var pending []string
	hasBound := false
	flush := func(dropBound bool) {
		for _, l := range pending {
			if dropBound && isURIBoundTag(l) {
				continue
			}
			out.WriteString(l)
			out.WriteByte('\n')
		}
		pending = pending[:0]
		hasBound = false
	}
	for sc.Scan() {
		if mapped > maxRewrittenHLSPlaylistBytes {
			return nil
		}
		trimmed := strings.TrimSpace(sc.Text())
		switch {
		case trimmed == "":
			if hasBound {
				pending = append(pending, "")
				continue
			}
		case strings.HasPrefix(trimmed, "#"):
			rewritten, keep := rewriteURIAttrs(trimmed, proxied)
			if keep {
				rewritten, keep = scrubTagLine(rewritten, base.Hostname(), secrets)
			}
			if !keep {
				continue
			}
			if hasBound || isURIBoundTag(trimmed) {
				pending = append(pending, rewritten)
				hasBound = true
				continue
			}
			out.WriteString(rewritten)
		default:
			p, ok := proxied(trimmed)
			// Unsupported scheme: drop the entry (and its #EXTINF / #EXT-X-BYTERANGE / #EXT-X-STREAM-INF)
			// rather than hand the client an upstream reference or leave a dangling tag.
			flush(!ok)
			if !ok {
				continue
			}
			out.WriteString(p)
		}
		out.WriteByte('\n')
		if out.Len() > maxRewrittenHLSPlaylistBytes {
			return nil
		}
	}
	flush(false)
	if max(mapped, out.Len()) > maxRewrittenHLSPlaylistBytes {
		return nil
	}
	if out.Len() == 0 {
		return []byte{}
	}
	return out.Bytes()
}

// isURIBoundTag reports whether an HLS tag describes the URI line that follows it.
func isURIBoundTag(line string) bool {
	t := strings.ToUpper(strings.TrimSpace(line))
	for _, p := range []string{"#EXTINF:", "#EXT-X-BYTERANGE:", "#EXT-X-STREAM-INF:"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// uriAttrPattern finds tags that may hold an attribute named URI (or ending in it, like SERVER-URI).
var uriAttrPattern = regexp.MustCompile(`(?i)URI[^,="]*=`)

// rewriteURIAttrs maps every URI attribute of a tag and writes the attribute list back in one strict
// form, because players disagree on unquoted, unterminated and escaped values. It reports false for a
// tag to drop: one that cannot be read safely, or whose URI must not be relayed.
func rewriteURIAttrs(line string, proxied func(string) (string, bool)) (string, bool) {
	if !uriAttrPattern.MatchString(line) || strings.HasPrefix(strings.ToUpper(line), "#EXTINF:") {
		return line, true
	}
	tag, rest, ok := strings.Cut(line, ":")
	if !ok {
		return "", false
	}
	var attrs []string
	for {
		rest = strings.TrimLeft(rest, " \t\v\f,")
		if rest == "" {
			return tag + ":" + strings.Join(attrs, ","), true
		}
		i := strings.IndexAny(rest, "=,")
		if i < 0 || rest[i] == ',' {
			return "", false
		}
		name := strings.TrimSpace(rest[:i])
		rest = strings.TrimSpace(rest[i+1:])
		var val string
		quoted := strings.HasPrefix(rest, `"`)
		if quoted {
			if val, rest, ok = strings.Cut(rest[1:], `"`); !ok {
				return "", false
			}
			rest = strings.TrimSpace(rest)
			if rest != "" && rest[0] != ',' {
				return "", false
			}
		} else {
			val, rest, _ = strings.Cut(rest, ",")
			val = strings.TrimSpace(val)
			if strings.Contains(val, `"`) {
				return "", false
			}
		}
		if strings.HasSuffix(strings.ToUpper(name), "URI") {
			quoted = true
			val = strings.TrimSpace(val)
			if p, ok := proxied(val); ok {
				val = p
			} else if low := strings.ToLower(val); !strings.HasPrefix(low, "skd:") && !strings.HasPrefix(low, "data:") {
				return "", false // DRM key ids and inline data carry no upstream address
			}
		}
		if quoted || strings.ContainsAny(val, " \t\v\f") {
			val = `"` + strings.ReplaceAll(val, `\`, "") + `"`
		}
		attrs = append(attrs, name+"="+val)
	}
}

// scrubTagLine keeps a rewritten tag line from revealing the upstream: plain comments (which players
// ignore) and anything that still names the upstream host, carries an absolute URL, or repeats a
// provider credential are dropped, except #EXTINF, which keeps its duration and loses its title.
func scrubTagLine(line, upstreamHost string, secrets []string) (string, bool) {
	low := strings.ToLower(line)
	if !strings.HasPrefix(strings.TrimSpace(low), "#ext") {
		return "", false
	}
	leaks := strings.Contains(strings.ReplaceAll(low, "skd://", ""), "://") ||
		(upstreamHost != "" && strings.Contains(low, strings.ToLower(upstreamHost)))
	if !leaks {
		for _, secret := range secrets {
			if strings.Contains(line, secret) || strings.Contains(low, strings.ToLower(secret)) {
				leaks = true
				break
			}
		}
	}
	if !leaks {
		return line, true
	}
	if strings.HasPrefix(strings.TrimSpace(low), "#extinf:") {
		if i := strings.IndexByte(line, ','); i >= 0 {
			return line[:i+1], true
		}
	}
	return "", false
}

// remux fetches the upstream through Go's guarded HTTP client so ffmpeg never opens external
// sockets, follows untrusted redirects, or sees provider credentials in its command line.
func (s *Service) remux(w http.ResponseWriter, r *http.Request, ff string, t StreamTarget) {
	if err := checkStreamHostAllowed(r.Context(), t.URL); err != nil {
		slog.Warn("iptv remux blocked target host", "url", RedactURL(t.URL), "err", err)
		streamError(w, http.StatusBadGateway, "upstream stream host is blocked by security policy")
		return
	}
	ctx, cancel := context.WithCancel(withStreamGuardForTarget(r.Context(), t.URL, t.PublicOrigin))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
	if err != nil {
		streamError(w, http.StatusBadGateway, "invalid upstream url")
		return
	}
	if err := checkStreamTarget(ctx, req.URL); err != nil {
		slog.Warn("iptv remux target refused", "channel_id", t.ID, "reason", err.Error())
		streamError(w, http.StatusBadGateway, "upstream stream is unreachable")
		return
	}
	req.Header.Set("User-Agent", clientUA(r))
	resp, err := s.streamClient.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		slog.Warn("iptv remux upstream error", "channel_id", t.ID, "err", redactToolOutput(redactErr(t.URL, err), t.URL))
		streamError(w, http.StatusBadGateway, "upstream stream is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		streamError(w, http.StatusBadGateway, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode))
		return
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	ext := urlExt(resp.Request.URL.String())
	upstreamBody := newStallReader(resp.Body, s.stallLimit(), cancel)
	defer upstreamBody.stop()
	br := bufio.NewReaderSize(upstreamBody, 4096)
	isHLSPlaylist := ext == ".m3u8" || ext == ".m3u" || strings.Contains(ct, "mpegurl")
	if !isHLSPlaylist {
		if peek, _ := br.Peek(64); len(peek) > 0 {
			trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))
			if bytes.HasPrefix(bytes.ToUpper(trimmed), []byte("#EXTM3U")) {
				isHLSPlaylist = true
			}
		}
	}
	if isHLSPlaylist {
		body, rerr := io.ReadAll(newCapReader(br, maxHLSPlaylistBytes))
		if rerr != nil {
			streamError(w, http.StatusBadGateway, "upstream playlist is too large or unreadable")
			return
		}
		if t.PublicOrigin || isPublicStreamURL(r.Context(), t.URL) {
			out := s.rewriteHLSForTarget(body, resp.Request.URL, t, r)
			if out == nil {
				streamError(w, http.StatusBadGateway, "upstream playlist is too large")
				return
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Length", strconv.Itoa(len(out)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(out)
			return
		}
		s.remuxLocalHLSRelay(w, r, ff, t, body, resp.Request.URL)
		return
	}
	if !relayableType(ct) {
		if head, _ := br.Peek(512); looksLikeText(head) {
			streamError(w, http.StatusBadGateway, "upstream did not return a stream")
			return
		}
	}

	select {
	case s.remuxSem <- struct{}{}:
		defer func() { <-s.remuxSem }()
	default:
		streamError(w, http.StatusServiceUnavailable, "too many live remux sessions are running; try again shortly")
		return
	}

	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "pipe,crypto",
		"-i", "pipe:0",
		"-map", "0:v:0?", "-map", "0:a:0?",
		"-c:v", "copy", "-c:a", "aac", "-b:a", "160k",
		"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"pipe:1",
	}
	cmd := exec.CommandContext(r.Context(), ff, args...)
	procutil.Configure(cmd)
	stderr := &limitedBuffer{max: 4096}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	if err := cmd.Start(); err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		_, _ = io.Copy(stdin, br)
		_ = stdin.Close()
	}()
	buf := make([]byte, 64*1024)
	n, _ := io.ReadAtLeast(stdout, buf, 1)
	if n <= 0 {
		_ = resp.Body.Close()
		if cmd.Process != nil && r.Context().Err() == nil {
			_ = cmd.Cancel()
		}
		_ = cmd.Wait()
		<-pumpDone
		if msg := strings.TrimSpace(stderr.String()); msg != "" && r.Context().Err() == nil {
			slog.Warn("iptv remux ffmpeg error", "detail", redactToolOutput(msg, t.URL))
		}
		if r.Context().Err() == nil {
			streamError(w, http.StatusBadGateway, "remuxer could not open the upstream stream")
		}
		return
	}
	h := w.Header()
	h.Set("Content-Type", "video/mp4")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(buf[:n]); err == nil {
		_ = http.NewResponseController(w).Flush()
		copyFlush(w, stdout)
	}
	_ = resp.Body.Close()
	if cmd.Process != nil && r.Context().Err() == nil {
		_ = cmd.Cancel()
	}
	_ = cmd.Wait()
	<-pumpDone
	if msg := strings.TrimSpace(stderr.String()); msg != "" && r.Context().Err() == nil {
		slog.Warn("iptv remux ffmpeg error", "detail", redactToolOutput(msg, t.URL))
	}
}

// remuxLocalHLSRelay serves a local/LAN HLS stream to ffmpeg through an ephemeral localhost relay
// backed by Go's guarded streamClient so every playlist reload, redirect, and segment obeys
// CheckDialAddress and guardDial without exposing upstream URLs or credentials to ffmpeg.
func (s *Service) remuxLocalHLSRelay(w http.ResponseWriter, r *http.Request, ff string, t StreamTarget, initialBody []byte, initialBase *url.URL) {
	select {
	case s.remuxSem <- struct{}{}:
		defer func() { <-s.remuxSem }()
	default:
		streamError(w, http.StatusServiceUnavailable, "too many live remux sessions are running; try again shortly")
		return
	}

	var tokRaw [16]byte
	if _, err := rand.Read(tokRaw[:]); err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	relayTok := hex.EncodeToString(tokRaw[:])
	indexPath := "/" + relayTok + "/index.m3u8"
	segDir := "/" + relayTok + "/seg/"
	mapRelayURL := func(target *url.URL, sealed string) string {
		ext := urlExt(target.String())
		if !relaySafeExts[ext] {
			ext = ".ts"
		}
		return segDir + "item" + ext + "?t=" + sealed
	}
	initialRewritten := s.rewriteHLSWithMapperForTarget(initialBody, initialBase, t, mapRelayURL)
	ua := clientUA(r)
	var servedInitial atomic.Bool

	fetchAndRelay := func(rw http.ResponseWriter, rr *http.Request, upstream string) {
		ctx := withStreamGuardForTarget(rr.Context(), t.URL, t.PublicOrigin)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil)
		if err != nil {
			http.Error(rw, "bad upstream", http.StatusBadGateway)
			return
		}
		if err := checkStreamTarget(ctx, req.URL); err != nil {
			slog.Warn("iptv remux relay target refused", "channel_id", t.ID, "reason", err.Error())
			http.Error(rw, "blocked", http.StatusBadGateway)
			return
		}
		req.Header.Set("User-Agent", ua)
		resp, err := s.streamClient.Do(req)
		if err != nil {
			if rr.Context().Err() == nil {
				slog.Warn("iptv remux relay upstream error", "channel_id", t.ID, "err", redactToolOutput(redactErr(upstream, err), t.URL))
			}
			http.Error(rw, "upstream unreachable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			http.Error(rw, "upstream error", http.StatusBadGateway)
			return
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		ext := urlExt(resp.Request.URL.String())
		br := bufio.NewReaderSize(resp.Body, 4096)
		isPL := ext == ".m3u8" || ext == ".m3u" || strings.Contains(ct, "mpegurl")
		if !isPL {
			if peek, _ := br.Peek(64); len(peek) > 0 {
				trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))
				if bytes.HasPrefix(bytes.ToUpper(trimmed), []byte("#EXTM3U")) {
					isPL = true
				}
			}
		}
		if isPL {
			plBody, rerr := io.ReadAll(newCapReader(br, maxHLSPlaylistBytes))
			if rerr != nil {
				http.Error(rw, "playlist unreadable", http.StatusBadGateway)
				return
			}
			out := s.rewriteHLSWithMapperForTarget(plBody, resp.Request.URL, t, mapRelayURL)
			rw.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			rw.Header().Set("Content-Length", strconv.Itoa(len(out)))
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(out)
			return
		}
		if resp.Header.Get("Content-Type") != "" {
			rw.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		}
		rw.WriteHeader(http.StatusOK)
		_, _ = io.Copy(rw, br)
	}

	relayMux := http.NewServeMux()
	relayMux.HandleFunc(indexPath, func(rw http.ResponseWriter, rr *http.Request) {
		if servedInitial.CompareAndSwap(false, true) {
			rw.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			rw.Header().Set("Content-Length", strconv.Itoa(len(initialRewritten)))
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(initialRewritten)
			return
		}
		fetchAndRelay(rw, rr, t.URL)
	})
	relayMux.HandleFunc(segDir, func(rw http.ResponseWriter, rr *http.Request) {
		seg, err := s.openSegmentForTarget(t, rr.URL.Query().Get("t"))
		if err != nil {
			http.Error(rw, "forbidden", http.StatusForbidden)
			return
		}
		fetchAndRelay(rw, rr, seg.upstream)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	relaySrv := &http.Server{Handler: relayMux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = relaySrv.Serve(ln) }()
	defer func() {
		_ = relaySrv.Close()
		_ = ln.Close()
	}()

	relayURL := "http://" + ln.Addr().String() + indexPath
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "http,tcp,crypto",
		"-rw_timeout", "20000000",
		"-f", "hls",
		"-i", relayURL,
		"-map", "0:v:0?", "-map", "0:a:0?",
		"-c:v", "copy", "-c:a", "aac", "-b:a", "160k",
		"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"pipe:1",
	}
	cmd := exec.CommandContext(r.Context(), ff, args...)
	procutil.Configure(cmd)
	stderr := &limitedBuffer{max: 4096}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	if err := cmd.Start(); err != nil {
		streamError(w, http.StatusInternalServerError, "could not start remuxer")
		return
	}
	buf := make([]byte, 64*1024)
	n, _ := io.ReadAtLeast(stdout, buf, 1)
	if n <= 0 {
		if cmd.Process != nil && r.Context().Err() == nil {
			_ = cmd.Cancel()
		}
		_ = cmd.Wait()
		if msg := strings.TrimSpace(stderr.String()); msg != "" && r.Context().Err() == nil {
			slog.Warn("iptv remux ffmpeg error", "detail", redactToolOutput(msg, t.URL))
		}
		if r.Context().Err() == nil {
			streamError(w, http.StatusBadGateway, "remuxer could not open the upstream stream")
		}
		return
	}
	h := w.Header()
	h.Set("Content-Type", "video/mp4")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(buf[:n]); err == nil {
		_ = http.NewResponseController(w).Flush()
		copyFlush(w, stdout)
	}
	if cmd.Process != nil && r.Context().Err() == nil {
		_ = cmd.Cancel()
	}
	_ = cmd.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" && r.Context().Err() == nil {
		slog.Warn("iptv remux ffmpeg error", "detail", redactToolOutput(msg, t.URL))
	}
}

var linkPattern = regexp.MustCompile(`(?i)\bhttps?://[^\s'"<>]+`)

// redactToolOutput hides every link in ffmpeg's messages and the login parts of the channel link
// wherever they reappear (segment and variant links of the same provider).
func redactToolOutput(msg, upstream string) string {
	msg = linkPattern.ReplaceAllStringFunc(msg, RedactURL)
	for _, secret := range urlSecrets(upstream) {
		msg = strings.ReplaceAll(msg, secret, maskToken)
	}
	return msg
}

// urlSecrets lists the parts of a link that RedactURL hides.
func urlSecrets(raw string) []string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil
	}
	var out []string
	add := func(v string) {
		if len(v) >= 3 && !strings.Contains(v, maskToken) {
			out = append(out, v)
			if dec, err := url.PathUnescape(v); err == nil && dec != v {
				out = append(out, dec)
			}
		}
	}
	if u.User != nil {
		add(u.User.Username())
		if pw, ok := u.User.Password(); ok {
			add(pw)
		}
	}
	red, err := url.Parse(RedactURL(raw))
	if err != nil {
		return out
	}
	segs, redSegs := strings.Split(u.EscapedPath(), "/"), strings.Split(red.EscapedPath(), "/")
	if len(segs) == len(redSegs) {
		for i := range segs {
			if segs[i] != redSegs[i] {
				add(segs[i])
			}
		}
	}
	q, redQ := u.Query(), red.Query()
	for k, vals := range q {
		for i, v := range vals {
			if i >= len(redQ[k]) || redQ[k][i] != v {
				add(v)
			}
		}
	}
	return out
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.buf.String() }
