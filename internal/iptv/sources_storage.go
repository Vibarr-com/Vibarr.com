package iptv

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// ── URL safety ───────────────────────────────────────────────────────────────

func checkScheme(u *url.URL) error {
	if u == nil {
		return errors.New("invalid url")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return errors.New("only http:// and https:// URLs are allowed")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("url must include a host")
	}
	return nil
}

// ValidateURL returns the trimmed URL if it is an absolute http(s) URL without control characters.
func ValidateURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("url is required")
	}
	for _, r := range raw {
		if unicode.IsControl(r) || r == ' ' {
			return "", errors.New("url must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid url")
	}
	if err := checkScheme(u); err != nil {
		return "", err
	}
	return raw, nil
}

// NormalizeSourceURL trims whitespace, auto-prefixes http:// for local/LAN/Docker hosts
// or https:// for public domains when the user omits a scheme (e.g. "192.168.1.50:34400/lineup.m3u"
// or "epg.example.com/guide.xml.gz"), and validates the result with ValidateURL.
// Explicit non-http(s) schemes (ftp://, file://, javascript:) and relative paths (//host, /path)
// are still rejected.
func NormalizeSourceURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("url is required")
	}
	if strings.HasPrefix(raw, "/") {
		return ValidateURL(raw)
	}
	if !strings.Contains(raw, "://") {
		authority := raw
		if idx := strings.IndexAny(authority, "/?#"); idx >= 0 {
			authority = authority[:idx]
		}
		canPrefix := true
		if colon := strings.IndexByte(authority, ':'); colon > 0 && !strings.HasPrefix(authority, "[") {
			portPart := authority[colon+1:]
			allDigits := len(portPart) > 0
			for i := 0; i < len(portPart); i++ {
				if portPart[i] < '0' || portPart[i] > '9' {
					allDigits = false
					break
				}
			}
			if !allDigits {
				canPrefix = false
			}
		}
		if canPrefix && authority != "" {
			host := authority
			if h, _, err := net.SplitHostPort(authority); err == nil {
				host = h
			}
			lowHost := strings.ToLower(strings.Trim(host, "[]"))
			if lowHost == "localhost" || net.ParseIP(lowHost) != nil || !strings.Contains(lowHost, ".") ||
				strings.HasSuffix(lowHost, ".local") || strings.HasSuffix(lowHost, ".lan") ||
				strings.HasSuffix(lowHost, ".internal") || strings.HasSuffix(lowHost, ".home.arpa") {
				raw = "http://" + raw
			} else {
				raw = "https://" + raw
			}
		}
	}
	return ValidateURL(raw)
}

var sensitiveQueryKeys = map[string]bool{
	"username": true, "user": true, "u": true, "password": true, "pass": true, "pwd": true, "p": true,
	"token": true, "access_token": true, "auth": true, "authorization": true, "key": true, "apikey": true,
	"api_key": true, "secret": true, "sig": true, "signature": true, "session": true, "sid": true,
	"hash": true, "mac": true, "login": true, "code": true, "jwt": true, "hdnts": true, "hdnea": true,
}

var credentialPathKeywords = map[string]bool{
	"live": true, "movie": true, "series": true, "timeshift": true, "play": true,
	"ipt": true, "iptv": true, "epg": true, "xmltv": true, "playlist": true, "get": true,
}

// RedactURL masks userinfo, credential query parameters and path-embedded credentials/tokens
// (e.g. /live/<user>/<pass>/123.ts) so stored source URLs are write-only over the API.
func RedactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return maskToken
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(maskToken)
		b.WriteString("@")
	}
	b.WriteString(u.Host)

	segs := strings.Split(u.EscapedPath(), "/")
	masked := make([]bool, len(segs))
	// Xtream-style /live/<user>/<pass>/<id>
	for i := 0; i+2 < len(segs); i++ {
		keyword, _, _ := strings.Cut(strings.ToLower(segs[i]), ".") // also get.php/<user>/<pass>
		if credentialPathKeywords[keyword] && segs[i+1] != "" && segs[i+2] != "" {
			masked[i+1], masked[i+2] = true, true
			break
		}
	}
	// Short form /<user>/<pass>/<numeric id>[.ext]
	if len(segs) == 4 && segs[0] == "" && segs[1] != "" && segs[2] != "" && isNumericStem(segs[3]) {
		masked[1], masked[2] = true, true
	}
	for i, seg := range segs {
		if masked[i] {
			segs[i] = maskToken
			continue
		}
		if looksLikeToken(seg) {
			segs[i] = seg[:4] + maskToken
		}
	}
	b.WriteString(strings.Join(segs, "/"))

	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, part := range parts {
			k, v, hasVal := strings.Cut(part, "=")
			if !hasVal {
				continue
			}
			dk, _ := url.QueryUnescape(k)
			if sensitiveQueryKeys[strings.ToLower(dk)] || len(v) >= 16 {
				parts[i] = k + "=" + maskToken
			}
		}
		b.WriteString("?")
		b.WriteString(strings.Join(parts, "&"))
	}
	return b.String()
}

