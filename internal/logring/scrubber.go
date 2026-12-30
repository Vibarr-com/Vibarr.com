package logring

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const secretWord = `(?:api[_\-]?key|token|password|passwd|passphrase|secret|passkey|rsskey|authkey|torrent_pass|private[_\-]?key|preshared[_\-]?key|recovery_key|recovery_code)`

var (
	reQuerySecret      = regexp.MustCompile(`(?i)([?&](?:[A-Za-z0-9_.\-]*` + secretWord + `[A-Za-z0-9_.\-]*|key|pass|pwd|sig|signature|auth|r|username|user)=)([^&\s"']+)`)
	reEncQuery         = regexp.MustCompile(`(?i)((?:%3F|%26)(?:[A-Za-z0-9_.\-]*` + secretWord + `[A-Za-z0-9_.\-]*|key|pass|pwd|auth|username|user)%3D)([^%&\s"']+)`)
	reTextSecret       = regexp.MustCompile(`(?i)(^|[\s"'(\[{,;])([A-Za-z0-9_.\-]*` + secretWord + `\s*[:=]\s*["']?)([^&\s"',;]+)`)
	reURLUserInfo      = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)([^/\s:@]+):([^/\s@]+)@`)
	reURLTokenUserInfo = regexp.MustCompile(`(?i)((?:https?|nntps?|socks5h?|ftp|ftps|smtp|smtps|redis|rediss|postgres(?:ql)?|amqp|amqps)://)([^/\s:@'"\[\]]+)@`)
	reBearerTok        = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._\-+/=]{8,}`)
	reBareJWT          = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	rePEMPrivateKey    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	rePEMPrivateHeader = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[^\r\n]*`)
	reAWSAccessKey     = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reHomeUserPath     = regexp.MustCompile(`(/(?:Users|home)/)([^/\s"':;,\[\]]+)`)
	reWinUserFolder    = regexp.MustCompile(`(?i)([a-z]:[\\/]+Users[\\/]+)[^\\/:*?"<>|\r\n]{1,64}([\\/"]|:\s|:$)`)
	reWinUserOnly      = regexp.MustCompile(`(?i)^([a-z]:[\\/]+Users[\\/]+)[^\\/:*?"<>|\r\n]{1,64}$`)
	reWinUserPath      = regexp.MustCompile(`(?i)([a-z]:\\+Users\\+)([^\\/\s"':;,\[\]]+)`)
	reVibarrKey        = regexp.MustCompile(`\bvbr_[A-Za-z0-9_\-]{8,}\b`)
	reJSONSecret       = regexp.MustCompile(`(?i)("[A-Za-z0-9_.\-]*(?:` + secretWord + `|authorization|cookie)[A-Za-z0-9_.\-]*"\s*:\s*")((?:[^"\\]|\\.)+)(")`)
	reDiscordHook      = regexp.MustCompile(`(?i)(/api/webhooks/\d+/)([A-Za-z0-9_\-]{12,})`)
	reSlackHook        = regexp.MustCompile(`(/services/T[A-Z0-9]+/B[A-Z0-9]+/)([A-Za-z0-9]{12,})`)
	reTelegramBot      = regexp.MustCompile(`(/bot\d+:)([A-Za-z0-9_\-]{12,})`)
	reHookID           = regexp.MustCompile(`(?i)(/api/webhook/|/notify/|https?://ntfy\.sh/)([A-Za-z0-9_\-]+)`)
	reHeaderAPIKey     = regexp.MustCompile(`(?i)((?:X-[A-Za-z0-9\-]*(?:Token|Key|Secret)|[A-Za-z0-9\-]*Api-Key)\s*[:=]\s*)([^\s"',;]+)`)
	reBasicAuth        = regexp.MustCompile(`(?i)(Authorization"?\s*[:=]\s*"?(?:Basic|Token)\s+)[A-Za-z0-9._\-+/=]{8,}`)
	reCookie           = regexp.MustCompile(`(?i)((?:Set-)?Cookie\s*[:=]\s*)[^\r\n"]+`)
	reSessionValue     = regexp.MustCompile(`(?i)(vibarr_session=)[^;&\s"',]+`)
	reStreamPath       = regexp.MustCompile(`(?i)(https?://[^\s"']*?/(?:live|movie|series|timeshift)/)[^/\s?"']+/[^/\s?"']+/`)
	reBareStream       = regexp.MustCompile(`(?i)(https?://[^/\s"']+/)[^/\s?"']+/[^/\s?"']+(/\d+\.(?:ts|m3u8|mp4|mkv|avi)\b)`)
	reAuthInfoPass     = regexp.MustCompile(`(?i)(AUTHINFO\s+PASS\s+)\S+`)
	reAnnounceKey      = regexp.MustCompile(`(?i)(/|%2F)[A-Za-z0-9]{16,}((?:/|%2F)announce)`)
	reAnnounceTail     = regexp.MustCompile(`(?i)((?:/|%2F)announce(?:\.php)?(?:/|%2F))[A-Za-z0-9]{16,}`)
	reSetupToken       = regexp.MustCompile(`(?i)(setup[ _\-]token\b[^:=\n]{0,120}[:=]\s*)[A-Za-z0-9_\-]{16,}`)
	reRecoveryKey      = regexp.MustCompile(`(?i)(recovery[ _\-](?:key|code)s?\b[^:=\n]{0,40}[:=]\s*)[A-Za-z0-9][A-Za-z0-9\-]{7,}`)
)

