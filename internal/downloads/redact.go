package downloads

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	// Matches query credentials including JSON-escaped \u0026 separators.
	secretParamRe        = regexp.MustCompile(`(?i)((?:\\u0026|[^a-z0-9_]|^)(?:apikey|api_key|passkey|token|password|pass|pwd|auth|secret|sig|signature|rsskey|r))=([^&\s"'\\]+)`)
	encodedSecretParamRe = regexp.MustCompile(`(?i)((?:%26|%3f|[^a-z0-9_]|^)(?:apikey|api_key|passkey|token|password|pass|pwd|auth|secret|sig|signature|rsskey|r))(%3d)([^%&\s"'\\]+)`)
	urlTokenRe           = regexp.MustCompile(`(?i)\b(https?|magnet):[^\s"']+`)
)

func stripURL(raw string) string {
	low := strings.ToLower(raw)
	if strings.HasPrefix(low, "magnet:") {
		return "magnet:[redacted]"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "[redacted-url]"
	}
	u.User = nil
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// RedactError scrubs secrets, indexer URLs/query tokens, magnet links, and control chars from an error message.
func RedactError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = &url.Error{Op: ue.Op, URL: stripURL(ue.URL), Err: ue.Err}
	}
	return RedactString(err.Error(), secrets...)
}

// RedactString scrubs secrets, query credentials (including JSON-escaped \u0026 and %3D forms),
// URLs, and control characters from an arbitrary string.
func RedactString(msg string, secrets ...string) string {
	for _, s := range secrets {
		if len(s) >= 4 {
			msg = strings.ReplaceAll(msg, s, "[redacted]")
			if esc := url.QueryEscape(s); esc != s {
				msg = strings.ReplaceAll(msg, esc, "[redacted]")
			}
			if jb, err := json.Marshal(s); err == nil && len(jb) >= 2 {
				jEsc := string(jb[1 : len(jb)-1])
				if jEsc != s {
					msg = strings.ReplaceAll(msg, jEsc, "[redacted]")
				}
			}
		}
	}
	msg = secretParamRe.ReplaceAllString(msg, "$1=[redacted]")
	msg = encodedSecretParamRe.ReplaceAllString(msg, "$1$2[redacted]")
	msg = urlTokenRe.ReplaceAllStringFunc(msg, stripURL)
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	msg = strings.TrimSpace(msg)
	if len(msg) > 300 {
		var b strings.Builder
		b.Grow(300)
		for _, r := range msg {
			rl := utf8.RuneLen(r)
			if rl < 0 {
				continue
			}
			if b.Len()+rl > 300 {
				break
			}
			b.WriteRune(r)
		}
		msg = b.String() + "…"
	}
	return msg
}
