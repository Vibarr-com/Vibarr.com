package scanner

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/decision"
)

type Kind string

const (
	KindMovie   Kind = "movie"
	KindEpisode Kind = "episode"
	KindUnknown Kind = "unknown"
)

type Parsed struct {
	Kind         Kind                   `json:"kind"`
	Title        string                 `json:"title"`
	AltTitles    []string               `json:"alt_titles,omitempty"`
	Year         int                    `json:"year"`
	Season       int                    `json:"season"`
	SeasonEnd    int                    `json:"season_end,omitempty"`
	IsSeasonPack bool                   `json:"is_season_pack,omitempty"`
	Episode      int                    `json:"episode"`
	EpisodeEnd   int                    `json:"episode_end"`
	Absolute     int                    `json:"absolute"`
	AirDate      string                 `json:"air_date,omitempty"`
	TMDBID       int64                  `json:"tmdb_id"`
	Edition      string                 `json:"edition,omitempty"`
	Quality      decision.ParsedRelease `json:"quality"`
	SlotLabel    string                 `json:"slot_label"`
	Profile      string                 `json:"profile"`
}

var (
	reTMDB       = regexp.MustCompile(`(?i)\{tmdb[-=](\d+)\}|\[tmdb(?:id)?[-=](\d+)\]|\btmdbid[-=](\d+)\b`)
	reOtherExtID = regexp.MustCompile(`(?i)(?:\{|\[)(?:imdb|imdbid|tvdb|tvdbid|anidb|anidbid)[-=][A-Za-z0-9]+(?:\}|\])`)
	reEditionTag = regexp.MustCompile(`(?i)\{edition-([^}]+)\}`)
	// Require explicit separator '-' or 'E' (or '.E') before additional episode numbers so
	// "S01E01E02E03" and "S01E01.E02" parse as ranges while "S01E01.3.Days.Later" never parses as E01-E03.
	// Allows up to 3 separator chars between Sxx and Exx (e.g. "S01 - E05") and 4-digit year seasons.
	reSxE              = regexp.MustCompile(`(?i)\bS((?:19|20)\d{2}|\d{1,2})[ ._-]{0,3}E(\d{1,4})((?:(?:-[Ee]?|[ ._-]?[Ee])(\d{1,4}))*)\b`)
	reSxEExtraEp       = regexp.MustCompile(`(?i)(?:-[Ee]?|[ ._-]?[Ee])(\d{1,4})`)
	reSeasonWordEp     = regexp.MustCompile(`(?i)\b(?:season|series)[ ._-]?((?:19|20)\d{2}|\d{1,2})[ ._-]+(?:episode|ep)[ ._-]?(\d{1,4})(?:[ ._-]*[-–][ ._-]*(?:(?:episode|ep)[ ._-]?)?(\d{1,4}))?\b`)
	reSeasonRange      = regexp.MustCompile(`(?i)(?:\(\s*|\b)(?:seasons?[ ._-]?(\d{1,2})\s*[-–to]+\s*(\d{1,2})|S(\d{1,2})\s*[-–]\s*S(\d{1,2}))(?:\s*\+\s*extras?)?\)?\b`)
	reSeasonSingle     = regexp.MustCompile(`(?i)\b(?:season[ ._-]?((?:19|20)\d{2}|\d{1,2})|S((?:19|20)\d{2}|\d{1,2}))\b`)
	reSeasonPackTrail  = regexp.MustCompile(`(?i)^(?:complete|full|pack|collection|boxset)\b`)
	reLeadingGroupTag  = regexp.MustCompile(`^\[([^\]]+)\]\s+`)
	reAnimeSeason      = regexp.MustCompile(`(?i)\s+(?:season[ ._-]?(\d{1,2})|S(\d{1,2}))$`)
	reNxNN             = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{2,3})\b`)
	reBareAbsolute     = regexp.MustCompile(`^(.+?)\s+-\s+(\d{2,4})(?:v\d)?(?:\s*(?:~|-|–)\s*(\d{2,4})(?:v\d)?)?(?:\s+-\s+.*|\s*[\[(].*)?$`)
	reAnimeGrp         = regexp.MustCompile(`^\[([^\]]+)\]\s*(.+?)\s+-\s+(\d{1,4})(?:v\d)?(?:\s*(?:~|-|–|to)\s*(\d{1,4})(?:v\d)?)?\b`)
	reYearParen        = regexp.MustCompile(`[\(\[](19\d{2}|20\d{2})[\)\]]`)
	reYearBare         = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reQualCut          = regexp.MustCompile(`(?i)\b(2160p|1080p|1080i|720p|576p|480p|4k|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|web-dl|webdl|webrip|hdtv|x264|x265|x266|h264|h265|h266|h\.264|h\.265|h\.266|hevc|av1|vvc|hdr|hdr10|hdr10plus|hdr10p|hlg|dv|dovi|atmos|truehd|dts|ddp|eac3|flac|opus|aac|proper|repack|directors?\.?cut|extended|unrated|imax|open\s+matte|final\s+cut|theatrical\s+cut|criterion\s+collection|remastered)\b`)
	reSampleSeg        = regexp.MustCompile(`(?i)(^|[ ._-])(sample|proof|trailer|teaser|featurette|behindthescenes|behind[ ._-]?the[ ._-]?scenes|deleted[ ._-]?scenes?|interview|extras?)([ ._-]|$)`)
	reSampleStrictSeg  = regexp.MustCompile(`(?i)(^|[ ._-])(sample|featurette|behindthescenes|behind[ ._-]?the[ ._-]?scenes|deleted[ ._-]?scenes?)([ ._-]|$)`)
	reSampleQualAnchor = regexp.MustCompile(`(?i)(?:^|[ ._(-])(?:2160p|1080p|1080i|720p|576p|480p|4k|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|web-dl|webdl|webrip|hdtv|x264|x265|x266|h264|h265|h266|h\.264|h\.265|h\.266|hevc|av1|vvc)(?:[ ._)_-]|$)`)
	reSampleSuffix     = regexp.MustCompile(`(?i)(^|[ ._-])(sample|proof|trailer|teaser|featurette|behindthescenes|behind[ ._-]?the[ ._-]?scenes|deleted[ ._-]?scenes?|interview|extras?)([ ._-]?\d{1,2})?$`)
	reSamplePrefix     = regexp.MustCompile(`(?i)^sample[._-]`)
	reSampleTailAt     = regexp.MustCompile(`(?i)(?:^|[ ._(-])(?:(?:19|20)\d{2}|S\d{1,2}[ ._-]{0,3}E\d{1,4}|\d{1,2}x\d{2,3}|2160p|1080p|1080i|720p|576p|480p|4k|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|web-dl|webdl|webrip|hdtv)(?:[ ._)_-]|$)`)
	reSeasonDir        = regexp.MustCompile(`(?i)^(season|s|series)[ ._-]?(?:(?:19|20)\d{2}|\d{1,2})$`)
	reSeasonDirNum     = regexp.MustCompile(`(?i)^(?:season|s|series)[ ._-]?((?:19|20)\d{2}|\d{1,2})$`)
	reDirEpNum         = regexp.MustCompile(`(?i)^(?:episode\s+|ep?\s*)?(\d{1,4})(?:\s*[-–]\s*(?:ep?\s*)?(\d{1,4}))?(?:\b|$)`)
	reAirDate          = regexp.MustCompile(`\b((?:19|20)\d{2})[ -](0[1-9]|1[0-2])[ -](0[1-9]|[12]\d|3[01])\b`)
	reSpaces           = regexp.MustCompile(`\s+`)
)

var genericStems = map[string]bool{
	"movie": true, "film": true, "video": true, "main": true, "feature": true, "disc1": true, "disc2": true,
}

var skippedDirNames = map[string]bool{
	"sample": true, "samples": true, "proof": true, "trailer": true, "trailers": true,
	"extras": true, "extra": true, "featurettes": true, "featurette": true,
	"behind the scenes": true, "deleted scenes": true, "interviews": true,
	"bonus": true, "bonus features": true, "special features": true,
	".@__thumb": true, "@eadir": true, "@transcode": true, "$recycle.bin": true, "#recycle": true,
	"@recycle": true, "system volume information": true, "lost+found": true, ".tmp": true, ".stversions": true,
}

// IsSkippedDirName reports whether a directory basename is a hidden, sample/extra, or NAS/OS metadata folder
// that should be pruned before descending.
func IsSkippedDirName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	return strings.HasPrefix(low, ".") || skippedDirNames[low]
}

// isSampleOrExtraStem checks whether a filename/folder stem is a sample, trailer, or extra
// without false-positiving on real titles like "Trailer Park Boys", "The Interview (2014)",
// "Interview with the Vampire", "Extras", "The Extra Man", or TV episodes whose episode title
// contains words like "The Interview", "Proof", "Teaser", or "Extra" between SxxExx and 1080p.
func isSampleOrExtraStem(stem string) bool {
	s := strings.TrimSpace(stem)
	if s == "" {
		return false
	}
	if reSampleSuffix.MatchString(s) || reSamplePrefix.MatchString(s) {
		return true
	}
	// TV episode filename with a quality/source anchor after SxxExx / NxNN:
	// the segment between SxxExx and the quality tag is the episode title (e.g.
	// "The.Office.S05E01.The.Interview.1080p.WEB-DL"), so only unambiguous extra markers
	// match inside the episode title while full sample/extra tokens still match after quality.
	if epLoc := reSxE.FindStringIndex(s); epLoc != nil {
		afterEp := s[epLoc[1]:]
		if qLoc := reSampleQualAnchor.FindStringIndex(afterEp); qLoc != nil {
			epTitlePart := afterEp[:qLoc[0]]
			afterQual := afterEp[qLoc[1]:]
			return reSampleStrictSeg.MatchString(epTitlePart) || reSampleSeg.MatchString(afterQual)
		}
	} else if epLoc := reSeasonWordEp.FindStringIndex(s); epLoc != nil {
		afterEp := s[epLoc[1]:]
		if qLoc := reSampleQualAnchor.FindStringIndex(afterEp); qLoc != nil {
			epTitlePart := afterEp[:qLoc[0]]
			afterQual := afterEp[qLoc[1]:]
			return reSampleStrictSeg.MatchString(epTitlePart) || reSampleSeg.MatchString(afterQual)
		}
	} else if epLoc := reNxNN.FindStringIndex(s); epLoc != nil {
		afterEp := s[epLoc[1]:]
		if qLoc := reSampleQualAnchor.FindStringIndex(afterEp); qLoc != nil {
			epTitlePart := afterEp[:qLoc[0]]
			afterQual := afterEp[qLoc[1]:]
			return reSampleStrictSeg.MatchString(epTitlePart) || reSampleSeg.MatchString(afterQual)
		}
	}
	if loc := reSampleTailAt.FindStringIndex(s); loc != nil && loc[1] < len(s) {
		tail := s[loc[1]:]
		if reSampleSeg.MatchString(tail) {
			return true
		}
	}
	return false
}

// IsSampleOrExtraPath reports whether a relative path represents a sample, trailer, extra, hidden or NAS metadata file.
func IsSampleOrExtraPath(relPath string, includeCreators bool) (skip bool, reason string) {
	slash := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	parts := strings.Split(slash, "/")
	if len(parts) == 0 {
		return true, "empty"
	}
	if !includeCreators && strings.EqualFold(parts[0], "Creators") {
		return true, "creators"
	}
	for i, seg := range parts {
		low := strings.ToLower(strings.TrimSpace(seg))
		if low == "" {
			continue
		}
		if strings.HasPrefix(low, ".") || strings.HasPrefix(low, ".trash") {
			return true, "hidden"
		}
		if i < len(parts)-1 && skippedDirNames[low] {
			// Preserve TV series folders whose actual show name matches an extra word (e.g. "TV/Extras/Season 01/...").
			if i+1 < len(parts)-1 && reSeasonDir.MatchString(strings.TrimSpace(parts[i+1])) {
				continue
			}
			return true, "sample"
		}
	}
	base := parts[len(parts)-1]
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if isSampleOrExtraStem(stem) {
		return true, "sample"
	}
	return false, ""
}

// stripLeadingGroupTag strips fansub/tracker release group prefixes like "[SubsPlease] " or "[Judas] "
// from title text while preserving leading bracketed years like "[2021] Dune".
func stripLeadingGroupTag(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		m := reLeadingGroupTag.FindStringSubmatchIndex(s)
		if m == nil {
			break
		}
		inner := strings.TrimSpace(s[m[2]:m[3]])
		if len(inner) == 4 {
			if yr, err := strconv.Atoi(inner); err == nil && yr >= 1900 && yr <= 2099 {
				break
			}
		}
		rest := strings.TrimSpace(s[m[1]:])
		if rest == "" {
			break
		}
		s = rest
	}
	return s
}

func isValidSeasonNumber(n int) bool {
	return (n > 0 && n < 100) || (n >= 1900 && n <= 2099)
}

func normalizeSeparators(s string) string {
	// Dots and underscores separate words, except the dot inside a codec name (H.264, H.265) or
	// an audio layout (2.0, 5.1, 7.1).
	b := []byte(s)
	for i, c := range b {
		switch {
		case c == '_':
			b[i] = ' '
		case c == '.' && !isCodecDot(b, i) && !isAudioLayoutDot(b, i):
			b[i] = ' '
		case (c == 'h') && i+1 < len(b) && b[i+1] == '.' && isCodecDot(b, i+1):
			b[i] = 'H'
		}
	}
	return strings.TrimSpace(reSpaces.ReplaceAllString(string(b), " "))
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func isASCIILetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// isCodecDot reports whether the dot at i is the one in "H.264" or "H.265" standing as its own word.
func isCodecDot(b []byte, i int) bool {
	if i < 1 || i+3 >= len(b) || (b[i-1] != 'H' && b[i-1] != 'h') {
		return false
	}
	if i >= 2 && (isASCIILetter(b[i-2]) || isASCIIDigit(b[i-2])) {
		return false
	}
	if b[i+1] != '2' || b[i+2] != '6' || (b[i+3] != '4' && b[i+3] != '5') {
		return false
	}
	return i+4 >= len(b) || !isASCIIDigit(b[i+4])
}

// isAudioLayoutDot reports whether the dot at i is the one in an audio layout such as "5.1" or
// "DDP5.1". A longer number on either side (a year, "1080p") is not a layout.
func isAudioLayoutDot(b []byte, i int) bool {
	if i < 1 || i+1 >= len(b) {
		return false
	}
	front, back := b[i-1], b[i+1]
	if (front != '2' && front != '5' && front != '7') || (back != '0' && back != '1') {
		return false
	}
	if i >= 2 && isASCIIDigit(b[i-2]) {
		return false
	}
	return i+2 >= len(b) || !isASCIIDigit(b[i+2])
}

func cleanTitle(raw string) string {
	s := trimTitleEdges(raw)
	s = strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))
	if s == "" {
		return ""
	}
	if s == strings.ToLower(s) || (len(s) > 4 && s == strings.ToUpper(s)) {
		words := strings.Fields(strings.ToLower(s))
		for i, w := range words {
			first, size := utf8.DecodeRuneInString(w)
			if first != utf8.RuneError {
				words[i] = string(unicode.ToUpper(first)) + w[size:]
			}
		}
		s = strings.Join(words, " ")
	}
	return s
}

// trimTitleEdges trims separators and brackets from both ends but keeps a closing bracket that
// belongs to the title, so "The Office (US)" stays whole.
func trimTitleEdges(s string) string {
	const openers, closers = "([{", ")]}"
	for {
		t := strings.Trim(s, " \t-_.:")
		if t == "" {
			return t
		}
		first, last := t[0], t[len(t)-1]
		oi, ci := strings.IndexByte(openers, first), strings.IndexByte(closers, last)
		switch {
		case oi >= 0 && oi == ci && strings.Count(t, string(first)) == 1 && strings.Count(t, string(last)) == 1:
			t = t[1 : len(t)-1]
		case strings.IndexByte(openers, last) >= 0:
			t = t[:len(t)-1]
		case strings.IndexByte(closers, first) >= 0:
			t = t[1:]
		case ci >= 0 && strings.Count(t, string(openers[ci])) < strings.Count(t, string(last)):
			t = t[:len(t)-1]
		case oi >= 0 && strings.Count(t, string(closers[oi])) < strings.Count(t, string(first)):
			t = t[1:]
		default:
			return t
		}
		s = t
	}
}

// bareAbsoluteEpisode reads "Show - 1071.mkv" or "Show - 01 - Name.mkv" as an absolute-numbered episode
// when the folder names the same show, the file sits under an anime folder, or the number has 3-4 digits
// outside a movie folder.
func bareAbsoluteEpisode(work string, dirs []string, out *Parsed) bool {
	m := reBareAbsolute.FindStringSubmatch(strings.TrimSpace(work))
	if m == nil {
		return false
	}
	num, _ := strconv.Atoi(m[2])
	if num <= 0 || (num >= 1900 && num <= 2099) {
		return false
	}
	var year int
	title := cleanTitle(stripYearFromShow(normalizeSeparators(m[1]), &year))
	if title == "" {
		return false
	}
	inAnime, inMovies := false, false
	for _, d := range dirs {
		switch strings.ToLower(strings.TrimSpace(d)) {
		case "anime":
			inAnime = true
		case "movies", "films", "film", "movie":
			inMovies = true
		}
		if reSeasonDir.MatchString(strings.TrimSpace(d)) {
			return false
		}
	}
	dirYear := 0
	dirTitle := showTitleFromDirs(dirs, &dirYear)
	folderNamesShow := dirTitle != "" && sameMovieTitle(title, dirTitle)
	_, parentYear := parentTitleYear(dirs[len(dirs)-1])
	if !folderNamesShow && !inAnime && (len(m[2]) < 3 || inMovies || parentYear > 0) {
		return false
	}
	out.Kind = KindEpisode
	out.Title = title
	out.Year = year
	if out.Year == 0 && folderNamesShow {
		out.Year = dirYear
	}
	out.Season = 1
	out.Episode = num
	out.Absolute = num
	if m[3] != "" {
		if end, err := strconv.Atoi(m[3]); err == nil && end > num && end-num <= 60 {
			out.EpisodeEnd = end
		}
	}
	return true
}

// looksObfuscatedStem detects Usenet hash/UUID/random alphanumeric video filenames
// (e.g. "9f8e7d6c5b4a3210fedcba9876543210", "4c2f8a1e-9b3d-4e7a-8f1c-2d5e6a9b0c1d",
// "xK9mP2qR7vL4nW8jB5cT1yH6") without matching normal single-word or year titles.
func looksObfuscatedStem(stem string) bool {
	s := strings.TrimSpace(stem)
	if len(s) < 16 {
		return false
	}
	// Case A: hex / UUID hash (only hex digits + optional hyphens/underscores, >=16 hex chars, mixed digits & hex letters).
	hexChars, hexDigits, hexLetters := 0, 0, 0
	allHexLike := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			hexChars++
			hexDigits++
		case (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'):
			hexChars++
			hexLetters++
		case c == '-' || c == '_':
		default:
			allHexLike = false
		}
		if !allHexLike {
			break
		}
	}
	if allHexLike && hexChars >= 16 && hexDigits >= 2 && hexLetters >= 2 {
		return true
	}
	// Case B: single opaque alphanumeric token (no separators, >=18 chars, mixed letters + >=4 digits).
	if len(s) >= 18 && !strings.ContainsAny(s, " ._-()[]") {
		digits, letters := 0, 0
		allAlnum := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch {
			case c >= '0' && c <= '9':
				digits++
			case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
				letters++
			default:
				allAlnum = false
			}
			if !allAlnum {
				break
			}
		}
		if allAlnum && letters >= 4 && digits >= 4 {
			return true
		}
	}
	return false
}

// IsSeasonDirName reports whether a folder name is a season folder ("Season 01", "S1", "Specials").
func IsSeasonDirName(name string) bool {
	n := strings.TrimSpace(name)
	return reSeasonDir.MatchString(n) || strings.EqualFold(n, "specials")
}

// LooksObfuscatedStem reports whether a filename stem (without extension) looks like an
// obfuscated Usenet hash, UUID, or opaque random token rather than a human-readable title.
func LooksObfuscatedStem(stem string) bool {
	return looksObfuscatedStem(stem)
}

// ParseFilename extracts structured movie/episode metadata and quality slot hints from a media_dir-relative path.
// Pure function with no filesystem IO.
func ParseFilename(relPath string, sizeBytes int64) Parsed {
	slash := filepath.ToSlash(relPath)
	base := filepath.Base(slash)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	dirs := strings.Split(filepath.Dir(slash), "/")

	// Obfuscated Usenet filename recovery: fall back to parent release folder name when the
	// video filename is a random hash/UUID (e.g. "Show.S01E01.1080p/9f8e7d6c...10.mkv").
	if looksObfuscatedStem(stem) {
		if parent := nearestNonGenericDir(dirs); parent != "" && !reSeasonDir.MatchString(parent) && !looksObfuscatedStem(parent) {
			ext := filepath.Ext(base)
			if ext == "" {
				ext = ".mkv"
			}
			parentIdx := len(dirs) - 1
			for parentIdx >= 0 && strings.TrimSpace(dirs[parentIdx]) != parent {
				parentIdx--
			}
			var synthetic string
			if parentIdx > 0 {
				synthetic = strings.Join(dirs[:parentIdx], "/") + "/" + parent + ext
			} else {
				synthetic = parent + ext
			}
			if synthetic != slash {
				return ParseFilename(synthetic, sizeBytes)
			}
		}
	}

	sizeGB := float64(sizeBytes) / (1024 * 1024 * 1024)
	qual := decision.Parse(stem, sizeGB)

	out := Parsed{
		Kind:    KindMovie,
		Quality: qual,
	}

	// Extract embedded TMDB ID, strip external IDs ({imdb-...}, {tvdb-...}, [tmdb-...]),
	// and inherit {edition-...} tags from the filename or parent folder.
	work := stem
	if m := reTMDB.FindStringSubmatch(slash); len(m) == 4 {
		for _, g := range m[1:] {
			if g != "" {
				out.TMDBID, _ = strconv.ParseInt(g, 10, 64)
				break
			}
		}
		work = reTMDB.ReplaceAllString(work, " ")
	}
	work = reOtherExtID.ReplaceAllString(work, " ")
	if m := reEditionTag.FindStringSubmatch(work); len(m) == 2 {
		out.Edition = strings.TrimSpace(m[1])
		work = reEditionTag.ReplaceAllString(work, " ")
	} else if m := reEditionTag.FindStringSubmatch(slash); len(m) == 2 {
		out.Edition = strings.TrimSpace(m[1])
	}

	assignTitle := func(rawTitle string) {
		if strings.Contains(rawTitle, "|") {
			parts := strings.Split(rawTitle, "|")
			primary := ""
			var alts []string
			for _, part := range parts {
				c := cleanTitle(part)
				if c == "" {
					continue
				}
				if primary == "" {
					primary = c
				} else {
					alts = append(alts, c)
				}
			}
			out.Title = primary
			out.AltTitles = alts
			return
		}
		out.Title = cleanTitle(rawTitle)
	}

	// 1. Anime bracketed absolute: [SubsPlease] Frieren - 01 [1080p] or [Erai-raws] Show - 001 ~ 170
	// Skip when an explicit season range like "(Seasons 1 - 4 + Extras)" appears so multi-season packs aren't misread as single episodes.
	if !reSeasonRange.MatchString(work) {
		if m := reAnimeGrp.FindStringSubmatch(strings.TrimSpace(work)); len(m) == 5 {
			absNum, _ := strconv.Atoi(m[3])
			if absNum > 0 && !(absNum >= 1900 && absNum <= 2099) {
				out.Kind = KindEpisode
				rawTitle := cleanTitle(normalizeSeparators(m[2]))
				season := 1
				explicitSeason := false
				if sm := reAnimeSeason.FindStringSubmatchIndex(rawTitle); sm != nil {
					sub := reAnimeSeason.FindStringSubmatch(rawTitle)
					sStr := sub[1]
					if sStr == "" {
						sStr = sub[2]
					}
					if sNum, err := strconv.Atoi(sStr); err == nil && sNum > 0 && sNum < 100 {
						season = sNum
						explicitSeason = true
						rawTitle = strings.TrimSpace(rawTitle[:sm[0]])
					}
				}
				out.Title = rawTitle
				out.Season = season
				out.Episode = absNum
				// Only treat the episode number as absolute when no explicit season tag was present.
				if !explicitSeason {
					out.Absolute = absNum
				}
				if m[4] != "" {
					if endNum, err := strconv.Atoi(m[4]); err == nil && endNum > absNum && endNum-absNum <= 60 {
						out.EpisodeEnd = endNum
					}
				}
				finalizeQuality(&out)
				return out
			}
		}
	}

	norm := normalizeSeparators(work)
	normNoGroup := stripLeadingGroupTag(norm)

	if !reSxE.MatchString(normNoGroup) && !reSeasonWordEp.MatchString(normNoGroup) && !reSeasonRange.MatchString(normNoGroup) &&
		!reNxNN.MatchString(normNoGroup) && !reAirDate.MatchString(normNoGroup) && !reSeasonSingle.MatchString(normNoGroup) &&
		bareAbsoluteEpisode(work, dirs, &out) {
		finalizeQuality(&out)
		return out
	}

	// 2. Standard SxxExx / SxxExx-Exx / SxxExxEyyEzz / SxxExx.Eyy / S2024E05
	if loc := reSxE.FindStringSubmatchIndex(normNoGroup); loc != nil {
		sub := reSxE.FindStringSubmatch(normNoGroup)
		out.Kind = KindEpisode
		out.Season, _ = strconv.Atoi(sub[1])
		out.Episode, _ = strconv.Atoi(sub[2])
		if sub[3] != "" {
			maxEnd := out.Episode
			for _, em := range reSxEExtraEp.FindAllStringSubmatch(sub[3], -1) {
				end, _ := strconv.Atoi(em[1])
				if end > maxEnd && end-out.Episode <= 6 {
					maxEnd = end
				}
			}
			if maxEnd > out.Episode {
				out.EpisodeEnd = maxEnd
			}
		}
		titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
		assignTitle(stripYearFromShow(titlePart, &out.Year))
		if out.Title == "" {
			out.Title = showTitleFromDirs(dirs, &out.Year)
		} else {
			reconcileShowWithDirs(dirs, &out)
		}
		finalizeQuality(&out)
		return out
	}

	// 2a. Spelled-out Season/Episode: "Show Name - Season 1 Episode 5.mkv", "Show - Season 01 - Episode 05-06.mkv"
	if loc := reSeasonWordEp.FindStringSubmatchIndex(normNoGroup); loc != nil {
		sub := reSeasonWordEp.FindStringSubmatch(normNoGroup)
		sNum, _ := strconv.Atoi(sub[1])
		eNum, _ := strconv.Atoi(sub[2])
		if isValidSeasonNumber(sNum) && eNum > 0 && eNum < 10000 {
			out.Kind = KindEpisode
			out.Season = sNum
			out.Episode = eNum
			if sub[3] != "" {
				if eEnd, err := strconv.Atoi(sub[3]); err == nil && eEnd > eNum && eEnd-eNum <= 6 {
					out.EpisodeEnd = eEnd
				}
			}
			titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
			assignTitle(stripYearFromShow(titlePart, &out.Year))
			if out.Title == "" {
				out.Title = showTitleFromDirs(dirs, &out.Year)
			} else {
				reconcileShowWithDirs(dirs, &out)
			}
			finalizeQuality(&out)
			return out
		}
	}

	// 2b. Multi-season pack: "Black Clover (Seasons 1-4 + Extras)", "Show S01-S04", "Show Season 1-3"
	if loc := reSeasonRange.FindStringSubmatchIndex(normNoGroup); loc != nil {
		sub := reSeasonRange.FindStringSubmatch(normNoGroup)
		sStart, sEnd := 0, 0
		if sub[1] != "" && sub[2] != "" {
			sStart, _ = strconv.Atoi(sub[1])
			sEnd, _ = strconv.Atoi(sub[2])
		} else if sub[3] != "" && sub[4] != "" {
			sStart, _ = strconv.Atoi(sub[3])
			sEnd, _ = strconv.Atoi(sub[4])
		}
		if sStart > 0 && sEnd >= sStart && sEnd < 100 {
			out.Kind = KindEpisode
			out.Season = sStart
			out.SeasonEnd = sEnd
			out.IsSeasonPack = true
			titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
			assignTitle(stripYearFromShow(titlePart, &out.Year))
			if out.Title == "" {
				out.Title = showTitleFromDirs(dirs, &out.Year)
			} else {
				reconcileShowWithDirs(dirs, &out)
			}
			finalizeQuality(&out)
			return out
		}
	}

	// 2c. Single-season pack: "Show.S02.1080p.WEB-DL", "Show.S01.COMPLETE", or "Nova.Season.2024.1080p"
	if loc := reSeasonSingle.FindStringSubmatchIndex(normNoGroup); loc != nil && loc[0] > 0 {
		sub := reSeasonSingle.FindStringSubmatch(normNoGroup)
		sNum := 0
		if sub[1] != "" {
			sNum, _ = strconv.Atoi(sub[1])
		} else if sub[2] != "" {
			sNum, _ = strconv.Atoi(sub[2])
		}
		after := strings.TrimSpace(normNoGroup[loc[1]:])
		if isValidSeasonNumber(sNum) && (after == "" || reQualCut.MatchString(after) || reSeasonPackTrail.MatchString(after)) &&
			!seasonWordNamesMovieFolder(dirs, normNoGroup[:loc[1]], sNum) {
			out.Kind = KindEpisode
			out.Season = sNum
			out.IsSeasonPack = true
			titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
			assignTitle(stripYearFromShow(titlePart, &out.Year))
			if out.Title == "" {
				out.Title = showTitleFromDirs(dirs, &out.Year)
			} else {
				reconcileShowWithDirs(dirs, &out)
			}
			finalizeQuality(&out)
			return out
		}
	}

	// 3. NxNN (e.g. 1x02), explicitly rejecting resolutions like 1920x1080 (left < 100 and right < 1000)
	if loc := reNxNN.FindStringSubmatchIndex(normNoGroup); loc != nil {
		sub := reNxNN.FindStringSubmatch(normNoGroup)
		sNum, _ := strconv.Atoi(sub[1])
		eNum, _ := strconv.Atoi(sub[2])
		if sNum > 0 && sNum < 100 && eNum > 0 && eNum < 1000 {
			// Also ensure it isn't immediately preceded by digits (e.g., 1920x1080 won't match \b(\d{1,2})x)
			out.Kind = KindEpisode
			out.Season = sNum
			out.Episode = eNum
			titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
			assignTitle(stripYearFromShow(titlePart, &out.Year))
			if out.Title == "" {
				out.Title = showTitleFromDirs(dirs, &out.Year)
			} else {
				reconcileShowWithDirs(dirs, &out)
			}
			finalizeQuality(&out)
			return out
		}
	}

	// 3b. Season-pack folder layout with bare/Episode filename:
	// - Explicit season folder: "Show/Season 01/01.mkv", "Show/Season 2024/05.mkv", "Show/S01/E04-E05.mkv"
	// - Release-named single-season folder: "Severance.S01.1080p.WEB-DL/01.mkv", "Andor.Season.2.2160p/Episode 03.mkv"
	if len(dirs) > 0 {
		immDir := strings.TrimSpace(dirs[len(dirs)-1])
		seasonNum := -1
		folderTitle := ""
		folderYear := 0
		if sm := reSeasonDirNum.FindStringSubmatch(immDir); len(sm) == 2 {
			if sNum, serr := strconv.Atoi(sm[1]); serr == nil && (sNum == 0 || isValidSeasonNumber(sNum)) {
				seasonNum = sNum
			}
		} else if immDir != "" && immDir != "." && !strings.Contains(immDir, "/") {
			if dirParsed := ParseFilename(immDir+".mkv", 0); dirParsed.Kind == KindEpisode && dirParsed.IsSeasonPack && dirParsed.Season > 0 && dirParsed.SeasonEnd == 0 {
				seasonNum = dirParsed.Season
				folderTitle = dirParsed.Title
				folderYear = dirParsed.Year
			}
		}
		if seasonNum >= 0 {
			if em := reDirEpNum.FindStringSubmatch(normNoGroup); len(em) == 3 {
				eNum, eerr := strconv.Atoi(em[1])
				if eerr == nil && eNum > 0 && eNum < 10000 && !(eNum >= 1900 && eNum <= 2099) {
					out.Kind = KindEpisode
					out.Season = seasonNum
					out.Episode = eNum
					if em[2] != "" {
						if eEnd, endErr := strconv.Atoi(em[2]); endErr == nil && eEnd > eNum && eEnd-eNum <= 6 {
							out.EpisodeEnd = eEnd
						}
					}
					if folderTitle != "" {
						out.Title = folderTitle
						if out.Year == 0 && folderYear > 0 {
							out.Year = folderYear
						}
					} else {
						out.Title = showTitleFromDirs(dirs, &out.Year)
					}
					finalizeQuality(&out)
					return out
				}
			}
		}
	}

	// 3c. Daily / air-date TV episodes: "The.Daily.Show.2026.12.11.1080p.WEB-DL.mkv" or "Jeopardy.2026-12-11.mkv".
	if loc := reAirDate.FindStringSubmatchIndex(normNoGroup); loc != nil {
		sub := reAirDate.FindStringSubmatch(normNoGroup)
		yr, _ := strconv.Atoi(sub[1])
		mo, _ := strconv.Atoi(sub[2])
		dy, _ := strconv.Atoi(sub[3])
		maxYear := time.Now().UTC().Year() + 2
		if yr >= 1950 && yr <= maxYear {
			dt := time.Date(yr, time.Month(mo), dy, 0, 0, 0, 0, time.UTC)
			if dt.Year() == yr && int(dt.Month()) == mo && dt.Day() == dy {
				titlePart := strings.TrimSpace(normNoGroup[:loc[0]])
				resolvedTitle := ""
				if titlePart != "" {
					resolvedTitle = cleanTitle(stripYearFromShow(titlePart, &out.Year))
				}
				if resolvedTitle == "" {
					resolvedTitle = showTitleFromDirs(dirs, &out.Year)
				}
				if resolvedTitle != "" {
					out.Kind = KindEpisode
					out.AirDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, dy)
					if titlePart != "" {
						assignTitle(stripYearFromShow(titlePart, &out.Year))
					}
					if out.Title == "" {
						out.Title = resolvedTitle
					} else {
						reconcileShowWithDirs(dirs, &out)
					}
					finalizeQuality(&out)
					return out
				}
			}
		}
	}

	// 4. Movie parsing: cut at first quality token, then pick the LAST valid year before quality tokens
	prefix := normNoGroup
	if qLoc := reQualCut.FindStringIndex(normNoGroup); qLoc != nil && qLoc[0] > 0 {
		prefix = strings.TrimSpace(normNoGroup[:qLoc[0]])
		if end := titleYearEnd(normNoGroup, qLoc[0]); end > 0 {
			prefix = strings.TrimSpace(normNoGroup[:end])
		}
	}

	titleStr, yr := extractMovieTitleAndYear(prefix)
	if titleStr == "" || genericStems[strings.ToLower(titleStr)] {
		// Fall back to parent folder name (e.g. "Dune (2021)/movie.mkv")
		if parent := nearestNonGenericDir(dirs); parent != "" {
			pt, py := parentTitleYear(parent)
			if pt != "" {
				titleStr = pt
				if yr == 0 {
					yr = py
				}
			}
		}
	} else if parent := nearestNonGenericDir(dirs); parent != "" {
		// Reconcile with a "Title (Year)" movie folder when the filename alone is ambiguous:
		//   "300 (2006)/300.mkv"                         -> year 2006 (filename has no year)
		//   "Wonder Woman 1984 (2020)/Wonder.Woman.1984.mkv" -> title "Wonder Woman 1984", year 2020
		// Only applies when the folder names the same movie, so unrelated folders never override the file.
		if pt, py := parentTitleYear(parent); pt != "" && py > 0 {
			switch {
			case yr == 0 && sameMovieTitle(titleStr, pt):
				yr = py
			case yr > 0 && yr != py && sameMovieTitle(titleStr+" "+strconv.Itoa(yr), pt):
				titleStr = titleStr + " " + strconv.Itoa(yr)
				yr = py
			}
		}
	}

	if t := strings.TrimSpace(reTrailingBracketTag.ReplaceAllString(titleStr, "")); t != "" {
		titleStr = t
	}
	assignTitle(titleStr)
	out.Year = yr
	if out.Title == "" {
		out.Kind = KindUnknown
	}
	finalizeQuality(&out)
	return out
}

// reTrailingBracketTag matches a release tag in square brackets left at the end of a movie title
// ("Tears of Steel[SHORT] 2012").
var reTrailingBracketTag = regexp.MustCompile(`\s*\[[^\[\]]*\]?\s*$`)

// reHardQual matches the tokens that never belong to a title: resolutions, sources and codecs.
var reHardQual = regexp.MustCompile(`(?i)\b(2160p|1080p|1080i|720p|576p|480p|4k|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|web-dl|webdl|webrip|hdtv|x26[456]|h\.?26[456]|hevc|av1|vvc|hdr10\w*|hlg|dovi|truehd|ddp|eac3)\b`)

// reTrailingEdition matches an edition word left at the end of a title that has other words.
var reTrailingEdition = regexp.MustCompile(`(?i)^(.+?)[ -]+(?:remastered|extended|unrated|proper|repack|imax)$`)

// titleYearEnd handles names whose title itself contains a word that also marks quality
// ("The Final Cut 2004 720p", "Mr Hollands Opus 1995 1080p"). cut is where the first such word
// starts. When a release year follows it, with nothing but title words in between and the real
// quality tokens right after the year, the title runs up to that year; the position after the
// year is returned. Zero means the cut stands.
func titleYearEnd(name string, cut int) int {
	maxYear := time.Now().UTC().Year() + 2
	for _, loc := range reYearBare.FindAllStringSubmatchIndex(name, -1) {
		if loc[0] <= cut {
			continue
		}
		yr, _ := strconv.Atoi(name[loc[2]:loc[3]])
		if yr < 1900 || yr > maxYear {
			continue
		}
		if reHardQual.MatchString(name[:loc[0]]) {
			return 0
		}
		after := strings.TrimSpace(name[loc[1]:])
		if after == "" {
			return loc[1]
		}
		if q := reQualCut.FindStringIndex(after); q != nil && q[0] == 0 {
			return loc[1]
		}
	}
	return 0
}

func extractMovieTitleAndYear(prefix string) (string, int) {
	title, year := movieTitleAndYear(prefix)
	if m := reTrailingEdition.FindStringSubmatch(title); m != nil && year > 0 {
		title = strings.TrimSpace(m[1])
	}
	return title, year
}

func movieTitleAndYear(prefix string) (string, int) {
	maxYear := time.Now().UTC().Year() + 2
	// Parenthesized/bracketed year wins over bare year (e.g., "2001 A Space Odyssey (1968)", "Blade Runner 2049 (2017)", or "[2021] Dune")
	if locs := reYearParen.FindAllStringSubmatchIndex(prefix, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		yr, _ := strconv.Atoi(prefix[last[2]:last[3]])
		before := strings.TrimSpace(prefix[:last[0]])
		if before != "" {
			return before, yr
		}
		if after := strings.TrimSpace(strings.TrimLeft(prefix[last[1]:], " -_.:")); after != "" && yr >= 1900 && yr <= maxYear {
			return after, yr
		}
	}
	// Bare year: take the LAST year token ONLY if there is non-empty title text before it,
	// and avoid treating "Blade Runner - 2049" (future/title year > current+2) as release year.
	if locs := reYearBare.FindAllStringSubmatchIndex(prefix, -1); len(locs) > 0 {
		for i := len(locs) - 1; i >= 0; i-- {
			loc := locs[i]
			yr, _ := strconv.Atoi(prefix[loc[2]:loc[3]])
			before := strings.TrimSpace(strings.TrimRight(prefix[:loc[0]], " -"))
			if before != "" && yr >= 1900 && yr <= maxYear {
				return before, yr
			}
		}
	}
	return strings.TrimSpace(prefix), 0
}

// seasonWordNamesMovieFolder reports whether "Title Season N" is the movie named by the enclosing
// "Title (Year)" folder ("Open Season (2006)", "Open Season 2 (2008)") rather than a season pack.
func seasonWordNamesMovieFolder(dirs []string, through string, sNum int) bool {
	if len(dirs) == 0 {
		return false
	}
	title, year := parentTitleYear(dirs[len(dirs)-1])
	if title == "" || year == 0 {
		return false
	}
	if sameMovieTitle(through, title) {
		return true
	}
	num := strconv.Itoa(sNum)
	return sNum == year && strings.HasSuffix(through, num) && sameMovieTitle(strings.TrimSuffix(through, num), title)
}

// parentTitleYear parses a movie folder name like "Dune (2021) {tmdb-438631}" into ("Dune", 2021).
func parentTitleYear(dir string) (string, int) {
	pNorm := reTMDB.ReplaceAllString(dir, " ")
	pNorm = reOtherExtID.ReplaceAllString(pNorm, " ")
	pNorm = normalizeSeparators(reEditionTag.ReplaceAllString(pNorm, " "))
	if pLoc := reQualCut.FindStringIndex(pNorm); pLoc != nil && pLoc[0] > 0 {
		pNorm = strings.TrimSpace(pNorm[:pLoc[0]])
	}
	return extractMovieTitleAndYear(pNorm)
}

var latinDiacriticFold = strings.NewReplacer(
	"ä", "a", "ö", "o", "ü", "u", "Ä", "A", "Ö", "O", "Ü", "U",
	"é", "e", "è", "e", "ê", "e", "ë", "e", "ę", "e", "É", "E", "È", "E", "Ê", "E", "Ë", "E", "Ę", "E",
	"á", "a", "à", "a", "â", "a", "å", "a", "ã", "a", "ă", "a", "ą", "a",
	"Á", "A", "À", "A", "Â", "A", "Å", "A", "Ã", "A", "Ă", "A", "Ą", "A",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ı", "i", "Í", "I", "Ì", "I", "Î", "I", "Ï", "I", "İ", "I",
	"ó", "o", "ò", "o", "ô", "o", "ø", "o", "õ", "o", "ő", "o",
	"Ó", "O", "Ò", "O", "Ô", "O", "Ø", "O", "Õ", "O", "Ő", "O",
	"ú", "u", "ù", "u", "û", "u", "ů", "u", "ű", "u",
	"Ú", "U", "Ù", "U", "Û", "U", "Ů", "U", "Ű", "U",
	"ñ", "n", "ń", "n", "ň", "n", "Ñ", "N", "Ń", "N", "Ň", "N",
	"ç", "c", "ć", "c", "č", "c", "Ç", "C", "Ć", "C", "Č", "C",
	"ś", "s", "š", "s", "ş", "s", "ș", "s", "Ś", "S", "Š", "S", "Ş", "S", "Ș", "S",
	"ź", "z", "ż", "z", "ž", "z", "Ź", "Z", "Ż", "Z", "Ž", "Z",
	"ř", "r", "Ř", "R", "ě", "e", "Ě", "E", "ď", "d", "Ď", "D", "ť", "t", "ţ", "t", "ț", "t", "Ť", "T", "Ţ", "T", "Ț", "T",
	"ğ", "g", "Ğ", "G", "ý", "y", "ÿ", "y", "Ý", "Y",
	"ð", "d", "Ð", "D", "þ", "th", "Þ", "Th",
	"ß", "ss", "æ", "ae", "Æ", "Ae", "œ", "oe", "Œ", "Oe", "ł", "l", "Ł", "L",
)

// FoldLatinDiacritics folds precomposed Latin diacritics (including Nordic/Icelandic/Central-European/Turkish)
// to ASCII equivalents and strips Unicode combining nonspacing marks (NFD accents common on macOS APFS/HFS+).
func FoldLatinDiacritics(s string) string {
	s = latinDiacriticFold.Replace(s)
	hasCombining := false
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			hasCombining = true
			break
		}
	}
	if !hasCombining {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if !unicode.Is(unicode.Mn, r) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// sameMovieTitle compares two titles ignoring case, Latin diacritics (NFC and NFD),
// Unicode punctuation (e.g. "WALL·E", "Schindler’s List", "Spider–Man"), and spacing
// ("2001: A Space Odyssey" == "2001 - A Space Odyssey", "Amélie" == "Amelie").
func sameMovieTitle(a, b string) bool {
	fold := func(s string) string {
		var sb strings.Builder
		for _, r := range strings.ToLower(FoldLatinDiacritics(s)) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				sb.WriteRune(r)
			}
		}
		return sb.String()
	}
	fa, fb := fold(a), fold(b)
	return fa != "" && fa == fb
}

func stripYearFromShow(s string, yearOut *int) string {
	if locs := reYearParen.FindAllStringSubmatchIndex(s, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		yr, _ := strconv.Atoi(s[last[2]:last[3]])
		before := strings.TrimSpace(s[:last[0]])
		if before != "" {
			if *yearOut == 0 {
				*yearOut = yr
			}
			return before
		}
		if after := strings.TrimSpace(strings.TrimLeft(s[last[1]:], " -_.:")); after != "" {
			if *yearOut == 0 {
				*yearOut = yr
			}
			return after
		}
	}
	// Strip a trailing bare year (e.g. "Doctor Who 2005" before S01E01) only when preceded by title text.
	maxYear := time.Now().UTC().Year() + 2
	trimmed := strings.TrimSpace(s)
	if locs := reYearBare.FindAllStringSubmatchIndex(trimmed, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		if last[1] == len(trimmed) && last[0] > 0 {
			yr, _ := strconv.Atoi(trimmed[last[2]:last[3]])
			before := strings.TrimSpace(strings.TrimRight(trimmed[:last[0]], " -"))
			if before != "" && yr >= 1950 && yr <= maxYear {
				if *yearOut == 0 {
					*yearOut = yr
				}
				return before
			}
		}
	}
	return s
}

func showTitleFromDirs(dirs []string, yearOut *int) string {
	specialsDir := ""
	for i := len(dirs) - 1; i >= 0; i-- {
		d := strings.TrimSpace(dirs[i])
		if d == "" || d == "." || reSeasonDir.MatchString(d) {
			continue
		}
		// "Show (Year)/Specials/..." is the season 0 folder of the series above it.
		if i == len(dirs)-1 && strings.EqualFold(d, "specials") {
			specialsDir = d
			continue
		}
		low := strings.ToLower(d)
		if low == "tv" || low == "shows" || low == "series" || low == "anime" || low == "movies" {
			continue
		}
		norm := reTMDB.ReplaceAllString(d, " ")
		norm = reOtherExtID.ReplaceAllString(norm, " ")
		norm = normalizeSeparators(reEditionTag.ReplaceAllString(norm, " "))
		return cleanTitle(stripYearFromShow(norm, yearOut))
	}
	return specialsDir
}

// reconcileShowWithDirs reconciles a parsed TV episode title/year with a "Show Name (Year)" parent
// folder: restores year-like title suffixes (e.g. "TV/Space 1999 (1975)/Season 01/Space.1999.S01E01.mkv"
// -> title="Space 1999", year=1975) and fills missing show years (e.g. "TV/1923 (2022)/Season 01/1923.S01E01.mkv"
// -> title="1923", year=2022) without overriding unrelated folder names.
func reconcileShowWithDirs(dirs []string, out *Parsed) {
	if out == nil || out.Title == "" || len(dirs) == 0 {
		return
	}
	dirYear := 0
	dirTitle := showTitleFromDirs(dirs, &dirYear)
	if dirTitle == "" || dirYear <= 0 {
		return
	}
	switch {
	case out.Year == 0 && sameMovieTitle(out.Title, dirTitle):
		out.Year = dirYear
	case out.Year > 0 && out.Year != dirYear && sameMovieTitle(out.Title+" "+strconv.Itoa(out.Year), dirTitle):
		out.Title = out.Title + " " + strconv.Itoa(out.Year)
		out.Year = dirYear
	}
}

func nearestNonGenericDir(dirs []string) string {
	for i := len(dirs) - 1; i >= 0; i-- {
		d := strings.TrimSpace(dirs[i])
		low := strings.ToLower(d)
		if d == "" || d == "." || low == "movies" || low == "films" || low == "media" || low == "video" {
			continue
		}
		return d
	}
	return ""
}

func finalizeQuality(p *Parsed) {
	res := p.Quality.Resolution
	src := strings.ToUpper(p.Quality.Source)
	switch p.Quality.Source {
	case "remux":
		src = "Remux"
	case "bluray":
		src = "BluRay"
	case "web-dl":
		src = "WEB-DL"
	case "webrip":
		src = "WEBRip"
	case "hdtv":
		src = "HDTV"
	case "unknown", "":
		src = ""
	}
	if res != "" && res != "unknown" {
		if src != "" {
			p.SlotLabel = fmt.Sprintf("%s %s", res, src)
		} else {
			p.SlotLabel = res
		}
	} else if src != "" {
		p.SlotLabel = src
	} else {
		p.SlotLabel = "Imported"
	}

	p.Profile = decision.DefaultProfileID
	for _, prof := range decision.BuiltinProfiles() {
		if prof.PreferredRes != "" && prof.PreferredRes == res {
			p.Profile = prof.ID
			break
		}
	}
}
