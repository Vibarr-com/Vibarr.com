// Package subtext decodes subtitle files and converts them to WebVTT.
package subtext

import (
	"bufio"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	tsRe        = regexp.MustCompile(`(?:(\d{1,3}):)?(\d{1,2}):(\d{2})(?:[,.](\d{1,6}))?`)
	cueTimingRe = regexp.MustCompile(`^\s*(?:\d{1,3}:)?\d{1,2}:\d{2}(?:[,.]\d{1,6})?\s*-->\s*(?:\d{1,3}:)?\d{1,2}:\d{2}(?:[,.]\d{1,6})?`)
)

// strictTimingRe matches only a timing line every player accepts. Style blocks stop being
// honoured by players after the first such line, so only then may STYLE be treated as dialogue.
var strictTimingRe = regexp.MustCompile(`^[ \t]*\d{2,}:\d{2}:\d{2}\.\d{3}[ \t]*-->[ \t]*\d{2,}:\d{2}:\d{2}\.\d{3}(?:[ \t]|$)`)

// ssaOverrideRe matches SSA/ASS override blocks such as {\an8} or {\i1\c&H00FFFF&} that leak into many .srt files.
var ssaOverrideRe = regexp.MustCompile(`\{\\[^{}]*\}`)

// Cue text may carry only the WebVTT span tags; everything else that looks like markup is removed.
var (
	vttSpanTagRe    = regexp.MustCompile(`^/?(?:c|v|i|b|u|ruby|rt|lang)(?:[. \t][^<>]*)?$|^(?:\d{1,3}:)?\d{2}:\d{2}\.\d{3}$`)
	plainStyleRe    = regexp.MustCompile(`^/?[iIbBuU]$`)
	foreignMarkupRe = regexp.MustCompile(`^(?:[/?]?[A-Za-z]|!)`)
)

// sanitizeCueText keeps WebVTT span tags, drops any other tag (HTML, script, font) and escapes a
// stray "<" so the words after it are still shown.
func sanitizeCueText(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		s = s[i+1:]
		end := strings.IndexAny(s, "<>")
		if end < 0 || s[end] == '<' {
			b.WriteString("&lt;")
			continue
		}
		tag := s[:end]
		switch {
		case plainStyleRe.MatchString(tag):
			b.WriteString("<" + strings.ToLower(tag) + ">")
		case vttSpanTagRe.MatchString(tag):
			b.WriteString("<" + tag + ">")
		case foreignMarkupRe.MatchString(tag):
		default:
			b.WriteString("&lt;")
			continue
		}
		s = s[end+1:]
	}
	return b.String()
}

func isStyleLine(trimmed string) bool {
	return trimmed == "STYLE" || strings.HasPrefix(trimmed, "STYLE ") || strings.HasPrefix(trimmed, "STYLE\t")
}

// maxSubtitleOffsetMs bounds the user-supplied cue shift (±24h) so int64 math can never overflow.
const maxSubtitleOffsetMs = 24 * 3600 * 1000

// cp1252High maps Windows-1252 bytes 0x80-0x9F to Unicode (0 = undefined, kept as U+FFFD).
var cp1252High = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

// DecodeSubtitleText converts raw subtitle bytes to clean UTF-8: it strips a UTF-8 BOM, decodes UTF-16 LE/BE
// (BOM-detected), and falls back to Windows-1252 / Latin-1 for legacy European files that are not valid UTF-8,
// so accented characters render correctly instead of as mojibake or U+FFFD boxes.
func DecodeSubtitleText(raw []byte) string {
	switch {
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		raw = raw[3:]
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		return decodeUTF16(raw[2:], false)
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		return decodeUTF16(raw[2:], true)
	}
	if be, ok := detectBOMlessUTF16(raw); ok {
		return decodeUTF16(raw, be)
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	// A UTF-8 file with a few stray legacy bytes keeps its UTF-8 text; a legacy file is read byte by byte.
	good, bad := 0, 0
	for i := 0; i < len(raw); {
		r, n := utf8.DecodeRune(raw[i:])
		if r == utf8.RuneError && n == 1 {
			bad++
		} else if n > 1 {
			good++
		}
		i += n
	}
	mostlyUTF8 := good > bad
	var b strings.Builder
	b.Grow(len(raw) + len(raw)/4)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if mostlyUTF8 && c >= 0x80 {
			if r, n := utf8.DecodeRune(raw[i:]); n > 1 {
				b.WriteRune(r)
				i += n - 1
				continue
			}
		}
		switch {
		case c < 0x80:
			b.WriteByte(c)
		case c < 0xA0:
			if r := cp1252High[c-0x80]; r != 0 {
				b.WriteRune(r)
			} else {
				b.WriteRune(utf8.RuneError)
			}
		default:
			b.WriteRune(rune(c)) // Latin-1 / Windows-1252 0xA0-0xFF map 1:1 to U+00A0-U+00FF
		}
	}
	return b.String()
}

