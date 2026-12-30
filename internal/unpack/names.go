package unpack

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxNameBytes = 255
	maxPathDepth = 64
)

// windowsReserved lists device names that cannot be used as a file name on
// Windows, with or without an extension.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true,
	"COM0": true, "LPT0": true, "COM¹": true, "COM²": true, "COM³": true, "LPT¹": true, "LPT²": true, "LPT³": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// safeRelPath turns an archive entry name into a slash-separated relative path
// that is safe to create on any supported platform. It returns a non-empty
// reason when the entry must be refused outright.
func safeRelPath(raw string) (rel string, reason string) {
	name := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(name, "/") {
		return "", "absolute path"
	}
	if len(name) >= 2 && name[1] == ':' && isASCIILetter(name[0]) {
		return "", "drive-letter path"
	}
	var parts []string
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", "path that climbs out of the destination folder"
		}
		parts = append(parts, sanitizeComponent(part))
	}
	if len(parts) == 0 {
		return "", "empty name"
	}
	if len(parts) > maxPathDepth {
		return "", "path nested too deeply"
	}
	return strings.Join(parts, "/"), ""
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isBidiControl reports whether r changes text direction; such runes can make
// a file name display with a misleading extension.
func isBidiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// sanitizeComponent cleans one path element: invalid UTF-8, characters Windows
// forbids and code points with no visible form (unassigned, private use)
// become underscores, control and direction-override runes are dropped,
// reserved device names are prefixed, and the result fits 255 bytes.
func sanitizeComponent(part string) string {
	part = strings.ToValidUTF8(part, "_")
	var b strings.Builder
	for _, r := range part {
		switch {
		case unicode.IsControl(r), isBidiControl(r):
			continue
		case strings.ContainsRune(`<>:"|?*`, r):
			b.WriteByte('_')
		case !unicode.IsGraphic(r) && r != 0x200C && r != 0x200D:
			// Zero-width joiners stay: emoji sequences are built with them.
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.TrimLeft(b.String(), " ")
	clean = strings.TrimRight(clean, " .")
	if clean == "" {
		return "_"
	}
	stem := clean
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	if windowsReserved[strings.ToUpper(strings.TrimSpace(stem))] {
		clean = "_" + clean
	}
	return truncateName(clean, maxNameBytes)
}

// truncateName shortens name to at most limit bytes on a rune boundary,
// keeping a short extension when there is one.
func truncateName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	ext := ""
	if dot := strings.LastIndexByte(name, '.'); dot > 0 && len(name)-dot <= 16 {
		ext = name[dot:]
	}
	keep := limit - len(ext)
	stem := name[:len(name)-len(ext)]
	for keep > 0 && !utf8.RuneStart(stem[keep]) {
		keep--
	}
	return stem[:keep] + ext
}

// foldKey returns the key used to detect names that would collide on a
// case-insensitive file system.
func foldKey(rel string) string {
	return strings.ToLower(strings.ToUpper(rel))
}
