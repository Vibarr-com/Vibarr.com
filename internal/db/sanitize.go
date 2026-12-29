package db

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

var (
	tmdbPosterURLRe = regexp.MustCompile(`^https://image\.tmdb\.org/t/p/(w92|w154|w185|w342|w500|w780|original)/[A-Za-z0-9._-]+$`)
	tvdbPosterURLRe = regexp.MustCompile(`^https://artworks\.thetvdb\.com/banners/[A-Za-z0-9/._-]+$`)
)

// SafePosterURL validates a poster URL, allowing only canonical TMDB CDN or TVDB artwork HTTPS paths (<= 300 bytes, no traversal/query).
func SafePosterURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 300 {
		return ""
	}
	if strings.Contains(s, "..") {
		return ""
	}
	if !tmdbPosterURLRe.MatchString(s) && !tvdbPosterURLRe.MatchString(s) {
		return ""
	}
	return s
}

// ValidAirDate reports whether s is empty (undated) or a strict valid YYYY-MM-DD calendar date.
func ValidAirDate(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return false
	}
	return t.Format("2006-01-02") == s
}

// SanitizeText trims spaces, strips C0 control characters and DEL, and truncates cleanly to maxRunes.
func SanitizeText(raw string, maxRunes int) string {
	s := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// LikeEscape is the ESCAPE clause that goes with ContainsPattern.
const LikeEscape = `ESCAPE '\'`

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ContainsPattern returns the LIKE pattern matching rows that contain text literally: wildcards typed
// by a user match themselves. Use it as `col LIKE ? ` + LikeEscape.
func ContainsPattern(text string) string {
	return "%" + likeEscaper.Replace(text) + "%"
}

// NormalizeTitle trims surrounding whitespace and converts to Unicode NFC so
// canonically equivalent spellings match across platforms and filesystems.
func NormalizeTitle(raw string) string {
	return norm.NFC.String(strings.TrimSpace(raw))
}