// detectBOMlessUTF16 heuristically identifies UTF-16 LE/BE text files lacking a BOM
// (common in legacy Windows SRT exports) by checking alternating NUL bytes in the prefix.
func detectBOMlessUTF16(raw []byte) (bigEndian bool, ok bool) {
	if len(raw) < 4 {
		return false, false
	}
	sampleLen := len(raw)
	if sampleLen > 512 {
		sampleLen = 512
	}
	sampleLen -= sampleLen % 2
	pairs := sampleLen / 2
	lePairs, bePairs := 0, 0
	for i := 0; i < sampleLen; i += 2 {
		a, b := raw[i], raw[i+1]
		if a != 0 && a < 0x80 && b == 0 {
			lePairs++
		} else if a == 0 && b != 0 && b < 0x80 {
			bePairs++
		}
	}
	threshold := (pairs * 2) / 5 // >= 40% ASCII pairs
	if threshold < 2 {
		threshold = 2
	}
	// Non-Latin letters such as U+4E00 look like the other byte order, so a clear majority decides.
	if lePairs >= threshold && lePairs >= 4*bePairs {
		return false, true
	}
	if bePairs >= threshold && bePairs >= 4*lePairs {
		return true, true
	}
	return false, false
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// RenderVTT converts .srt or .vtt text to WebVTT and shifts every cue timestamp (hh:mm:ss.ttt or mm:ss.ttt) by offsetMs.
// It tolerates BOMs, CRLF/CR line endings, 1-digit hours, short millisecond fields, very long lines, and strips
// SSA/ASS override tags ({\an8}, {\i1}) that browsers would otherwise display literally.
func RenderVTT(raw string, offsetMs int64) string {
	if offsetMs > maxSubtitleOffsetMs {
		offsetMs = maxSubtitleOffsetMs
	} else if offsetMs < -maxSubtitleOffsetMs {
		offsetMs = -maxSubtitleOffsetMs
	}
	raw = strings.TrimPrefix(raw, "\ufeff")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var b strings.Builder
	b.Grow(len(raw) + 16)
	b.WriteString("WEBVTT\n\n")
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), len(raw)+1)
	inStyleBlock := false
	seenCue := false
	for sc.Scan() {
		line := strings.TrimPrefix(sc.Text(), "\ufeff")
		clean := ssaOverrideRe.ReplaceAllString(line, "")
		trimmed := strings.TrimSpace(clean)
		if inStyleBlock {
			if trimmed == "" {
				inStyleBlock = false
			}
			continue
		}
		if !seenCue {
			// A removed tag must not leave a STYLE line behind for the player to honour.
			if isStyleLine(trimmed) || isStyleLine(strings.TrimSpace(sanitizeCueText(clean))) {
				inStyleBlock = true
				continue
			}
			if strings.HasPrefix(trimmed, "WEBVTT") {
				continue
			}
		}
		if cueTimingRe.MatchString(clean) {
			seen := 0
			shifted := tsRe.ReplaceAllStringFunc(clean, func(m string) string {
				// Only the start and end times are rewritten; anything after them is left alone.
				seen++
				parts := tsRe.FindStringSubmatch(m)
				if seen > 2 || len(parts) != 5 {
					return m
				}
				var hh int64
				if parts[1] != "" {
					hh, _ = strconv.ParseInt(parts[1], 10, 64)
				}
				mm, _ := strconv.ParseInt(parts[2], 10, 64)
				ss, _ := strconv.ParseInt(parts[3], 10, 64)
				msField := parts[4]
				if len(msField) > 3 {
					msField = msField[:3]
				}
				for len(msField) < 3 {
					msField += "0" // "02,5" means 500 ms, not 5 ms
				}
				ms, _ := strconv.ParseInt(msField, 10, 64)
				total := ((hh*3600+mm*60+ss)*1000 + ms) + offsetMs
				if total < 0 {
					total = 0
				}
				nh := total / 3600000
				total %= 3600000
				nm := total / 60000
				total %= 60000
				ns := total / 1000
				nms := total % 1000
				return fmt.Sprintf("%02d:%02d:%02d.%03d", nh, nm, ns, nms)
			})
			if strictTimingRe.MatchString(shifted) {
				seenCue = true
			}
			b.WriteString(shifted)
			b.WriteByte('\n')
		} else {
			// An arrow in dialogue would be read as a new cue's timing line and end the cue early.
			text := sanitizeCueText(clean)
			// A line that held only removed markup is dropped; left blank it would end the cue early.
			if trimmed != "" && strings.TrimSpace(text) == "" {
				continue
			}
			b.WriteString(strings.ReplaceAll(text, "-->", "--&gt;"))
			b.WriteByte('\n')
		}
	}
	return b.String()
}
