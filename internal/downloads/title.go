package downloads

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

var unsafeTitleChars = strings.NewReplacer(
	"/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_",
)

const maxCleanTitleBytes = 180

func cleanTitle(title string) string {
	s := strings.Map(func(r rune) rune {
		if r == utf8.RuneError || (r >= 0x200b && r <= 0x200f) ||
			(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0xfeff {
			return -1
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return ' '
		}
		return r
	}, strings.TrimSpace(title))
	s = unsafeTitleChars.Replace(s)
	s = strings.Trim(s, ". ")
	// Cap UTF-8 byte length (not rune count) so multi-byte CJK/Cyrillic/accented titles
	// never exceed the 255-byte filesystem NAME_MAX when creating Staging folders.
	if len(s) > maxCleanTitleBytes {
		var b strings.Builder
		b.Grow(maxCleanTitleBytes)
		for _, r := range s {
			rl := utf8.RuneLen(r)
			if rl < 0 {
				continue
			}
			if b.Len()+rl > maxCleanTitleBytes {
				break
			}
			b.WriteRune(r)
		}
		s = strings.TrimRight(b.String(), ". ")
	}
	if s == "" || s == "." || s == ".." {
		return "vibarr-release"
	}
	return s
}

func randomShortHex() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