// ScrubString redacts API keys, webhook/query/JSON/bot tokens, URL passwords, Bearer tokens, JWTs,
// PEM/WireGuard/AWS keys, and home usernames BEFORE any log entry enters memory, disk, or a remote log server.
func ScrubString(s string) string {
	if s == "" {
		return ""
	}
	s = rePEMPrivateKey.ReplaceAllString(s, "[redacted-private-key]")
	s = rePEMPrivateHeader.ReplaceAllString(s, "[redacted-private-key]")
	s = reQuerySecret.ReplaceAllString(s, "${1}[redacted]")
	s = reEncQuery.ReplaceAllString(s, "${1}[redacted]")
	s = reTextSecret.ReplaceAllString(s, "${1}${2}[redacted]")
	s = reURLUserInfo.ReplaceAllString(s, "${1}${2}:[redacted]@")
	s = reURLTokenUserInfo.ReplaceAllString(s, "${1}[redacted]@")
	s = reBearerTok.ReplaceAllString(s, "${1}[redacted]")
	s = reBareJWT.ReplaceAllString(s, "[redacted]")
	s = reAWSAccessKey.ReplaceAllString(s, "[redacted]")
	s = reVibarrKey.ReplaceAllString(s, "vbr_[redacted]")
	s = reJSONSecret.ReplaceAllString(s, "${1}[redacted]${3}")
	s = reDiscordHook.ReplaceAllString(s, "${1}[redacted]")
	s = reSlackHook.ReplaceAllString(s, "${1}[redacted]")
	s = reTelegramBot.ReplaceAllString(s, "${1}[redacted]")
	s = reHookID.ReplaceAllString(s, "${1}[redacted]")
	s = reHeaderAPIKey.ReplaceAllString(s, "${1}[redacted]")
	s = reBasicAuth.ReplaceAllString(s, "${1}[redacted]")
	s = reCookie.ReplaceAllString(s, "${1}[redacted]")
	s = reSessionValue.ReplaceAllString(s, "${1}[redacted]")
	s = reStreamPath.ReplaceAllString(s, "${1}[redacted]/[redacted]/")
	s = reBareStream.ReplaceAllString(s, "${1}[redacted]/[redacted]${2}")
	s = reAuthInfoPass.ReplaceAllString(s, "${1}[redacted]")
	s = reAnnounceKey.ReplaceAllString(s, "${1}[redacted]${2}")
	s = reAnnounceTail.ReplaceAllString(s, "${1}[redacted]")
	s = reSetupToken.ReplaceAllString(s, "${1}[redacted]")
	s = reRecoveryKey.ReplaceAllString(s, "${1}[redacted]")
	s = reWinUserFolder.ReplaceAllString(s, "${1}[redacted]${2}")
	s = reWinUserOnly.ReplaceAllString(s, "${1}[redacted]")
	s = reHomeUserPath.ReplaceAllString(s, "${1}[redacted]")
	s = reWinUserPath.ReplaceAllString(s, "${1}[redacted]")
	return s
}

func isSensitiveAttrKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	for _, needle := range []string{"password", "passwd", "secret", "token", "apikey", "api_key", "api-key", "passphrase", "private_key", "privatekey", "preshared_key", "presharedkey", "authorization", "cookie", "passkey", "rsskey", "authkey", "torrent_pass", "recovery_key", "recovery_code"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// ScrubAttr normalizes slog attribute values recursively (scrubbing maps, slices, structs,
// errors, and Stringers so structured attributes can never leak secrets to disk or log servers).
func ScrubAttr(key string, val any) any {
	if isSensitiveAttrKey(key) {
		return "[redacted]"
	}
	return scrubValue(val, 0)
}

func scrubValue(val any, depth int) any {
	if depth > 4 {
		return "[truncated]"
	}
	switch v := val.(type) {
	case nil:
		return nil
	case string:
		return ScrubString(v)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v
	case json.Number:
		if n := string(v); n != "" && (n[0] == '-' || n[0] >= '0' && n[0] <= '9') && json.Valid([]byte(n)) {
			return v
		}
		return ScrubString(string(v))
	case error:
		return ScrubString(v.Error())
	case fmt.Stringer:
		return ScrubString(v.String())
	case map[string]any:
		out := make(map[string]any, len(v))
		for mk, mv := range v {
			if isSensitiveAttrKey(mk) {
				out[mk] = "[redacted]"
			} else {
				out[mk] = scrubValue(mv, depth+1)
			}
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(v))
		for mk, mv := range v {
			if isSensitiveAttrKey(mk) {
				out[mk] = "[redacted]"
			} else {
				out[mk] = ScrubString(mv)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = scrubValue(item, depth+1)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = ScrubString(item)
		}
		return out
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return ScrubString(fmt.Sprint(v))
		}
		// Headers, form values and structs are scrubbed by field name, then shown as JSON text again.
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var generic any
		if dec.Decode(&generic) == nil {
			if out, err := json.Marshal(scrubValue(generic, depth+1)); err == nil {
				return string(out)
			}
		}
		return ScrubString(string(raw))
	}
}
