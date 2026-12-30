package hunt

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/scanner"
)

// TargetIdentity carries the expected movie or episode identity used to reject wrong-title,
// wrong-year, or wrong-episode search results before ranking or auto-grabbing.
type TargetIdentity struct {
	Kind         TargetKind
	Title        string
	Year         int
	Edition      string
	Season       int
	Episode      int
	SceneSeason  int
	SceneEpisode int
	Absolute     int
	AirDate      string
}

var (
	germanFold = strings.NewReplacer(
		"ä", "ae", "ö", "oe", "ü", "ue",
		"Ä", "Ae", "Ö", "Oe", "Ü", "Ue",
		"ß", "ss",
	)
	altTitleSplitRe = regexp.MustCompile(`\s+[|/]\s+`)
	parenYearRe     = regexp.MustCompile(`\s*\((?:19|20)\d{2}\)\s*`)
	ignorableWords  = map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "us": true, "uk": true,
	}
)

func foldDiacritics(s string) string {
	return scanner.FoldLatinDiacritics(s)
}

func isDisambigYear(tok string) bool {
	if len(tok) != 4 {
		return false
	}
	y, err := strconv.Atoi(tok)
	if err != nil {
		return false
	}
	// Disambiguating release/series years sit in 1900..2035; sci-fi sequel numbers like 2049 stay distinguishing.
	return y >= 1900 && y <= 2035
}

func hasFourDigitYear(toks []string) bool {
	for _, t := range toks {
		if len(t) == 4 {
			if y, err := strconv.Atoi(t); err == nil && y >= 1900 && y <= 2099 {
				return true
			}
		}
	}
	return false
}

