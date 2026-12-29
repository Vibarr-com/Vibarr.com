package importer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

var subtitleExts = map[string]bool{
	".srt": true, ".vtt": true, ".ass": true, ".ssa": true, ".sub": true, ".idx": true, ".sup": true,
}

const (
	maxSidecarSubtitles   = 20
	maxSubtitleScanBudget = 500
	maxSubtitleBytes      = 32 << 20 // 32 MiB cap per subtitle file (accommodates Blu-ray PGS .sup)
)

var subLangAliases = map[string]string{
	"en": "en", "eng": "en", "english": "en",
	"es": "es", "spa": "es", "esp": "es", "spanish": "es", "espanol": "es", "latino": "es",
	"fr": "fr", "fre": "fr", "fra": "fr", "french": "fr", "francais": "fr",
	"de": "de", "ger": "de", "deu": "de", "german": "de", "deutsch": "de",
	"pt": "pt", "por": "pt", "portuguese": "pt", "pt-br": "pt-BR", "ptbr": "pt-BR", "brazilian": "pt-BR", "pob": "pt-BR",
	"it": "it", "ita": "it", "italian": "it",
	"nl": "nl", "dut": "nl", "nld": "nl", "dutch": "nl",
	"ja": "ja", "jpn": "ja", "japanese": "ja",
	"zh": "zh", "chi": "zh", "zho": "zh", "chinese": "zh", "chs": "zh-Hans", "cht": "zh-Hant",
	"hin": "hi", "hindi": "hi",
	"ko": "ko", "kor": "ko", "korean": "ko",
	"ru": "ru", "rus": "ru", "russian": "ru",
	"ar": "ar", "ara": "ar", "arabic": "ar",
	"pl": "pl", "pol": "pl", "polish": "pl",
	"sv": "sv", "swe": "sv", "swedish": "sv",
	"no": "no", "nor": "no", "norwegian": "no", "nb": "no", "nob": "no", "nn": "no", "nno": "no",
	"da": "da", "dan": "da", "danish": "da",
	"fi": "fi", "fin": "fi", "finnish": "fi",
	"cs": "cs", "cze": "cs", "ces": "cs", "czech": "cs",
	"hu": "hu", "hun": "hu", "hungarian": "hu",
	"ro": "ro", "rum": "ro", "ron": "ro", "romanian": "ro",
	"tr": "tr", "tur": "tr", "turkish": "tr",
	"el": "el", "gre": "el", "ell": "el", "greek": "el",
	"he": "he", "heb": "he", "hebrew": "he",
	"uk": "uk", "ukr": "uk", "ukrainian": "uk",
	"vi": "vi", "vie": "vi", "vietnamese": "vi",
	"th": "th", "tha": "th", "thai": "th",
	"id": "id", "ind": "id", "indonesian": "id",
	"bg": "bg", "bul": "bg", "bulgarian": "bg",
	"hr": "hr", "hrv": "hr", "croatian": "hr",
	"sk": "sk", "slo": "sk", "slk": "sk", "slovak": "sk",
}

var reSubtitleTechCut = regexp.MustCompile(`(?i)(?:^|[ ._-])(?:S\d{1,2}[ ._-]?E\d{1,4}(?:(?:-[Ee]?|[ ._-]?[Ee])\d{1,4})*|\d{1,2}x\d{2,3}|(?:19|20)\d{2}[ ._-](?:0[1-9]|1[0-2])[ ._-](?:0[1-9]|[12]\d|3[01])|(?:19|20)\d{2}|2160p|1080p|1080i|720p|576p|480p|4k|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|web-dl|webdl|webrip|hdtv|x264|x265|h264|h265|h\.264|h\.265|hevc|av1|hdr|hdr10|hdr10p|hdr10plus|hlg|dovi|ddp\d?(?:\.\d)?|eac3|truehd|atmos|dts(?:-hd)?|flac|opus|aac|proper|repack\d?)(?:$|[ ._-])`)

// subtitleSuffixFromFullStem strips the leading movie/show title and release metadata up through
// the last SxxExx / year / resolution / codec token so title words like "It", "No", "French", or "Hi"
// (e.g. "It.Always.Sunny.S01E01.1080p.WEB-DL.en.srt") are never mistaken for subtitle language codes.
func subtitleSuffixFromFullStem(stem string) string {
	locs := reSubtitleTechCut.FindAllStringIndex(stem, -1)
	if len(locs) == 0 {
		return stem
	}
	last := locs[len(locs)-1]
	return strings.TrimLeft(stem[last[1]:], "._- ")
}