func isNumericStem(seg string) bool {
	stem := seg
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if stem == "" {
		return false
	}
	for _, c := range stem {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// looksLikeToken flags long opaque path segments (session tokens, signed paths).
func looksLikeToken(seg string) bool {
	if len(seg) < 24 {
		return false
	}
	stem := seg
	if i := strings.LastIndexByte(stem, '.'); i > 0 && len(stem)-i <= 6 {
		stem = stem[:i]
	}
	if len(stem) < 24 {
		return false
	}
	digits := 0
	for _, c := range stem {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-', c == '_', c == '=', c == '%':
		default:
			return false
		}
	}
	return digits > 0
}

// safeLogoURL keeps only plain http(s) logo URLs without embedded credentials.
func safeLogoURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || checkScheme(u) != nil || u.User != nil {
		return ""
	}
	return raw
}

// redactErr converts transport errors (which embed the full URL) into a redacted message.
func redactErr(rawURL string, err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Sprintf("fetch %s: %v", RedactURL(rawURL), ue.Err)
	}
	msg := err.Error()
	if rawURL != "" {
		msg = strings.ReplaceAll(msg, rawURL, RedactURL(rawURL))
	}
	return msg
}

// SanitizeFilename reduces an uploaded filename to a safe base name ([A-Za-z0-9._-], no leading dots).
func SanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(filepath.Clean("/" + name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 80 {
		out = out[len(out)-80:]
	}
	if out == "" || out == "_" {
		return "upload"
	}
	return out
}

// ── Upload storage ───────────────────────────────────────────────────────────

func decodeContent(content, encoding string, max int64) ([]byte, error) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	var data []byte
	switch enc {
	case "base64":
		d, err := decodeBase64(content)
		if err != nil {
			return nil, inputErr("content is not valid base64")
		}
		data = d
	case "", "plain", "text":
		trim := strings.TrimSpace(content)
		if enc == "" && trim != "" && !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "<") && !strings.HasPrefix(trim, "\uFEFF") {
			if d, err := decodeBase64(trim); err == nil && len(d) > 0 {
				data = d
				break
			}
		}
		data = []byte(content)
	default:
		return nil, inputErr("content_encoding must be plain or base64")
	}
	if int64(len(data)) > max {
		return nil, inputErr("uploaded content exceeds %d MiB", max>>20)
	}
	if len(strings.TrimSpace(string(data[:min(len(data), 512)]))) == 0 {
		return nil, inputErr("uploaded content is empty")
	}
	return data, nil
}

func decodeBase64(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if i := strings.Index(s, ";base64,"); i >= 0 && strings.HasPrefix(s, "data:") {
		s = s[i+len(";base64,"):]
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if d, err := enc.DecodeString(s); err == nil {
			return d, nil
		}
	}
	return nil, errors.New("invalid base64")
}

func uploadExt(kind sourceKind, filename string, data []byte) string {
	lower := strings.ToLower(SanitizeFilename(filename))
	if kind == epgKind {
		if (len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b) || strings.HasSuffix(lower, ".gz") {
			return ".xml.gz"
		}
		return ".xml"
	}
	if strings.HasSuffix(lower, ".m3u8") {
		return ".m3u8"
	}
	return ".m3u"
}

// resolveUpload confines a stored upload name to configDir/iptv.
func (s *Service) resolveUpload(name string) (string, error) {
	base := SanitizeFilename(filepath.Base(name))
	if base != filepath.Base(name) {
		return "", errors.New("invalid stored file name")
	}
	dir, err := filepath.Abs(s.IPTVDir())
	if err != nil {
		return "", err
	}
	full := filepath.Join(dir, base)
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel != base {
		return "", errors.New("stored file escapes iptv directory")
	}
	return full, nil
}

func (s *Service) writeUpload(kind sourceKind, id int64, filename string, data []byte) (string, error) {
	if err := os.MkdirAll(s.IPTVDir(), 0o750); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d%s", kind.filePrefix, id, uploadExt(kind, filename, data))
	full, err := s.resolveUpload(name)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(s.IPTVDir(), "."+kind.filePrefix+"-upload-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := os.Rename(tmpName, full); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return name, nil
}

func (s *Service) removeUpload(name string) {
	if name == "" {
		return
	}
	if full, err := s.resolveUpload(name); err == nil {
		_ = os.Remove(full)
	}
}