func normalizeTokens(s string, dropDisambigYears bool) []string {
	s = strings.NewReplacer("'", "", "’", "", "ʼ", "", "&", " and ").Replace(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			// Skip NFD combining diacritical marks so macOS decomposed accents never split words into two tokens.
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	raw := strings.Fields(b.String())
	out := make([]string, 0, len(raw))
	acr := ""
	flush := func() {
		if acr == "" {
			return
		}
		if utf8.RuneCountInString(acr) == 1 && ignorableWords[acr] {
			acr = ""
			return
		}
		out = append(out, acr)
		acr = ""
	}
	for _, tok := range raw {
		if tok == "" {
			continue
		}
		if utf8.RuneCountInString(tok) == 1 {
			r, _ := utf8.DecodeRuneInString(tok)
			if unicode.IsLetter(r) {
				acr += tok
				continue
			}
		}
		flush()
		if ignorableWords[tok] {
			continue
		}
		if dropDisambigYears && isDisambigYear(tok) {
			continue
		}
		out = append(out, tok)
	}
	flush()
	// Keep whole-title years or article-only titles (e.g., "1917", "2012", "The") intact.
	if len(out) == 0 {
		return raw
	}
	return normalizeSequelTokens(out)
}

var (
	sequelPrefixWords = map[string]bool{
		"part": true, "pt": true, "chapter": true, "vol": true, "volume": true, "book": true, "episode": true,
	}
	sequelWordToDigit = map[string]string{
		"one": "1", "i": "1",
		"two": "2", "ii": "2",
		"three": "3", "iii": "3",
		"four": "4", "iv": "4",
		"five": "5", "v": "5",
		"six": "6", "vi": "6",
		"seven": "7", "vii": "7",
		"eight": "8", "viii": "8",
		"nine": "9", "ix": "9",
		"ten": "10", "x": "10",
	}
	trailingRomanToDigit = map[string]string{
		"ii": "2", "iii": "3", "iv": "4", "vi": "6", "vii": "7", "viii": "8", "ix": "9",
	}
)

// normalizeSequelTokens canonicalizes sequel numerals so "Dune: Part Two" matches "Dune.Part.2"
// and "Dune.Part.II", and "Rocky II" matches "Rocky 2", without altering standalone "I"/"V"/"X".
func normalizeSequelTokens(toks []string) []string {
	for i := 0; i < len(toks); i++ {
		if i > 0 && sequelPrefixWords[toks[i-1]] {
			if d, ok := sequelWordToDigit[toks[i]]; ok {
				toks[i] = d
			}
			continue
		}
		if i > 0 && i == len(toks)-1 {
			if d, ok := trailingRomanToDigit[toks[i]]; ok {
				toks[i] = d
			}
		}
	}
	return toks
}

func titleVariants(s string) []string {
	parts := altTitleSplitRe.Split(s, -1)
	seen := map[string]bool{}
	out := make([]string, 0, len(parts)*3)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, p := range parts {
		add(p)
		add(foldDiacritics(p))
		add(germanFold.Replace(p))
		if stripped := strings.TrimSpace(parenYearRe.ReplaceAllString(p, " ")); stripped != "" && stripped != p {
			add(stripped)
			add(foldDiacritics(stripped))
			add(germanFold.Replace(stripped))
		}
	}
	return out
}

func titlesMatch(targetTitle string, parsedTitle string, altTitles []string) bool {
	tVariants := titleVariants(targetTitle)
	if len(tVariants) == 0 {
		return true
	}

	targetKeys := make([]string, 0, len(tVariants))
	targetHasYear := false
	for _, tv := range tVariants {
		toks := normalizeTokens(tv, false)
		if len(toks) == 0 {
			continue
		}
		if hasFourDigitYear(toks) {
			targetHasYear = true
		}
		targetKeys = append(targetKeys, strings.Join(toks, " "))
	}
	if len(targetKeys) == 0 {
		return true
	}

	matchesAnyTarget := func(candKey string) bool {
		if candKey == "" {
			return false
		}
		for _, tk := range targetKeys {
			if tk == candKey {
				return true
			}
		}
		return false
	}

	checkOne := func(cand string) bool {
		for _, cv := range titleVariants(cand) {
			toks := normalizeTokens(cv, false)
			if matchesAnyTarget(strings.Join(toks, " ")) {
				return true
			}
			// Allow trailing/disambiguating release year (e.g., "Doctor Who 2005" -> "Doctor Who")
			// only when the target title itself does not carry a distinguishing year.
			if !targetHasYear {
				toksNoYear := normalizeTokens(cv, true)
				if matchesAnyTarget(strings.Join(toksNoYear, " ")) {
					return true
				}
			}
		}
		return false
	}

	if checkOne(parsedTitle) {
		return true
	}
	for _, alt := range altTitles {
		if checkOne(alt) {
			return true
		}
	}
	return false
}

// yearsDiffer reports whether both years are known and more than one year apart.
func yearsDiffer(want, got int) bool {
	if want <= 0 || got <= 0 {
		return false
	}
	diff := got - want
	return diff < -1 || diff > 1
}

// yearIsPartOfTitle reports whether the year the parser split off actually belongs to the wanted title
// ("Space.1999.S01E01" for "Space: 1999", "Wonder.Woman.1984.2160p" for "Wonder Woman 1984").
func yearIsPartOfTitle(targetTitle string, p scanner.Parsed) bool {
	if p.Year <= 0 || p.Title == "" || !hasFourDigitYear(normalizeTokens(targetTitle, false)) {
		return false
	}
	return titlesMatch(targetTitle, p.Title+" "+strconv.Itoa(p.Year), nil)
}

// countryTag returns the trailing "us" or "uk" that tells same-named series apart ("The Office (US)").
func countryTag(title string) string {
	w := titleWords(parenYearRe.ReplaceAllString(title, " "))
	if len(w) < 2 {
		return ""
	}
	if last := w[len(w)-1]; last == "us" || last == "uk" {
		return last
	}
	return ""
}

func titleWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(foldDiacritics(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// parseAfterTitle parses only what follows the wanted title, so a movie named like a season
// ("Open Season 2") is not read as a season pack. ok is false when the release does not start with the title.
func parseAfterTitle(release, title string) (scanner.Parsed, bool) {
	rel, want := titleWords(release), titleWords(title)
	if len(want) == 0 || len(rel) <= len(want) {
		return scanner.Parsed{}, false
	}
	for i, w := range want {
		if rel[i] != w {
			return scanner.Parsed{}, false
		}
	}
	p := scanner.ParseFilename("x."+strings.Join(rel[len(want):], ".")+".mkv", 0)
	if p.Kind != scanner.KindEpisode && !strings.EqualFold(p.Title, "x") {
		return scanner.Parsed{}, false
	}
	p.Title, p.AltTitles = title, nil
	return p, true
}

// MatchIdentity verifies that a release title returned by an indexer actually matches the requested
// movie (title + year) or episode (series title + canonical/scene/absolute episode or season pack).
// Returns (true, "") on match or (false, plain-English rejection reason) on mismatch.
func isCustomEditionRequired(slotEdition string) bool {
	ed := strings.ToLower(strings.TrimSpace(slotEdition))
	return ed != "" && ed != "standard"
}

func normalizeEditionKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer("'", "", "’", "", "ʼ", "", "-", " ", ".", " ", "_", " ").Replace(s)
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	switch joined {
	case "standard":
		return "standard"
	case "director cut", "directors cut":
		return "directors cut"
	case "imax enhanced":
		return "imax enhanced"
	case "imax":
		return "imax"
	case "open matte":
		return "open matte"
	case "final cut":
		return "final cut"
	case "ultimate cut", "ultimate edition":
		return "ultimate cut"
	case "special edition":
		return "special edition"
	case "collector edition", "collectors edition":
		return "collectors edition"
	case "criterion", "criterion collection":
		return "criterion"
	case "extended", "extended cut", "extended edition":
		return "extended"
	case "unrated", "unrated cut", "unrated edition":
		return "unrated"
	case "uncut":
		return "uncut"
	case "theatrical", "theatrical cut", "theatrical edition":
		return "theatrical"
	case "remastered":
		return "remastered"
	default:
		return joined
	}
}

var knownDecisionEditions = map[string]bool{
	"directors cut":      true,
	"imax enhanced":      true,
	"imax":               true,
	"open matte":         true,
	"final cut":          true,
	"ultimate cut":       true,
	"special edition":    true,
	"collectors edition": true,
	"criterion":          true,
	"extended":           true,
	"unrated":            true,
	"uncut":              true,
	"theatrical":         true,
	"remastered":         true,
}

func editionMatches(slotEdition, parsedEdition, releaseTitle string) bool {
	if !isCustomEditionRequired(slotEdition) {
		return true
	}
	want := normalizeEditionKey(slotEdition)
	got := normalizeEditionKey(parsedEdition)
	if want == got {
		return true
	}
	if want == "imax" && got == "imax enhanced" {
		return true
	}
	if knownDecisionEditions[want] {
		return false
	}
	// Custom user edition label not in the built-in parser: require its normalized words in the release title.
	hay := " " + normalizeEditionKey(releaseTitle) + " "
	return strings.Contains(hay, " "+want+" ")
}

func MatchIdentity(releaseTitle string, tgt TargetIdentity) (bool, string) {
	if strings.TrimSpace(tgt.Title) == "" {
		return true, ""
	}
	// Preserve " / " alternative-title separators as " | " while replacing bare "/" and "\" so
	// titles like "Face/Off (1997)" and "Fahrenheit 9/11" are not truncated by filepath.Base.
	safeRel := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(releaseTitle)
	p := scanner.ParseFilename(safeRel+".mkv", 0)

	if tgt.Kind == TargetMovieSlot {
		if p.Kind == scanner.KindEpisode {
			mp, ok := parseAfterTitle(safeRel, tgt.Title)
			if !ok || mp.Kind == scanner.KindEpisode {
				return false, fmt.Sprintf("release appears to be a TV episode (S%02dE%02d), not movie %q", p.Season, p.Episode, tgt.Title)
			}
			p = mp
		}
		if yearIsPartOfTitle(tgt.Title, p) {
			return true, ""
		}
		if yearsDiffer(tgt.Year, p.Year) {
			return false, fmt.Sprintf("release year %d does not match %q (%d)", p.Year, tgt.Title, tgt.Year)
		}
		if strings.TrimSpace(p.Title) == "" {
			return false, fmt.Sprintf("release names no movie title matching %q", tgt.Title)
		}
		if !titlesMatch(tgt.Title, p.Title, p.AltTitles) {
			return false, fmt.Sprintf("release title %q does not match %q", p.Title, tgt.Title)
		}
		return true, ""
	}

	if tgt.Kind == TargetEpisode {
		if !yearIsPartOfTitle(tgt.Title, p) {
			if strings.TrimSpace(p.Title) == "" {
				return false, fmt.Sprintf("release names no series matching %q", tgt.Title)
			}
			if !titlesMatch(tgt.Title, p.Title, p.AltTitles) {
				return false, fmt.Sprintf("release series %q does not match %q", p.Title, tgt.Title)
			}
			if want, got := countryTag(tgt.Title), countryTag(p.Title); want != "" && got != "" && want != got {
				return false, fmt.Sprintf("release is the %s series, not %q", strings.ToUpper(got), tgt.Title)
			}
			// Reboots share a title ("Doctor Who" 1963 / 2005); a release that names a year must name ours.
			if yearsDiffer(tgt.Year, p.Year) {
				return false, fmt.Sprintf("release is for the %d series, not %q (%d)", p.Year, tgt.Title, tgt.Year)
			}
		}
		if p.Kind != scanner.KindEpisode {
			return false, fmt.Sprintf("release has no episode or season marker matching S%02dE%02d", tgt.Season, tgt.Episode)
		}
		// Match season pack containing target season
		if p.IsSeasonPack {
			endS := p.SeasonEnd
			if endS == 0 {
				endS = p.Season
			}
			if (tgt.Season >= p.Season && tgt.Season <= endS) ||
				(tgt.SceneSeason > 0 && tgt.SceneSeason >= p.Season && tgt.SceneSeason <= endS) {
				return true, ""
			}
			return false, fmt.Sprintf("season pack S%02d does not cover requested S%02dE%02d", p.Season, tgt.Season, tgt.Episode)
		}
		// Reject huge multi-episode anime batch packs (e.g. 001 ~ 170) when hunting a single episode.
		if p.EpisodeEnd > p.Episode && (p.EpisodeEnd-p.Episode) > 6 {
			return false, fmt.Sprintf("batch range %d-%d is too wide for single episode S%02dE%02d", p.Episode, p.EpisodeEnd, tgt.Season, tgt.Episode)
		}
		// When a release is numbered purely by anime absolute episode (e.g. "[Grp] Show - 05") and target
		// carries an absolute number, compare absolute numbers first so S01E<abs> does not collide with S01E05.
		// A release with an explicit later season ("Show S2 - 05") numbers episodes within that season.
		if p.Absolute > 0 && tgt.Absolute > 0 && p.Season <= 1 {
			if p.Absolute == tgt.Absolute || (p.EpisodeEnd > p.Absolute && tgt.Absolute >= p.Absolute && tgt.Absolute <= p.EpisodeEnd) {
				return true, ""
			}
			return false, fmt.Sprintf("absolute episode %d does not match requested %d", p.Absolute, tgt.Absolute)
		}
		// Match daily / air-date episodes (e.g. "The.Daily.Show.2026.12.11.1080p.WEB-DL")
		if p.AirDate != "" {
			if tgt.AirDate != "" {
				if p.AirDate == tgt.AirDate {
					return true, ""
				}
				return false, fmt.Sprintf("release air date %s does not match requested %s", p.AirDate, tgt.AirDate)
			}
			return false, fmt.Sprintf("daily release date %s cannot match episode S%02dE%02d without an air date", p.AirDate, tgt.Season, tgt.Episode)
		}
		// Match single or multi-episode range (canonical or scene)
		epMatches := func(wantS, wantE int) bool {
			if wantE <= 0 {
				return false
			}
			if p.Season != wantS {
				return false
			}
			if p.Episode == wantE {
				return true
			}
			if p.EpisodeEnd > p.Episode && wantE >= p.Episode && wantE <= p.EpisodeEnd {
				return true
			}
			return false
		}
		// Season 0 is a real season (specials) for the canonical number but means "unset" for scene numbering.
		if epMatches(tgt.Season, tgt.Episode) || (tgt.SceneSeason > 0 && epMatches(tgt.SceneSeason, tgt.SceneEpisode)) {
			return true, ""
		}
		return false, fmt.Sprintf("release episode S%02dE%02d does not match requested S%02dE%02d", p.Season, p.Episode, tgt.Season, tgt.Episode)
	}

	return true, ""
}