// normalizeSubtitleTag converts raw sidecar tags (e.g. "2_English", "eng.forced", "3_Spanish_SDH")
// into Plex/Jellyfin/Kodi-friendly ISO-639-1 suffixes ("en", "en.forced", "es.sdh").
func normalizeSubtitleTag(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	parts := strings.FieldsFunc(strings.ToLower(cleaned), func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == ' ' || r == '(' || r == ')' || r == '[' || r == ']'
	})
	lang := ""
	sawHI := false
	var mods []string
	seenMod := map[string]bool{}
	addMod := func(m string) {
		if !seenMod[m] {
			seenMod[m] = true
			mods = append(mods, m)
		}
	}
	for i := 0; i < len(parts); i++ {
		tok := parts[i]
		if tok == "" {
			continue
		}
		// Skip pure numeric track indices like "2" in "2_English.srt"
		allDigits := true
		for j := 0; j < len(tok); j++ {
			if tok[j] < '0' || tok[j] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			continue
		}
		// Check two-token regional language pairs (e.g. pt-BR, es-419, fr-CA, en-US, zh-Hant, zh-Hans)
		if lang == "" && i+1 < len(parts) {
			next := parts[i+1]
			if (tok == "pt" || tok == "por" || tok == "portuguese") && (next == "br" || next == "brazil" || next == "brazilian") {
				lang = "pt-BR"
				i++
				continue
			}
			if (tok == "es" || tok == "spa" || tok == "spanish") && (next == "419" || next == "la" || next == "mx" || next == "latam") {
				lang = "es-419"
				i++
				continue
			}
			if (tok == "fr" || tok == "fre" || tok == "fra" || tok == "french") && (next == "ca" || next == "canadian") {
				lang = "fr-CA"
				i++
				continue
			}
			if (tok == "en" || tok == "eng" || tok == "english") && (next == "us" || next == "gb" || next == "uk") {
				lang = "en"
				i++
				continue
			}
			if (tok == "zh" || tok == "chi" || tok == "zho") && (next == "hant" || next == "tw" || next == "hk" || next == "cht" || next == "traditional") {
				lang = "zh-Hant"
				i++
				continue
			}
			if (tok == "zh" || tok == "chi" || tok == "zho") && (next == "hans" || next == "cn" || next == "chs" || next == "simplified") {
				lang = "zh-Hans"
				i++
				continue
			}
		}
		if iso, ok := subLangAliases[tok]; ok && lang == "" {
			lang = iso
			continue
		}
		// Defer "hi" ambiguity: "HI_English.srt" / "English_HI.srt" means Hearing Impaired (en.sdh),
		// whereas standalone "3_HI.srt" (with no other language token) means Hindi (hi).
		if tok == "hi" {
			sawHI = true
			continue
		}
		switch tok {
		case "forced", "foreign":
			addMod("forced")
		case "sdh", "cc":
			addMod("sdh")
		case "default":
			addMod("default")
		}
	}
	if sawHI {
		if lang != "" {
			addMod("sdh")
		} else {
			lang = "hi"
		}
	}
	if lang != "" {
		if len(mods) > 0 {
			return lang + "." + strings.Join(mods, ".")
		}
		return lang
	}
	if len(mods) > 0 {
		return strings.Join(mods, ".")
	}
	safe := SafeName(cleaned)
	if safe == "" || safe == "Untitled" || len(safe) > 12 || strings.ContainsAny(safe, " \t") {
		return ""
	}
	return safe
}

var subtitleTagWords = map[string]bool{
	"forced": true, "foreign": true, "sdh": true, "cc": true, "hi": true, "default": true,
	"br": true, "brazil": true, "419": true, "la": true, "mx": true, "latam": true, "ca": true, "canadian": true,
	"us": true, "gb": true, "uk": true, "hant": true, "hans": true, "tw": true, "hk": true, "cn": true,
	"simplified": true, "traditional": true,
}

// languageOnlySubtitleTag returns the normalized tag of a subtitle whose whole name is a language
// with optional track number and forced/SDH marks, or "" for any other name.
func languageOnlySubtitleTag(stem string) string {
	parts := strings.FieldsFunc(strings.ToLower(stem), func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == ' ' || r == '(' || r == ')' || r == '[' || r == ']'
	})
	hasLang := false
	for _, p := range parts {
		if _, ok := subLangAliases[p]; ok {
			hasLang = true
			continue
		}
		if subtitleTagWords[p] || strings.Trim(p, "0123456789") == "" {
			continue
		}
		return ""
	}
	if !hasLang {
		return ""
	}
	return normalizeSubtitleTag(stem)
}

// importSidecarSubtitles copies/hardlinks sidecar subtitle files alongside the imported video,
// scanning both root and nested Subs/<VideoStem>/ directories, normalizing language/forced/sdh tags
// for Plex/Jellyfin, matching season-pack episodes accurately, and NEVER overwriting existing files.
func importSidecarSubtitles(ctx context.Context, mediaRoot, videoPath, dstAbs string, lowDisk bool) int {
	srcDir := filepath.Dir(videoPath)
	srcDirBaseLow := strings.ToLower(filepath.Base(srcDir))
	vidBase := filepath.Base(videoPath)
	vidStem := strings.TrimSuffix(vidBase, filepath.Ext(vidBase))
	vidStemLow := strings.ToLower(vidStem)
	// Include parent release folder so obfuscated Usenet video filenames (e.g. "Show.S01E02.1080p/9f8e...10.mkv")
	// still resolve their episode identity for sidecar subtitle matching.
	vidParsed := scanner.ParseFilename(filepath.Join(filepath.Base(srcDir), vidBase), 0)

	dstDir := filepath.Dir(dstAbs)
	dstBase := filepath.Base(dstAbs)
	dstStem := strings.TrimSuffix(dstBase, filepath.Ext(dstBase))

	type subCandidate struct {
		path     string
		inSubDir bool
		forVideo bool // came from a Subs/<VideoStem>/ directory specifically for this video
		name     string
	}
	candidates := []subCandidate{}

	collectDir := func(dir string, inSub, forVideo bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if len(candidates) >= maxSubtitleScanBudget {
				return
			}
			if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			if !subtitleExts[ext] {
				continue
			}
			full := filepath.Join(dir, name)
			fi, err := os.Lstat(full)
			if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxSubtitleBytes {
				continue
			}
			candidates = append(candidates, subCandidate{path: full, inSubDir: inSub, forVideo: forVideo, name: name})
		}
	}

	// Detect whether srcDir holds a single non-sample video (standard single-episode / movie release)
	// vs multiple videos (season pack), so bare "Subs/2_English.srt" files import for single-episode
	// downloads without ever leaking across episodes inside a multi-video season pack.
	singleVideoDir := true
	if rootEntries, err := os.ReadDir(srcDir); err == nil {
		videoCount := 0
		for _, re := range rootEntries {
			if re.IsDir() || re.Type()&os.ModeSymlink != 0 || strings.HasPrefix(re.Name(), ".") {
				continue
			}
			if !player.IsVideoExt(filepath.Ext(re.Name())) {
				continue
			}
			if skip, _ := scanner.IsSampleOrExtraPath(re.Name(), false); skip {
				continue
			}
			videoCount++
			if videoCount > 1 {
				singleVideoDir = false
				break
			}
		}
	}

	collectDir(srcDir, false, false)
	var seenSubDirs []os.FileInfo
	for _, subDirName := range []string{"Subs", "subs", "Subtitles", "subtitles"} {
		subDir := filepath.Join(srcDir, subDirName)
		fi, err := os.Lstat(subDir)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		dupDir := false
		for _, prev := range seenSubDirs {
			if os.SameFile(prev, fi) {
				dupDir = true
				break
			}
		}
		if dupDir {
			continue
		}
		seenSubDirs = append(seenSubDirs, fi)
		// Check nested Subs/<VideoStem>/ (standard RARBG / scene / season-pack layout) first
		subEntries, _ := os.ReadDir(subDir)
		for _, se := range subEntries {
			if se.IsDir() && se.Type()&os.ModeSymlink == 0 {
				seLow := strings.ToLower(se.Name())
				seParsed := scanner.ParseFilename(se.Name()+".mkv", 0)
				matchesNested := seLow == vidStemLow ||
					(srcDirBaseLow != "" && seLow == srcDirBaseLow) ||
					(vidParsed.Kind == scanner.KindEpisode && seParsed.Kind == scanner.KindEpisode &&
						((vidParsed.Season > 0 && vidParsed.Episode > 0 && vidParsed.Season == seParsed.Season && vidParsed.Episode == seParsed.Episode) ||
							(vidParsed.Absolute > 0 && vidParsed.Absolute == seParsed.Absolute) ||
							(vidParsed.AirDate != "" && vidParsed.AirDate == seParsed.AirDate)))
				if matchesNested {
					collectDir(filepath.Join(subDir, se.Name()), true, true)
				}
			}
		}
		collectDir(subDir, true, false)
	}

	imported := 0
	seenDstThisRun := map[string]bool{}
	// Keep VobSub .idx/.sub pairs aligned to the same disambiguated destination stem.
	vobPairStem := map[string]string{}
	for _, c := range candidates {
		if imported >= maxSidecarSubtitles {
			break
		}
		ext := strings.ToLower(filepath.Ext(c.name))
		stem := strings.TrimSuffix(c.name, filepath.Ext(c.name))
		stemLow := strings.ToLower(stem)

		var tag string
		matched := false
		if stemLow == vidStemLow {
			matched = true
		} else if strings.HasPrefix(stemLow, vidStemLow+".") || strings.HasPrefix(stemLow, vidStemLow+"_") || strings.HasPrefix(stemLow, vidStemLow+"-") {
			matched = true
			suffix := strings.TrimLeft(stem[len(vidStem):], "._- ")
			tag = normalizeSubtitleTag(suffix)
		} else if c.forVideo {
			matched = true
			tag = normalizeSubtitleTag(subtitleSuffixFromFullStem(stem))
		} else if vidParsed.Kind == scanner.KindEpisode {
			subParsed := scanner.ParseFilename(c.name, 0)
			if subParsed.Kind == scanner.KindEpisode &&
				((vidParsed.Episode > 0 && subParsed.Season == vidParsed.Season && subParsed.Episode == vidParsed.Episode) ||
					(vidParsed.Absolute > 0 && subParsed.Absolute == vidParsed.Absolute) ||
					(vidParsed.AirDate != "" && subParsed.AirDate == vidParsed.AirDate)) {
				matched = true
				tag = normalizeSubtitleTag(subtitleSuffixFromFullStem(stem))
			} else if c.inSubDir && singleVideoDir && subParsed.Kind != scanner.KindEpisode {
				// Single-episode release with flat Subs/2_English.srt (no SxxExx in subtitle filename).
				matched = true
				tag = normalizeSubtitleTag(subtitleSuffixFromFullStem(stem))
			}
		} else if c.inSubDir {
			matched = true
			tag = normalizeSubtitleTag(subtitleSuffixFromFullStem(stem))
		}
		if !matched && !c.inSubDir && singleVideoDir {
			// "English.srt" or "eng.forced.srt" beside the only video of the release.
			if t := languageOnlySubtitleTag(stem); t != "" {
				matched, tag = true, t
			}
		}
		if !matched {
			continue
		}

		isVobPair := ext == ".idx" || ext == ".sub"
		pairKey := filepath.Join(filepath.Dir(c.path), stemLow)

		var targetStem string
		if tag == "" {
			targetStem = dstStem
		} else {
			targetStem = dstStem + "." + tag
		}
		if isVobPair {
			if lockedStem, ok := vobPairStem[pairKey]; ok {
				targetStem = lockedStem
			} else {
				// If either .idx or .sub already exists at targetStem, bump the pair together so they stay matched.
				_, idxErr := os.Lstat(filepath.Join(dstDir, targetStem+".idx"))
				_, subErr := os.Lstat(filepath.Join(dstDir, targetStem+".sub"))
				if idxErr == nil || subErr == nil {
					foundFreePair := false
					for n := 2; n <= 5; n++ {
						altStem := fmt.Sprintf("%s.%s.%d", dstStem, tag, n)
						if tag == "" {
							altStem = fmt.Sprintf("%s.%d", dstStem, n)
						}
						_, aIdx := os.Lstat(filepath.Join(dstDir, altStem+".idx"))
						_, aSub := os.Lstat(filepath.Join(dstDir, altStem+".sub"))
						if os.IsNotExist(aIdx) && os.IsNotExist(aSub) {
							targetStem = altStem
							foundFreePair = true
							break
						}
					}
					if !foundFreePair {
						continue
					}
				}
				vobPairStem[pairKey] = targetStem
			}
		}

		subDst := filepath.Join(dstDir, targetStem+ext)
		if _, err := os.Lstat(subDst); err == nil {
			// Never overwrite or duplicate a pre-existing subtitle file; only disambiguate
			// multiple tracks with the same language imported together in this single run.
			if seenDstThisRun[subDst] {
				placedAlt := false
				for n := 2; n <= 5; n++ {
					altStem := fmt.Sprintf("%s.%s.%d", dstStem, tag, n)
					if tag == "" {
						altStem = fmt.Sprintf("%s.%d", dstStem, n)
					}
					altDst := filepath.Join(dstDir, altStem+ext)
					if _, aerr := os.Lstat(altDst); os.IsNotExist(aerr) {
						targetStem = altStem
						subDst = altDst
						placedAlt = true
						break
					}
				}
				if !placedAlt {
					continue
				}
			} else {
				continue
			}
		}
		if _, err := PlaceFile(ctx, mediaRoot, c.path, subDst, lowDisk); err == nil {
			seenDstThisRun[subDst] = true
			imported++
		}
	}
	return imported
}
