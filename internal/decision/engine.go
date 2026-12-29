package decision

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ParsedRelease holds structured media facts extracted from a release title.
type ParsedRelease struct {
	Raw              string   `json:"raw"`
	Resolution       string   `json:"resolution"` // 2160p, 1080p, 720p, 480p, unknown
	Source           string   `json:"source"`     // remux, bluray, web-dl, webrip, hdtv, br_disk, cam, unknown
	Codec            string   `json:"codec"`      // vvc, av1, hevc, h264, unknown
	HDR              []string `json:"hdr"`        // DV, HDR10+, HDR10
	Audio            []string `json:"audio"`      // Atmos, TrueHD, DTS-HD MA, DDP5.1, AAC
	Edition          string   `json:"edition"`    // Standard, Director's Cut, Extended, IMAX, Unrated
	Languages        []string `json:"languages,omitempty"`
	StreamingService string   `json:"streaming_service,omitempty"`
	Group            string   `json:"group"`
	Protocol         string   `json:"protocol,omitempty"` // usenet | torrent | ""
	Flags            []string `json:"flags"`              // cam, ts, screener, br_disk, hardcoded_subs, 3d, ai_upscale, sample, repack, proper, dv_no_fallback, hybrid, lq_group
	SizeGB           float64  `json:"size_gb"`
	// SeasonPack is set for whole-season (or multi-season) releases such as "Show.S02.1080p" or "Show Season 1-3".
	SeasonPack bool `json:"season_pack,omitempty"`
	// SeasonCount is the number of seasons in a multi-season pack (0 = single season or unknown).
	SeasonCount int `json:"season_count,omitempty"`
	// EpisodeCount is the number of episodes in the release when known: parsed from multi-episode titles
	// ("S01E01-E03", "S01E01E02") or supplied by the caller. 0 = unknown / single episode.
	EpisodeCount int `json:"episode_count,omitempty"`
	// Revision is the monotonic release revision number (1 = standard, 2 = PROPER/REPACK/v2,
	// 3 = PROPER2/REPACK2/v3, 4 = REPACK3/v4, etc.) for convergence-safe revision upgrades.
	Revision int `json:"revision,omitempty"`
}

// IntentProfile replaces cryptic JSON regexes with clear, human-readable intent.
type IntentProfile struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Builtin            bool     `json:"builtin"`
	PreferredRes       string   `json:"preferred_resolution"`
	AllowedRes         []string `json:"allowed_resolutions"`
	PreferredSources   []string `json:"preferred_sources"`
	PreferredProtocol  string   `json:"preferred_protocol,omitempty"` // "" | "any" | "usenet" | "torrent"
	PreferHDR          bool     `json:"prefer_hdr"`
	PreferAtmos        bool     `json:"prefer_atmos"`
	PreferCompactCodec bool     `json:"prefer_compact_codec"`    // prefers HEVC/AV1 for direct-play & small size
	AvoidHDX265        bool     `json:"avoid_hd_x265,omitempty"` // TRaSH Golden Rule: prefer x264 over HEVC re-encodes on 720p/1080p
	MaxSizeGB          float64  `json:"max_size_gb"`
	WantedLanguages    []string `json:"wanted_languages,omitempty"`
	HardRejectFlags    []string `json:"hard_reject_flags"`
}

// Reason explains a single positive, negative, or rejecting factor in plain English.
type Reason struct {
	Rule   string `json:"rule"`
	Impact int    `json:"impact"`
	Detail string `json:"detail"`
}

// DecisionVerdict is the full "Explain Why" result for one release against an IntentProfile.
type DecisionVerdict struct {
	Release  ParsedRelease `json:"release"`
	Accepted bool          `json:"accepted"`
	Score    int           `json:"score"`
	Summary  string        `json:"summary"`
	Reasons  []Reason      `json:"reasons"`
}

type CandidateInput struct {
	Title    string  `json:"title"`
	SizeGB   float64 `json:"size_gb"`
	Protocol string  `json:"protocol,omitempty"` // usenet | torrent | newznab | torznab
	// EpisodeCount optionally tells the engine how many episodes a season pack holds so the
	// per-episode size limit scales exactly. 0 = parse from the title or assume DefaultSeasonPackEpisodes.
	EpisodeCount int `json:"episode_count,omitempty"`
}

// DefaultSeasonPackEpisodes is the per-season episode count assumed when a season pack's real
// episode count is unknown, so a pack is held to (MaxSizeGB x 8) rather than a single-episode limit.
const DefaultSeasonPackEpisodes = 8

// maxPackEpisodes caps any episode multiplier so a malformed title can never lift the limit without bound.
const maxPackEpisodes = 200

var (
	reGroup        = regexp.MustCompile(`-([A-Za-z0-9]{2,20}(?:\.[A-Za-z]{2,4})?)$`)
	reHyphenGroup  = regexp.MustCompile(`(?i)(?:x264|x265|x266|h\.?264|h\.?265|h\.?266|hevc|av1|vvc|avc|bluray|blu-ray|remux|web-dl|webdl|webrip|web|hdtv|dvdrip|10bit|8bit|aac|ac3|eac3|e-ac-3|ddp[0-9.]*|atmos|truehd|dts(?:-hd)?(?:\.ma)?|flac|opus|2160p|1080p|720p|480p)-([A-Za-z0-9]{1,8}-[A-Za-z0-9]{1,12})$`)
	reBracketGroup = regexp.MustCompile(`^\[([A-Za-z0-9][A-Za-z0-9 ._-]{1,28})\]`)
	// A whole run of trailing tracker brackets, duplicate counters like "(1)" and Usenet repost suffixes,
	// matched in one pass so a long run of them cannot make group extraction quadratic.
	reTrailingJunk = regexp.MustCompile(`(?i)(?:\s*\[(?:eztv(?:\.[a-z0-9]+)?|rartv|rarbg|tgx|ettv|yts\.[a-z0-9]+|publichd|nox|vtv|x265|x264|hevc|1080p|2160p|720p|10bit)\]|\s*\(\d{1,2}\)|\s*-(?:obfuscated|scrambled|xpost|asrequested|nzbgeek|postbot|buymore|whiterev|chamele0n|4planet|rakuv[a-z0-9]{0,4}|z0ids3n|rp|nogrp|english))+$`)
	reMediaExt     = regexp.MustCompile(`(?i)\.(?:mkv|mp4|m4v|avi|ts|m2ts|mov|wmv|webm|iso|mpg|mpeg|vob|nzb|torrent)$`)
	reSeasonEp     = regexp.MustCompile(`(?i)\bs\d{1,2}e\d{1,4}(?:e\d{1,4})*\b`)
	reDailyDate    = regexp.MustCompile(`\b(?:19|20)\d{2}[._-](?:0[1-9]|1[0-2])[._-](?:0[1-9]|[12]\d|3[01])\b`)
	reTechStart    = regexp.MustCompile(`(?i)\b(19\d{2}|20\d{2}|s\d{1,2}e\d{1,4}|2160p|1080p|1080i|720p|576p|480p|3840x2160|1920x1080|1280x720|uhd|4k)\b`)
	reYearTok      = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reMultiEp      = regexp.MustCompile(`(?i)\bs(\d{1,2})e(\d{1,4})((?:[ ._]?-?[ ._]?e\d{1,4})+|-\d{1,4})\b`)
	reEpNum        = regexp.MustCompile(`\d{1,4}`)
	// "S01-S05", "S01 - S05", "S01-05" and "Season 1-5" are ranges; "S2 - 12" is episode 12 of season 2.
	reSeasonRange = regexp.MustCompile(`(?i)\b(?:s(\d{1,2})[ ._]?-[ ._]?s(\d{1,2})|s(\d{1,2})-(\d{1,2})|seasons?[ ._]?(\d{1,2})[ ._]?(?:-|to)[ ._]?(\d{1,2}))\b`)
	// A season token directly followed by an episode number ("S01 - E05", "Season 1 Episode 5", "S2 - 12").
	reSeasonThenEp = regexp.MustCompile(`(?i)\b(?:s\d{1,2}|season[ ._]?\d{1,2})[ ._-]{1,3}(?:(?:episode|ep|e)[ ._]?)?(\d{1,4})\b`)
	reSeasonOnly   = regexp.MustCompile(`(?i)\b(?:s(\d{1,2})|season[ ._]?(\d{1,2}))\b`)
	reCompletePack = regexp.MustCompile(`(?i)\bcomplete[ ._-]?(?:series|season|seasons)\b`)
	reStrongTech   = regexp.MustCompile(`(?i)\b(2160p|1080p|1080i|720p|576p|480p|3840x2160|1920x1080|1280x720|uhd|remux|bluray|blu-ray|web-dl|webdl|webrip|web-rip|hdtv)\b`)
	reDDPChan      = regexp.MustCompile(`(?i)(?:ddpa?|dd\+|e-?ac-?3)[ ._]?([752])[ .]([01])`)
	reDDPAtmos     = regexp.MustCompile(`(?i)\bddpa[ ._]?[57]`)
	// Tech anchor after an episode or air-date token: reStrongTech plus rip / codec tokens and a bare
	// "WEB" that is immediately followed by a codec or audio token.
	reEpisodeTech = regexp.MustCompile(`(?i)\b(2160p|1080p|1080i|720p|576p|480p|3840x2160|1920x1080|1280x720|uhd|remux|bluray|blu-ray|bdrip|brrip|dvdrip|hdrip|web-dl|webdl|webrip|web-rip|hdtv|pdtv|sdtv|dsr|xvid|divx|x26[456]|h[ ._]?26[456]|hevc|web[ ._](?:x26[456]|h[ ._]?26[456]|hevc|av1|aac|ddp?|eac3|ac3|xvid))\b`)
	// Fansub revision marker glued to the episode number ("- 138v2").
	reEpisodeRevision = regexp.MustCompile(`(?:^|[ ._-])\d{1,4}v[2-9](?:[ ._\-\[(]|$)`)
	// Trailing YTS / YIFY tag in any of its dotted, hyphenated or bracketed spellings.
	reYTSGroup = regexp.MustCompile(`(?i)[\[.\- ](yts(?:\.[a-z]{2,3})?|yify)\]?$`)
	// Audio codec tokens may carry a glued channel layout ("AAC2.0", "TrueHD7.1").
	reAudioTokens = map[string]*regexp.Regexp{
		"truehd": regexp.MustCompile(`\.truehd(?:[1-9]\.[0-9])?\.`),
		"flac":   regexp.MustCompile(`\.flac(?:[1-9]\.[0-9])?\.`),
		"lpcm":   regexp.MustCompile(`\.l?pcm(?:[1-9]\.[0-9])?\.`),
		"opus":   regexp.MustCompile(`\.opus(?:[1-9]\.[0-9])?\.`),
		"aac":    regexp.MustCompile(`\.aac(?:[1-9]\.[0-9])?\.`),
	}

	nonGroupTokens = map[string]bool{
		"dl": true, "rip": true, "ray": true, "hd": true, "ma": true, "hdr": true, "hdr10": true,
		"hdr10plus": true, "hdr10p": true, "hlg": true, "sdr": true, "dv": true, "dovi": true, "hybrid": true,
		"2160p": true, "1080p": true, "1080i": true, "720p": true, "576p": true, "480p": true,
		"x264": true, "x265": true, "x266": true, "h264": true, "h265": true, "h266": true, "264": true, "265": true, "266": true,
		"hevc": true, "av1": true, "vvc": true, "avc": true, "10bit": true, "8bit": true,
		"aac": true, "ac3": true, "eac3": true, "dtsx": true, "ddp": true, "ddp5": true, "atmos": true,
		"truehd": true, "dts": true, "flac": true, "opus": true, "lpcm": true, "pcm": true,
		"web": true, "webrip": true, "bdrip": true, "brrip": true, "dvdrip": true, "bluray": true,
		"remux": true, "hdtv": true, "proper": true, "proper2": true, "proper3": true, "repack": true,
		"repack2": true, "repack3": true, "rerip": true, "extended": true, "imax": true,
		"unrated": true, "uncut": true, "remastered": true, "theatrical": true, "criterion": true,
		"enhanced": true, "matte": true, "cut": true, "edition": true,
		"cam": true, "hdcam": true, "ts": true, "hdts": true, "3d": true, "hc": true,
		"sbs": true, "hsbs": true, "fsbs": true, "ou": true, "hou": true, "tab": true, "htab": true, "ftab": true, "mvc": true,
		"scr": true, "dvdscr": true, "r5": true, "wp": true, "sample": true,
		"bdmv": true, "brdisk": true, "bd25": true, "bd50": true, "bd66": true, "bd100": true, "dvdr": true, "dvd5": true, "dvd9": true,
		"atvp": true, "amzn": true, "dsnp": true, "nf": true, "hmax": true, "max": true, "pcok": true, "pmtp": true, "hulu": true, "crav": true, "bcore": true,
		"obfuscated": true, "scrambled": true, "xpost": true, "asrequested": true,
		"nzbgeek": true, "postbot": true, "buymore": true, "whiterev": true, "chamele0n": true,
		"4planet": true, "rakuv": true, "rp": true, "nogrp": true,
	}

	lowQualityGroups = map[string]bool{
		"yify": true, "yts": true, "yts.mx": true, "yts.lt": true, "yts.am": true, "yts-mx": true,
		"psa": true, "megusta": true, "stuttershit": true, "bone": true, "etrg": true, "joy": true, "utr": true,
	}
)

// NormalizeProtocol maps indexer/download protocol aliases (newznab/usenet, torznab/torrent) cleanly.
func NormalizeProtocol(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "usenet", "newznab", "nzb":
		return "usenet"
	case "torrent", "torznab", "magnet":
		return "torrent"
	default:
		return ""
	}
}

// DefaultProfileID is the built-in default profile for new titles, slots, and requests.
// It never locks out releases by resolution or file size while still blocking CAM/TS/samples.
const DefaultProfileID = "any"

// BuiltinProfiles provides clean, zero-headache Intent Profiles out of the box.
func BuiltinProfiles() []IntentProfile {
	return []IntentProfile{
		{
			ID:                 DefaultProfileID,
			Name:               "No Profile (Best Available)",
			Description:        "Grabs the best clean release available without locking you out by resolution or file size (still blocks CAM/TS/samples).",
			Builtin:            true,
			PreferredRes:       "",
			AllowedRes:         []string{},
			PreferredSources:   []string{"web-dl", "bluray", "remux", "webrip", "hdtv"},
			PreferHDR:          false,
			PreferAtmos:        false,
			PreferCompactCodec: false,
			MaxSizeGB:          0,
			HardRejectFlags:    []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"},
		},
		{
			ID:                 "2160p-dv-remux",
			Name:               "4K Cinema (DV + Atmos)",
			Description:        "Best-possible 4K quality: prefers Remux/Bluray, Dolby Vision, and Atmos/TrueHD.",
			Builtin:            true,
			PreferredRes:       "2160p",
			AllowedRes:         []string{"2160p"},
			PreferredSources:   []string{"remux", "bluray", "web-dl"},
			PreferHDR:          true,
			PreferAtmos:        true,
			PreferCompactCodec: false,
			MaxSizeGB:          90,
			HardRejectFlags:    []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"},
		},
		{
			ID:                 "1080p-direct",
			Name:               "1080p Direct-Play (Balanced)",
			Description:        "Fast, universal 1080p playback for phones, tablets, and TVs under 12 GB.",
			Builtin:            true,
			PreferredRes:       "1080p",
			AllowedRes:         []string{"1080p", "720p"},
			PreferredSources:   []string{"web-dl", "bluray", "webrip"},
			PreferHDR:          false,
			PreferAtmos:        false,
			PreferCompactCodec: true,
			MaxSizeGB:          12,
			HardRejectFlags:    []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"},
		},
		{
			ID:                 "4k-web-compact",
			Name:               "4K Compact (WEB-DL)",
			Description:        "Crisp 4K HDR/DV under 25 GB without huge Remux storage bloat.",
			Builtin:            true,
			PreferredRes:       "2160p",
			AllowedRes:         []string{"2160p"},
			PreferredSources:   []string{"web-dl", "bluray", "webrip"},
			PreferHDR:          true,
			PreferAtmos:        true,
			PreferCompactCodec: true,
			MaxSizeGB:          25,
			HardRejectFlags:    []string{"cam", "ts", "screener", "br_disk", "3d", "hardcoded_subs", "ai_upscale", "sample"},
		},
	}
}

func FindProfile(id string) (IntentProfile, bool) {
	for _, p := range BuiltinProfiles() {
		if p.ID == id {
			return p, true
		}
	}
	return IntentProfile{}, false
}

// Parse extracts structured media facts from a release filename.
func Parse(raw string, sizeGB float64) ParsedRelease {
	// Strip known container/release extensions (.mkv, .ts, .mp4, .nzb, ...) before token matching
	// so MPEG Transport Stream files (*.ts) are never misflagged as Telesync ("ts").
	trimmed := strings.TrimSpace(raw)
	isDiscImage := strings.HasSuffix(strings.ToLower(trimmed), ".iso")
	stem := reMediaExt.ReplaceAllString(trimmed, "")
	low := strings.ToLower(stem)
	p := ParsedRelease{
		Raw:        raw,
		Resolution: "unknown",
		Source:     "unknown",
		Codec:      "unknown",
		HDR:        []string{},
		Audio:      []string{},
		Edition:    "Standard",
		Flags:      []string{},
		SizeGB:     sizeGB,
	}

	// Tech tail begins at the release year / resolution / source token so movie or TV episode titles like
	// "Cam (2018)", "Real Steel (2011)", "Spy Kids 3D (2003)", "Blade Runner 2049 (2017)", or
	// "Show S01E03 The Real Deal 1080p WEB-DL" aren't misflagged as release-quality tags.
	techTail := low
	// afterAnchor is everything following an episode / air-date token (episode title included).
	afterAnchor := ""
	anchorEnd := 0
	if epLoc := reSeasonEp.FindStringIndex(low); epLoc != nil {
		techTail = sliceTechTailAfterAnchor(low, epLoc[0], epLoc[1])
		afterAnchor = low[epLoc[1]:]
		anchorEnd = epLoc[1]
	} else if dLoc := reDailyDate.FindStringIndex(low); dLoc != nil {
		techTail = sliceTechTailAfterAnchor(low, dLoc[0], dLoc[1])
		afterAnchor = low[dLoc[1]:]
		anchorEnd = dLoc[1]
	} else if sLoc := seasonPackAnchor(low); sLoc != nil {
		// Season packs ("Show.S01.REPACK.1080p", "Show.S01.EXTRAS"): nothing after the season token is a title.
		techTail = low[sLoc[1]:]
		afterAnchor = techTail
	} else if ys := reYearTok.FindAllStringIndex(low, -1); len(ys) >= 2 {
		// Multiple 4-digit years (e.g. "Blade.Runner.2049.2017.1080p..."): start tech tail at the last year.
		techTail = low[movieTagStart(low, ys[len(ys)-1][0]):]
	} else if loc := reTechStart.FindStringIndex(low); loc != nil && loc[0] > 0 {
		start := loc[0]
		if len(ys) == 0 {
			// No year to anchor on: a source token may precede the resolution ("Title.BluRay.1080p",
			// "[Group] Title - 07 [Blu-ray 1080p FLAC]"), and fansub tags sit in bracket groups.
			if st := reStrongTech.FindStringIndex(low); st != nil && st[0] > 0 && st[0] < start {
				start = st[0]
			}
			start = widenToBracketGroups(low, start)
		}
		techTail = low[movieTagStart(low, start):]
	} else if loc := reStrongTech.FindStringIndex(low); loc != nil && loc[0] > 0 {
		techTail = low[widenToBracketGroups(low, loc[0]):]
	}

	// Resolution — explicit pixel dimensions take precedence over token-matched 4K/UHD so release groups
	// like "-4K4U" on a 1080p release are never misclassified as 2160p.
	switch {
	case containsToken(low, "2160p") || strings.Contains(low, "3840x2160") || containsToken(low, "bd2160p"):
		p.Resolution = "2160p"
	case containsToken(low, "1080p") || containsToken(low, "1080i") || strings.Contains(low, "1920x1080") || containsToken(low, "bd1080p"):
		p.Resolution = "1080p"
	case containsToken(low, "720p") || strings.Contains(low, "1280x720") || containsToken(low, "bd720p"):
		p.Resolution = "720p"
	case containsToken(low, "576p") || containsToken(low, "480p"):
		p.Resolution = "480p"
	case containsToken(techTail, "4k") || containsToken(techTail, "uhd"):
		p.Resolution = "2160p"
	}

	// Source — detect raw full Blu-ray/DVD disc images (BR-DISK / BDMV / ISO) before regular Blu-ray
	// so unplayable disc folders are rejected cleanly instead of grabbing 90 GB BDMV dumps.
	normTech := normalizeSeparators(techTail)
	isFullDisc := isDiscImage ||
		containsToken(techTail, "bdmv") ||
		containsToken(techTail, "brdisk") ||
		strings.Contains(normTech, ".br.disk.") ||
		strings.Contains(normTech, ".complete.bluray.") ||
		strings.Contains(normTech, ".complete.uhd.bluray.") ||
		strings.Contains(normTech, ".complete.blu.ray.") ||
		strings.Contains(normTech, ".complete.uhd.blu.ray.") ||
		strings.Contains(techTail, "video_ts") ||
		containsToken(techTail, "dvdr") ||
		strings.Contains(normTech, ".dvd.r.") ||
		containsToken(techTail, "dvd5") || containsToken(techTail, "dvd9") ||
		(!strings.Contains(techTail, "remux") && (containsToken(techTail, "bd25") || containsToken(techTail, "bd50") || containsToken(techTail, "bd66") || containsToken(techTail, "bd100")))
	switch {
	case isFullDisc:
		p.Source = "br_disk"
		p.Flags = append(p.Flags, "br_disk")
	case strings.Contains(techTail, "remux") || strings.Contains(low, "bdremux"):
		p.Source = "remux"
	case strings.Contains(techTail, "bluray") || strings.Contains(techTail, "blu-ray") || strings.Contains(techTail, "bdrip") || strings.Contains(techTail, "brrip") ||
		containsToken(techTail, "bd") || containsToken(techTail, "bd1080p") || containsToken(techTail, "bd720p") || containsToken(techTail, "bd2160p"):
		p.Source = "bluray"
	case strings.Contains(techTail, "webrip") || strings.Contains(techTail, "web-rip") || strings.Contains(techTail, "web.rip"):
		p.Source = "webrip"
	case strings.Contains(techTail, "web-dl") || strings.Contains(techTail, "webdl") || containsToken(techTail, "web"):
		p.Source = "web-dl"
	case strings.Contains(techTail, "hdtv"):
		p.Source = "hdtv"
	case strings.Contains(techTail, "dvdscr") || containsToken(techTail, "screener") || containsToken(techTail, "scr") || strings.Contains(techTail, "workprint") || containsToken(techTail, "wp") || containsToken(techTail, "hdtc") || strings.Contains(techTail, "telecine") || containsToken(techTail, "r5"):
		p.Source = "screener"
		p.Flags = append(p.Flags, "screener")
	case strings.Contains(techTail, "dvdrip") || containsToken(techTail, "dvd"):
		p.Source = "dvdrip"
	case strings.Contains(techTail, "hdcam") || strings.Contains(techTail, "hd-cam") || strings.Contains(techTail, "hd.cam") || strings.Contains(techTail, "camrip") || strings.Contains(techTail, "cam-rip") || containsToken(techTail, "cam"):
		p.Source = "cam"
		p.Flags = append(p.Flags, "cam")
	}

	// Streaming service origin (used as a clean WEB-DL bitrate tie-breaker)
	if p.Source == "web-dl" || p.Source == "webrip" {
		switch {
		case containsToken(techTail, "bcore") || strings.Contains(normTech, ".bravia.core."):
			p.StreamingService = "Bravia Core"
		case containsToken(techTail, "ma") && !strings.Contains(normTech, ".dts.hd.ma.") && !strings.Contains(normTech, ".dtshd.ma."):
			p.StreamingService = "Movies Anywhere"
		case containsToken(techTail, "atvp") || containsToken(techTail, "aptv"):
			p.StreamingService = "Apple TV+"
		case containsToken(techTail, "amzn") || containsToken(techTail, "amazon"):
			p.StreamingService = "Amazon"
		case containsToken(techTail, "dsnp") || containsToken(techTail, "disney"):
			p.StreamingService = "Disney+"
		case containsToken(techTail, "nf") || containsToken(techTail, "netflix"):
			p.StreamingService = "Netflix"
		case containsToken(techTail, "hmax") || containsToken(techTail, "max"):
			p.StreamingService = "Max"
		case containsToken(techTail, "pmtp") || containsToken(techTail, "paramount"):
			p.StreamingService = "Paramount+"
		case containsToken(techTail, "pcok") || containsToken(techTail, "peacock"):
			p.StreamingService = "Peacock"
		case containsToken(techTail, "hulu"):
			p.StreamingService = "Hulu"
		case containsToken(techTail, "crav") || containsToken(techTail, "crave"):
			p.StreamingService = "Crave"
		}
	}

	// Codec
	switch {
	case containsToken(techTail, "vvc") || strings.Contains(techTail, "x266") || strings.Contains(techTail, "h266") || strings.Contains(normTech, ".h.266."):
		p.Codec = "vvc"
	case containsToken(techTail, "av1"):
		p.Codec = "av1"
	case strings.Contains(techTail, "x265") || strings.Contains(techTail, "h265") || strings.Contains(normTech, ".h.265.") || strings.Contains(techTail, "hevc"):
		p.Codec = "hevc"
	case strings.Contains(techTail, "x264") || strings.Contains(techTail, "h264") || strings.Contains(normTech, ".h.264.") || containsToken(techTail, "avc"):
		p.Codec = "h264"
	}

	// HDR
	hasDV := containsToken(techTail, "dv") || strings.Contains(techTail, "dovi") ||
		strings.Contains(techTail, "dolby.vision") || strings.Contains(techTail, "dolby vision") ||
		strings.Contains(techTail, "dolby-vision") || strings.Contains(techTail, "dolby_vision")
	if hasDV {
		p.HDR = append(p.HDR, "DV")
	}
	hasHDRFallback := false
	if strings.Contains(techTail, "hdr10+") || strings.Contains(techTail, "hdr10plus") ||
		strings.Contains(techTail, "hdr10.plus") || strings.Contains(techTail, "hdr10 plus") ||
		strings.Contains(techTail, "hdr10-plus") || containsToken(techTail, "hdr10p") {
		p.HDR = append(p.HDR, "HDR10+")
		hasHDRFallback = true
	} else if containsToken(techTail, "hdr") || strings.Contains(techTail, "hdr10") {
		p.HDR = append(p.HDR, "HDR10")
		hasHDRFallback = true
	}
	if containsToken(techTail, "hlg") {
		p.HDR = append(p.HDR, "HLG")
		hasHDRFallback = true
	}
	normAudioTail := normalizeSeparators(techTail)
	// UHD Blu-ray Remux DV releases are always Profile 7 (dual-layer with HDR10 base layer),
	// and Profile 7 / Profile 8 / FEL / MEL / Hybrid tags also guarantee HDR10 compatibility.
	hasDVBaseLayer := hasHDRFallback ||
		p.Source == "remux" ||
		containsToken(techTail, "hybrid") ||
		containsToken(techTail, "p7") || containsToken(techTail, "p8") ||
		containsToken(techTail, "fel") || containsToken(techTail, "mel") ||
		strings.Contains(normAudioTail, ".profile.7.") || strings.Contains(normAudioTail, ".profile.8.")
	if hasDV && !hasDVBaseLayer {
		p.Flags = append(p.Flags, "dv_no_fallback")
	}

	// Audio — parsed from techTail with token boundaries so movie titles like "Atmosphere" never get Atmos bonus.
	if containsToken(techTail, "atmos") || reDDPAtmos.MatchString(techTail) {
		p.Audio = append(p.Audio, "Atmos")
	}
	if reAudioTokens["truehd"].MatchString(normAudioTail) {
		p.Audio = append(p.Audio, "TrueHD")
	}
	if strings.Contains(normAudioTail, ".dts.x.") || strings.Contains(techTail, "dts:x") || containsToken(techTail, "dtsx") {
		p.Audio = append(p.Audio, "DTS:X")
	}
	hasDTSHD := strings.Contains(normAudioTail, ".dts.hd.") || strings.Contains(techTail, "dtshd")
	isDTSHRA := containsToken(techTail, "hra") || strings.Contains(normAudioTail, ".dts.hd.hr.") || strings.Contains(normAudioTail, ".dtshd.hr.")
	if hasDTSHD && !isDTSHRA {
		p.Audio = append(p.Audio, "DTS-HD MA")
	}
	if strings.Contains(techTail, "ddp") || strings.Contains(techTail, "dd+") || strings.Contains(techTail, "eac3") || strings.Contains(techTail, "eac-3") || strings.Contains(techTail, "e-ac-3") || strings.Contains(techTail, "e-ac3") {
		chanStr := ""
		if m := reDDPChan.FindStringSubmatch(techTail); len(m) == 3 {
			chanStr = m[1] + "." + m[2]
		}
		switch {
		case chanStr == "7.1" || (chanStr == "" && strings.Contains(normAudioTail, ".7.1.")):
			p.Audio = append(p.Audio, "DDP7.1")
		case chanStr == "2.0" || (chanStr == "" && strings.Contains(normAudioTail, ".2.0.")):
			p.Audio = append(p.Audio, "DDP2.0")
		default:
			p.Audio = append(p.Audio, "DDP5.1")
		}
	}
	if reAudioTokens["flac"].MatchString(normAudioTail) {
		p.Audio = append(p.Audio, "FLAC")
	}
	if reAudioTokens["lpcm"].MatchString(normAudioTail) {
		p.Audio = append(p.Audio, "LPCM")
	}
	if reAudioTokens["opus"].MatchString(normAudioTail) {
		p.Audio = append(p.Audio, "Opus")
	}
	if reAudioTokens["aac"].MatchString(normAudioTail) {
		p.Audio = append(p.Audio, "AAC")
	}

	// Edition (checked against techTail so titles like "Extended Family (2023)" or "Uncut Gems (2019)" stay Standard)
	switch {
	case containsToken(techTail, "colorized") || containsToken(techTail, "colourized") || containsToken(techTail, "colorised") || containsToken(techTail, "colourised"):
		p.Edition = "Colorized"
	case strings.Contains(techTail, "director") && strings.Contains(techTail, "cut"):
		p.Edition = "Director's Cut"
	case containsToken(techTail, "imax") && containsToken(techTail, "enhanced"):
		p.Edition = "IMAX Enhanced"
	case containsToken(techTail, "imax"):
		p.Edition = "IMAX"
	case strings.Contains(normAudioTail, ".open.matte."):
		p.Edition = "Open Matte"
	case strings.Contains(normAudioTail, ".final.cut."):
		p.Edition = "Final Cut"
	case strings.Contains(normAudioTail, ".ultimate.cut.") || strings.Contains(normAudioTail, ".ultimate.edition."):
		p.Edition = "Ultimate Cut"
	case strings.Contains(normAudioTail, ".special.edition."):
		p.Edition = "Special Edition"
	case strings.Contains(techTail, "collector") && containsToken(techTail, "edition"):
		p.Edition = "Collector's Edition"
	case containsToken(techTail, "criterion"):
		p.Edition = "Criterion"
	case containsToken(techTail, "extended"):
		p.Edition = "Extended"
	case containsToken(techTail, "unrated"):
		p.Edition = "Unrated"
	case containsToken(techTail, "uncut"):
		p.Edition = "Uncut"
	case containsToken(techTail, "theatrical"):
		p.Edition = "Theatrical"
	case containsToken(techTail, "remastered"):
		p.Edition = "Remastered"
	}

	langTail, normLangTail := techTail, normAudioTail
	if anchorEnd > 0 {
		if start := languageTagStart(stem, low, len(low)-len(techTail), anchorEnd); start < len(low)-len(techTail) {
			langTail = low[start:]
			normLangTail = normalizeSeparators(langTail)
		}
	}
	p.Languages = parseLanguages(langTail, normLangTail)

	// Quality / Rejection flags (checked against techTail to avoid false positives in titles)
	// "TC" is a telecine only as a tag, not as the release group at the end of the name.
	isTelecine := containsToken(techTail, "tc") && !strings.HasSuffix(low, "-tc")
	isPreDVD := containsToken(techTail, "predvd") || containsToken(techTail, "predvdrip") || strings.Contains(normAudioTail, ".pre.dvd")
	if !containsSlice(p.Flags, "cam") && (isPreDVD || strings.Contains(techTail, "hdcam") || strings.Contains(techTail, "hd-cam") || strings.Contains(techTail, "hd.cam") || strings.Contains(techTail, "camrip") || strings.Contains(techTail, "cam-rip") || containsToken(techTail, "cam")) {
		p.Flags = append(p.Flags, "cam")
	}
	if containsToken(techTail, "ts") || strings.Contains(techTail, "telesync") || strings.Contains(techTail, "tele-sync") || strings.Contains(techTail, "hdts") || strings.Contains(techTail, "hd-ts") || strings.Contains(techTail, "hd.ts") {
		p.Flags = append(p.Flags, "ts")
	}
	if !containsSlice(p.Flags, "screener") && (isTelecine || containsToken(techTail, "webscreener") || strings.Contains(techTail, "dvdscr") || containsToken(techTail, "screener") || containsToken(techTail, "scr") || strings.Contains(techTail, "workprint") || containsToken(techTail, "hdtc") || strings.Contains(techTail, "telecine") || containsToken(techTail, "r5")) {
		p.Flags = append(p.Flags, "screener")
	}
	if containsToken(techTail, "3d") || containsToken(techTail, "hsbs") || containsToken(techTail, "fsbs") ||
		containsToken(techTail, "sbs") || containsToken(techTail, "hou") || containsToken(techTail, "htab") ||
		containsToken(techTail, "ftab") || containsToken(techTail, "mvc") ||
		strings.Contains(normAudioTail, ".half.sbs.") || strings.Contains(normAudioTail, ".full.sbs.") ||
		strings.Contains(normAudioTail, ".half.ou.") || strings.Contains(normAudioTail, ".full.ou.") ||
		strings.Contains(normAudioTail, ".half.tab.") || strings.Contains(normAudioTail, ".full.tab.") {
		p.Flags = append(p.Flags, "3d")
	}
	if containsToken(techTail, "hc") || strings.Contains(techTail, "hardcoded") || strings.Contains(techTail, "korsub") ||
		containsToken(techTail, "hardsub") || containsToken(techTail, "hardsubs") || containsToken(techTail, "hardsubbed") ||
		strings.Contains(normAudioTail, ".hard.sub.") || strings.Contains(normAudioTail, ".hard.subs.") || strings.Contains(normAudioTail, ".hard.subbed.") {
		p.Flags = append(p.Flags, "hardcoded_subs")
	}
	if strings.Contains(techTail, "upscale") || strings.Contains(normalizeSeparators(afterAnchor), ".ai.upscale") || strings.Contains(techTail, "ai.4k") || strings.Contains(techTail, "ai-4k") {
		p.Flags = append(p.Flags, "ai_upscale")
	}
	// Samples, trailers and bonus material are never the feature itself.
	if containsToken(techTail, "sample") || containsToken(techTail, "trailer") || containsToken(techTail, "featurette") ||
		containsToken(techTail, "featurettes") || containsToken(techTail, "extras") ||
		strings.Contains(normAudioTail, ".bonus.disc.") || strings.Contains(normAudioTail, ".bonus.features.") ||
		strings.Contains(normAudioTail, ".behind.the.scenes.") || strings.Contains(normAudioTail, ".deleted.scenes.") {
		p.Flags = append(p.Flags, "sample")
	}
	p.Revision = parseReleaseRevision(techTail, low)
	if containsToken(techTail, "repack2") || containsToken(techTail, "repack3") || containsToken(techTail, "proper2") || containsToken(techTail, "proper3") {
		p.Flags = append(p.Flags, "repack2")
	}
	if containsToken(techTail, "repack") || containsToken(techTail, "repack2") || containsToken(techTail, "repack3") || containsToken(techTail, "rerip") {
		p.Flags = append(p.Flags, "repack")
	}
	if containsToken(techTail, "proper") || containsToken(techTail, "proper2") || containsToken(techTail, "proper3") {
		p.Flags = append(p.Flags, "proper")
	}
	if containsToken(techTail, "real") || reStandaloneVersion.MatchString(techTail) || reEpisodeRevision.MatchString(low) {
		p.Flags = append(p.Flags, "real")
	}
	if strings.Contains(low, "dual-audio") || strings.Contains(low, "dual.audio") || strings.Contains(low, "dual audio") {
		p.Flags = append(p.Flags, "dual_audio")
	}
	if containsToken(techTail, "uncensored") {
		p.Flags = append(p.Flags, "uncensored")
	}
	if containsToken(techTail, "hybrid") {
		p.Flags = append(p.Flags, "hybrid")
	}
	if containsToken(techTail, "batch") {
		p.Flags = append(p.Flags, "batch")
	}

	parsePackShape(low, &p)

	p.Group = extractReleaseGroup(stem)
	if g := strings.ToLower(p.Group); g != "" && (lowQualityGroups[g] || strings.HasPrefix(g, "yts.")) {
		p.Flags = append(p.Flags, "lq_group")
	}

	return p
}

// sliceTechTailAfterAnchor returns the technical tail after an episode or daily-date token,
// skipping free-text episode/guest titles between the anchor and resolution/source while keeping
// adjacent PROPER/REPACK/REAL revision tags.
func sliceTechTailAfterAnchor(low string, anchorStart, anchorEnd int) string {
	after := low[anchorEnd:]
	if stLoc := reEpisodeTech.FindStringIndex(after); stLoc != nil {
		start := leadTagStart(low, anchorEnd+stLoc[0], anchorEnd, episodeLeadTags)
		prefix := strings.TrimRight(low[anchorEnd:start], " ._-[]()")
		for _, fix := range []string{"real.proper", "real proper", "real.repack", "real repack", "repack3", "repack2", "repack", "rerip", "proper3", "proper2", "proper"} {
			if strings.HasSuffix(prefix, fix) {
				idx := strings.LastIndex(low[:start], fix)
				if idx > anchorEnd && strings.IndexByte(" ._-[]()", low[idx-1]) < 0 {
					continue
				}
				if idx >= anchorEnd {
					start = leadTagStart(low, idx, anchorEnd, episodeLeadTags)
					break
				}
			}
		}
		return low[start:]
	}
	if anchorStart > 0 {
		return low[anchorStart:]
	}
	return low
}

var (
	// Tags that sit between an episode number and the resolution ("S01E01.DV.HDR.2160p", "S01E01.EXTENDED.720p").
	episodeLeadTags = map[string]bool{
		"hdr": true, "hdr10": true, "hdr10plus": true, "hdr10p": true, "hdr10+": true, "dv": true, "dovi": true, "hlg": true,
		"extended": true, "uncut": true, "unrated": true, "uncensored": true,
	}
	// Tags some movie names carry before the year ("Movie.Title.EXTENDED.2001.1080p").
	movieLeadTags = map[string]bool{
		"extended": true, "unrated": true, "remastered": true, "imax": true, "proper": true, "repack": true,
	}
)

// leadTagStart walks back from start over a run of the given tags written directly before it.
func leadTagStart(low string, start, floor int, tags map[string]bool) int {
	const seps = " ._-(["
	for {
		j := start
		for j > floor && strings.IndexByte(seps, low[j-1]) >= 0 {
			j--
		}
		k := j
		for k > floor && strings.IndexByte(seps, low[k-1]) < 0 {
			k--
		}
		if k == j || !tags[low[k:j]] {
			return start
		}
		start = k
	}
}

// movieTagStart moves a movie's tech-tail start back over edition / fix tags written before the year,
// as long as some title is left in front of them.
func movieTagStart(low string, start int) int {
	if moved := leadTagStart(low, start, 0, movieLeadTags); strings.Trim(low[:moved], " ._-([") != "" {
		return moved
	}
	return start
}

var (
	episodeLanguageNames = map[string]bool{
		"english": true, "german": true, "deutsch": true, "french": true, "spanish": true, "castellano": true, "latino": true,
		"italian": true, "russian": true, "polish": true, "dutch": true, "portuguese": true, "hindi": true, "japanese": true,
		"korean": true, "chinese": true, "mandarin": true, "cantonese": true, "nordic": true, "swedish": true, "danish": true,
		"norwegian": true, "finnish": true,
	}
	episodeDubMarkers = map[string]bool{
		"dl": true, "multi": true, "dubbed": true, "dual": true, "truefrench": true, "vff": true, "vfq": true, "dublado": true,
	}
	episodeRevisionTokens = map[string]bool{
		"proper": true, "proper2": true, "proper3": true, "repack": true, "repack2": true, "repack3": true, "rerip": true, "real": true, "internal": true,
	}
)

// languageTagStart walks back from the tech tail of an episode name over language tags placed between the
// episode number and the resolution ("S01E02.GERMAN.DL.1080p"). A bare language word counts only when written
// as a release tag (an upper-case letter after the first, "GERMAN", "iTALiAN") or followed by a dub marker,
// so an episode title such as "Going.Dutch" is left alone.
func languageTagStart(stem, low string, start, floor int) int {
	if len(stem) != len(low) || start > len(low) || floor > start {
		return start
	}
	const seps = " ._-[]()"
	best, i, dub := start, start, false
	for i > floor {
		j := i
		for j > floor && strings.IndexByte(seps, low[j-1]) >= 0 {
			j--
		}
		k := j
		for k > floor && strings.IndexByte(seps, low[k-1]) < 0 {
			k--
		}
		if k == j {
			break
		}
		tok, raw := low[k:j], stem[k:j]
		switch {
		case episodeDubMarkers[tok]:
			dub = true
			best = k
		case episodeLanguageNames[tok] && (dub || strings.ToLower(raw[1:]) != raw[1:]):
			best = k
		case episodeRevisionTokens[tok]:
		default:
			return best
		}
		i = k
	}
	return best
}

// seasonPackAnchor locates the season token of a season pack ("Show.S01.1080p") when it precedes every
// resolution / source token, so a release group such as "-S8" at the end of a movie is never an anchor.
func seasonPackAnchor(low string) []int {
	loc := reSeasonOnly.FindStringIndex(low)
	if loc == nil || loc[0] == 0 {
		return nil
	}
	if st := reStrongTech.FindStringIndex(low); st != nil && st[0] < loc[0] {
		return nil
	}
	return loc
}

// widenToBracketGroups moves a tech-tail start back to the opening bracket of the group it sits in and
// over directly preceding square-bracket groups ("[BD][h264-1080p]"), never into the leading group tag.
func widenToBracketGroups(low string, start int) int {
	if open := strings.LastIndexAny(low[:start], "[("); open > 0 && !strings.ContainsAny(low[open:start], "])") {
		start = open
	}
	for {
		prev := strings.TrimRight(low[:start], " ")
		if !strings.HasSuffix(prev, "]") {
			return start
		}
		open := strings.LastIndex(prev, "[")
		if open <= 0 {
			return start
		}
		start = open
	}
}

// extractReleaseGroup extracts the scene/P2P/anime release group while stripping trailing
// tracker tags ([eztv], [rartv], [TGx]) and Usenet post-tags (-Obfuscated, -xpost, -NZBGeek)
// and preserving hyphenated P2P groups such as D-Z0N3 or YTS-MX.
func extractReleaseGroup(stem string) string {
	clean := strings.TrimSpace(stem)
	if m := reYTSGroup.FindStringSubmatch(clean); m != nil {
		return m[1]
	}
	clean = strings.TrimSpace(reTrailingJunk.ReplaceAllString(clean, ""))

	if m := reHyphenGroup.FindStringSubmatch(clean); len(m) == 2 {
		cand := m[1]
		parts := strings.Split(strings.ToLower(cand), "-")
		if len(parts) == 2 && !nonGroupTokens[strings.ToLower(cand)] && !nonGroupTokens[parts[0]] && !nonGroupTokens[parts[1]] && !isReleaseYear(parts[1]) {
			return cand
		}
	}
	if m := reGroup.FindStringSubmatch(clean); len(m) == 2 {
		cand := m[1]
		if !nonGroupTokens[strings.ToLower(cand)] && !isReleaseYear(cand) {
			return cand
		}
	}
	if m := reBracketGroup.FindStringSubmatch(clean); len(m) == 2 {
		cand := strings.TrimSpace(m[1])
		if !nonGroupTokens[strings.ToLower(cand)] && !isAllDigits(cand) {
			return cand
		}
	}
	return ""
}

func isReleaseYear(s string) bool {
	if len(s) != 4 || !isAllDigits(s) {
		return false
	}
	y, _ := strconv.Atoi(s)
	return y >= 1900 && y <= 2099
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parsePackShape detects multi-episode releases and season packs from the title.
func parsePackShape(low string, p *ParsedRelease) {
	if m := reMultiEp.FindStringSubmatch(low); m != nil {
		first, _ := strconv.Atoi(m[2])
		tail := m[3]
		nums := reEpNum.FindAllString(tail, -1)
		count := 0
		if len(nums) == 1 && strings.Contains(tail, "-") {
			// Range: S01E01-E10 / S01E01-10
			last, _ := strconv.Atoi(nums[0])
			if last > first {
				count = last - first + 1
			}
		} else if len(nums) > 0 {
			// Chained: S01E01E02E03
			count = 1 + len(nums)
		}
		if count > 1 && count <= maxPackEpisodes {
			p.EpisodeCount = count
		}
		return
	}
	if reSeasonEp.MatchString(low) {
		return // a single episode
	}
	if m := reSeasonRange.FindStringSubmatch(low); m != nil {
		a, b := m[1], m[2]
		if a == "" {
			a, b = m[3], m[4]
		}
		if a == "" {
			a, b = m[5], m[6]
		}
		start, _ := strconv.Atoi(a)
		end, _ := strconv.Atoi(b)
		if start > 0 && end > start && end < 100 {
			p.SeasonPack = true
			p.SeasonCount = end - start + 1
			return
		}
	}
	if m := reSeasonThenEp.FindStringSubmatch(low); m != nil && !isReleaseYear(m[1]) {
		return // a single episode written as "S01 - E05", "Season 1 Episode 5" or "S2 - 12"
	}
	if loc := reSeasonOnly.FindStringSubmatchIndex(low); loc != nil {
		// Require the season token to precede any resolution/source tag so a trailing release
		// group such as "-S8" on a movie is not mistaken for a season pack.
		if st := reStrongTech.FindStringIndex(low); st == nil || loc[0] < st[0] {
			n := ""
			if loc[2] >= 0 {
				n = low[loc[2]:loc[3]]
			} else if loc[4] >= 0 {
				n = low[loc[4]:loc[5]]
			}
			if v, _ := strconv.Atoi(n); v > 0 {
				p.SeasonPack = true
				return
			}
		}
	}
	if reCompletePack.MatchString(low) {
		p.SeasonPack = true
	}
}

// packEpisodes returns how many episodes the release's size should be divided across, and whether
// that number is an estimate. Movies and single episodes return (1, false).
func packEpisodes(rel ParsedRelease) (int, bool) {
	if rel.EpisodeCount > 1 {
		return min(rel.EpisodeCount, maxPackEpisodes), false
	}
	if rel.SeasonPack {
		return min(DefaultSeasonPackEpisodes*max(1, rel.SeasonCount), maxPackEpisodes), true
	}
	return 1, false
}

// Evaluate scores a single release against an IntentProfile with plain-English explanations.
func Evaluate(rel ParsedRelease, prof IntentProfile) DecisionVerdict {
	v := DecisionVerdict{
		Release:  rel,
		Accepted: true,
		Reasons:  []Reason{},
	}

	// 1. Hard-reject flags
	for _, flag := range rel.Flags {
		for _, bad := range prof.HardRejectFlags {
			if flag == bad {
				v.Accepted = false
				v.Reasons = append(v.Reasons, Reason{
					Rule:   "hard_reject",
					Impact: -100,
					Detail: "Rejected: " + hardRejectLabel(flag),
				})
			}
		}
	}

	// 2. Resolution check
	resAllowed := len(prof.AllowedRes) == 0
	for _, r := range prof.AllowedRes {
		if rel.Resolution == r {
			resAllowed = true
			break
		}
	}
	if !resAllowed {
		v.Accepted = false
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "resolution",
			Impact: -100,
			Detail: resolutionRejectDetail(rel.Resolution, prof),
		})
	} else if prof.PreferredRes != "" && rel.Resolution == prof.PreferredRes {
		v.Score += 40
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "resolution",
			Impact: 40,
			Detail: fmt.Sprintf("Matches target resolution (%s)", rel.Resolution),
		})
	} else if prof.PreferredRes != "" {
		if pts := fallbackResolutionScore(rel.Resolution, prof.PreferredRes); pts > 0 {
			v.Score += pts
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "resolution",
				Impact: pts,
				Detail: fmt.Sprintf("Allowed resolution (%s, target %s)", rel.Resolution, prof.PreferredRes),
			})
		}
	} else if prof.PreferredRes == "" {
		switch rel.Resolution {
		case "2160p":
			v.Score += 36
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "resolution",
				Impact: 36,
				Detail: "High-resolution release (2160p)",
			})
		case "1080p":
			v.Score += 35
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "resolution",
				Impact: 35,
				Detail: "High-resolution release (1080p)",
			})
		case "720p":
			v.Score += 20
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "resolution",
				Impact: 20,
				Detail: "Standard HD release (720p)",
			})
		case "480p":
			v.Score += 8
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "resolution",
				Impact: 8,
				Detail: "SD release (480p)",
			})
		}
	}

	// 3. Size ceiling & suspiciously tiny micro-file guard. MaxSizeGB is a per-episode (or per-movie) limit:
	// a multi-episode release or season pack is held to MaxSizeGB x episodes. When the pack's episode count is
	// unknown, DefaultSeasonPackEpisodes per season is assumed. Movies and single episodes are unchanged.
	eps, estimated := packEpisodes(rel)
	limit := prof.MaxSizeGB * float64(eps)
	packLabel := ""
	if eps > 1 {
		if estimated {
			packLabel = fmt.Sprintf("season pack, ~%d episodes assumed", eps)
		} else {
			packLabel = fmt.Sprintf("%d episodes", eps)
		}
	}
	if prof.MaxSizeGB > 0 && rel.SizeGB > 0 && rel.SizeGB > limit {
		v.Accepted = false
		detail := fmt.Sprintf("Rejected: %.1f GB exceeds profile limit of %.1f GB", rel.SizeGB, prof.MaxSizeGB)
		if eps > 1 {
			detail = fmt.Sprintf("Rejected: %.1f GB exceeds pack limit of %.1f GB (%.1f GB x %s)", rel.SizeGB, limit, prof.MaxSizeGB, packLabel)
		}
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "max_size",
			Impact: -100,
			Detail: detail,
		})
	} else {
		if prof.MaxSizeGB > 0 && rel.SizeGB > 0 && eps > 1 {
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "max_size",
				Impact: 0,
				Detail: fmt.Sprintf("Within pack limit: %.1f GB of %.1f GB (%.1f GB x %s)", rel.SizeGB, limit, prof.MaxSizeGB, packLabel),
			})
		}
		// Sanity checks use the per-episode size only when the episode count is known; an assumed count
		// could wrongly flag a genuine short season as tiny.
		perItem := rel.SizeGB
		if eps > 1 && !estimated {
			perItem = rel.SizeGB / float64(eps)
		}
		if perItem > 0 && (rel.Resolution == "2160p" || rel.Resolution == "1080p") {
			if perItem < 0.15 {
				v.Score -= 25
				v.Reasons = append(v.Reasons, Reason{
					Rule:   "size_sanity",
					Impact: -25,
					Detail: fmt.Sprintf("Suspiciously tiny file (%.2f GB) for %s — possible sample or fake", perItem, rel.Resolution),
				})
			} else if rel.Resolution == "2160p" && rel.Source == "remux" && perItem < 3.0 {
				v.Score -= 20
				v.Reasons = append(v.Reasons, Reason{
					Rule:   "size_sanity",
					Impact: -20,
					Detail: fmt.Sprintf("Suspiciously small 4K Remux (%.1f GB)", perItem),
				})
			}
		}
	}

	// 4. Source preference ladder
	for i, src := range prof.PreferredSources {
		if rel.Source == src {
			pts := max(10, 30-(i*8))
			v.Score += pts
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "source",
				Impact: pts,
				Detail: fmt.Sprintf("Preferred source tier #%d (%s)", i+1, rel.Source),
			})
			break
		}
	}

	// 5. HDR / Dolby Vision (prefer DV + HDR10+/HDR10 fallback & HDR10+ over DV-only Profile 5)
	if prof.PreferHDR && len(rel.HDR) > 0 {
		hasDV := containsSlice(rel.HDR, "DV")
		hasHDR10Plus := containsSlice(rel.HDR, "HDR10+")
		noFallback := containsSlice(rel.Flags, "dv_no_fallback")
		pts := 15
		detail := fmt.Sprintf("Includes %s", strings.Join(rel.HDR, " + "))
		switch {
		case hasDV && hasHDR10Plus:
			pts = 26
			detail = fmt.Sprintf("Includes %s (dynamic HDR10+ fallback)", strings.Join(rel.HDR, " + "))
		case hasDV && !noFallback:
			pts = 24
			detail = fmt.Sprintf("Includes %s (compatible HDR fallback)", strings.Join(rel.HDR, " + "))
		case hasHDR10Plus:
			pts = 18
			detail = "Includes HDR10+ dynamic metadata"
		case hasDV && noFallback:
			pts = 12
			detail = "Includes DV only (Profile 5 — no HDR10 fallback; may show purple/green on non-DV screens)"
		}
		v.Score += pts
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "hdr",
			Impact: pts,
			Detail: detail,
		})
	}

	// 6. Tiered audio preference (Lossless Object > Lossless Surround > Streaming Object > Lossy Surround)
	if prof.PreferAtmos && len(rel.Audio) > 0 {
		hasAtmos := containsSlice(rel.Audio, "Atmos")
		hasTrueHD := containsSlice(rel.Audio, "TrueHD")
		hasDTSX := containsSlice(rel.Audio, "DTS:X")
		hasLosslessSurround := hasTrueHD || containsSlice(rel.Audio, "DTS-HD MA") || containsSlice(rel.Audio, "FLAC") || containsSlice(rel.Audio, "LPCM")
		hasDDPSurround := containsSlice(rel.Audio, "DDP7.1") || containsSlice(rel.Audio, "DDP5.1")
		switch {
		case (hasTrueHD && hasAtmos) || hasDTSX:
			v.Score += 22
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "audio",
				Impact: 22,
				Detail: fmt.Sprintf("Lossless object audio (%s)", strings.Join(rel.Audio, ", ")),
			})
		case hasLosslessSurround:
			v.Score += 18
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "audio",
				Impact: 18,
				Detail: fmt.Sprintf("Lossless surround audio (%s)", strings.Join(rel.Audio, ", ")),
			})
		case hasAtmos:
			v.Score += 12
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "audio",
				Impact: 12,
				Detail: fmt.Sprintf("Streaming object audio (%s)", strings.Join(rel.Audio, ", ")),
			})
		case hasDDPSurround:
			v.Score += 6
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "audio",
				Impact: 6,
				Detail: fmt.Sprintf("Surround audio (%s)", strings.Join(rel.Audio, ", ")),
			})
		}
	}

	// 7. Compact codec preference vs. optional Avoid HD x265 (TRaSH Golden Rule)
	if prof.PreferCompactCodec && (rel.Codec == "hevc" || rel.Codec == "av1" || rel.Codec == "vvc") {
		v.Score += 12
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "codec",
			Impact: 12,
			Detail: fmt.Sprintf("Efficient direct-play codec (%s)", strings.ToUpper(rel.Codec)),
		})
	} else if prof.AvoidHDX265 && (rel.Resolution == "1080p" || rel.Resolution == "720p") && rel.Codec == "hevc" && rel.Source != "remux" {
		v.Score -= 15
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "avoid_hd_x265",
			Impact: -15,
			Detail: fmt.Sprintf("Deprioritized %s HEVC/x265 re-encode (Avoid HD x265 rule prefers x264)", rel.Resolution),
		})
	}

	// 7b. Soft low-bitrate micro-encode group penalty on Quality profiles (never penalizes Compact/Space-Saver profiles).
	if !prof.PreferCompactCodec && containsSlice(rel.Flags, "lq_group") {
		v.Score -= 18
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "lq_group",
			Impact: -18,
			Detail: fmt.Sprintf("Low-bitrate micro-encode group (%s) — deprioritized on quality profiles", rel.Group),
		})
	}

	// 7c. Streaming service quality tie-breaker for WEB-DL releases
	if rel.Source == "web-dl" && rel.StreamingService != "" {
		pts := 2
		tier := "Streaming source"
		switch rel.StreamingService {
		case "Bravia Core", "Movies Anywhere", "Apple TV+":
			pts = 6
			tier = "High-bitrate streaming source"
		case "Amazon", "Disney+", "Netflix", "Max":
			pts = 4
			tier = "Tier-1 streaming source"
		}
		v.Score += pts
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "streaming_service",
			Impact: pts,
			Detail: fmt.Sprintf("%s (%s)", tier, rel.StreamingService),
		})
	}

	// 7d. Hybrid release tie-breaker (combines best video & audio sources)
	if containsSlice(rel.Flags, "hybrid") && (rel.Source == "remux" || rel.Source == "bluray" || rel.Source == "web-dl") {
		v.Score += 4
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "hybrid",
			Impact: 4,
			Detail: "Hybrid release (combines best video and audio sources)",
		})
	}

	// 7e. A colorized version is not the film as made; it is grabbed only when nothing else of its quality is there.
	if rel.Edition == "Colorized" {
		v.Score -= 15
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "edition",
			Impact: -15,
			Detail: "Colorized version of a black-and-white film",
		})
	}

	// 8. Repack / Proper / REAL fix-release bonus. A later revision than the tag alone implies
	// (REPACK3, v3) earns one point more per step, so it always outscores the fix it replaces.
	if bonus, detail := fixReleaseBonus(rel); bonus > 0 {
		v.Score += bonus
		v.Reasons = append(v.Reasons, Reason{Rule: "fix_release", Impact: bonus, Detail: detail})
	}

	// 9. Preferred protocol bonus (Usenet vs Torrent)
	prefProto := NormalizeProtocol(prof.PreferredProtocol)
	relProto := NormalizeProtocol(rel.Protocol)
	if prefProto != "" && relProto != "" && prefProto == relProto {
		label := "Usenet"
		if prefProto == "torrent" {
			label = "Torrent"
		}
		v.Score += 10
		v.Reasons = append(v.Reasons, Reason{
			Rule:   "protocol",
			Impact: 10,
			Detail: fmt.Sprintf("Matches preferred protocol (%s)", label),
		})
	}

	// 10. Language preference / dubbed-release ranking
	if len(rel.Languages) > 0 {
		hasMultiOrDual := containsSlice(rel.Languages, "multi") || containsSlice(rel.Languages, "dual")
		if len(prof.WantedLanguages) > 0 {
			matchedLang := hasMultiOrDual
			if !matchedLang {
				for _, want := range prof.WantedLanguages {
					if containsSlice(rel.Languages, strings.ToLower(strings.TrimSpace(want))) {
						matchedLang = true
						break
					}
				}
			}
			if matchedLang {
				v.Score += 8
				v.Reasons = append(v.Reasons, Reason{
					Rule:   "language",
					Impact: 8,
					Detail: fmt.Sprintf("Matches preferred language (%s)", strings.Join(rel.Languages, ", ")),
				})
			} else {
				v.Score -= 35
				v.Reasons = append(v.Reasons, Reason{
					Rule:   "language",
					Impact: -35,
					Detail: fmt.Sprintf("Release language (%s) does not match profile preference", strings.Join(rel.Languages, ", ")),
				})
			}
		} else if !hasMultiOrDual && !containsSlice(rel.Languages, "english") {
			v.Score -= 30
			v.Reasons = append(v.Reasons, Reason{
				Rule:   "language",
				Impact: -30,
				Detail: fmt.Sprintf("Single-language dubbed/foreign release (%s)", strings.Join(rel.Languages, ", ")),
			})
		}
	}

	if v.Accepted {
		v.Summary = fmt.Sprintf("Accepted (score %d) for %s", v.Score, prof.Name)
	} else {
		v.Summary = fmt.Sprintf("Rejected for %s", prof.Name)
	}
	return v
}

// parseLanguages extracts unmistakable audio language tags strictly from the technical tail
// so movie titles like "The French Dispatch" never trigger false positives.
func parseLanguages(techTail, normAudioTail string) []string {
	if strings.TrimSpace(techTail) == "" {
		return nil
	}
	// Strip subtitle-only "multi-subs" / "multisubs" markers before checking for multi-audio.
	cleanTail := strings.NewReplacer("multi-subs", " ", "multi.subs", " ", "multi subs", " ", "multisubs", " ", "multi_subs", " ").Replace(techTail)
	var langs []string
	add := func(lang string) {
		if !containsSlice(langs, lang) {
			langs = append(langs, lang)
		}
	}
	if containsToken(cleanTail, "english") {
		add("english")
	}
	if containsToken(cleanTail, "german") || containsToken(cleanTail, "deutsch") {
		add("german")
	}
	if containsToken(cleanTail, "french") {
		add("french")
	}
	if containsToken(cleanTail, "truefrench") || containsToken(cleanTail, "vff") || containsToken(cleanTail, "vfq") {
		add("french")
		add("dubbed")
	}
	if containsToken(cleanTail, "spanish") || containsToken(cleanTail, "castellano") || containsToken(cleanTail, "latino") {
		add("spanish")
	}
	if containsToken(cleanTail, "italian") {
		add("italian")
	}
	if containsToken(cleanTail, "russian") {
		add("russian")
	}
	if containsToken(cleanTail, "polish") {
		add("polish")
	}
	if containsToken(cleanTail, "dutch") {
		add("dutch")
	}
	if containsToken(cleanTail, "portuguese") {
		add("portuguese")
	}
	if containsToken(cleanTail, "dublado") {
		add("portuguese")
		add("dubbed")
	}
	if containsToken(cleanTail, "hindi") {
		add("hindi")
	}
	if containsToken(cleanTail, "japanese") {
		add("japanese")
	}
	if containsToken(cleanTail, "korean") {
		add("korean")
	}
	if containsToken(cleanTail, "chinese") || containsToken(cleanTail, "mandarin") || containsToken(cleanTail, "cantonese") {
		add("chinese")
	}
	if containsToken(cleanTail, "nordic") || containsToken(cleanTail, "swedish") || containsToken(cleanTail, "danish") || containsToken(cleanTail, "norwegian") || containsToken(cleanTail, "finnish") {
		add("nordic")
	}
	if containsToken(cleanTail, "dubbed") {
		add("dubbed")
	}
	if containsToken(cleanTail, "multi") {
		add("multi")
	}
	// Dual audio: explicit dual/dual-audio, or scene ".dl." paired with a language tag (never "web-dl").
	noWebDL := strings.NewReplacer(".web.dl.", ".", ".web-dl.", ".", "web-dl", " ", "web.dl", " ").Replace(normAudioTail)
	if strings.Contains(normAudioTail, ".dual.audio.") || containsToken(cleanTail, "dual") || (len(langs) > 0 && strings.Contains(noWebDL, ".dl.")) {
		add("dual")
	}
	return langs
}

// hardRejectLabels words each hard-reject flag the way a user would describe the release.
var hardRejectLabels = map[string]string{
	"cam":            "camera recording made in a cinema (CAM)",
	"ts":             "telesync cinema recording (TS)",
	"screener":       "screener copy, not a retail release",
	"br_disk":        "full disc image or disc folder, not a single playable file",
	"3d":             "3D release",
	"hardcoded_subs": "subtitles are burned into the picture",
	"ai_upscale":     "AI upscale of a lower-resolution source",
	"sample":         "sample, trailer or bonus material, not the full feature",
	"dv_no_fallback": "Dolby Vision without an HDR10 fallback (wrong colours on screens without Dolby Vision)",
}

func hardRejectLabel(flag string) string {
	if label, ok := hardRejectLabels[flag]; ok {
		return label
	}
	return "release is marked " + strings.ReplaceAll(flag, "_", " ")
}

func resolutionRejectDetail(resolution string, prof IntentProfile) string {
	allowed := strings.Join(prof.AllowedRes, " or ")
	if resolution == "" || resolution == "unknown" {
		return fmt.Sprintf("Rejected: the release name states no resolution; profile '%s' needs %s", prof.Name, allowed)
	}
	if resolution == "480p" {
		resolution = "SD (480p/576p)"
	}
	return fmt.Sprintf("Rejected: resolution %s is not allowed by profile '%s' (needs %s)", resolution, prof.Name, allowed)
}

// Rank evaluates and sorts candidates best-first (accepted before rejected, then highest score).
func Rank(candidates []CandidateInput, prof IntentProfile) []DecisionVerdict {
	verdicts := make([]DecisionVerdict, 0, len(candidates))
	for _, c := range candidates {
		rel := Parse(c.Title, c.SizeGB)
		rel.Protocol = NormalizeProtocol(c.Protocol)
		if c.EpisodeCount > 1 && (rel.SeasonPack || rel.EpisodeCount > 1) {
			rel.EpisodeCount = min(c.EpisodeCount, maxPackEpisodes)
		}
		verdicts = append(verdicts, Evaluate(rel, prof))
	}
	sort.SliceStable(verdicts, func(i, j int) bool {
		if verdicts[i].Accepted != verdicts[j].Accepted {
			return verdicts[i].Accepted
		}
		if verdicts[i].Score != verdicts[j].Score {
			return verdicts[i].Score > verdicts[j].Score
		}
		// Equal scores fall back to the release itself so the order never depends on indexer response order.
		a, b := verdicts[i].Release, verdicts[j].Release
		if a.Revision != b.Revision {
			return a.Revision > b.Revision
		}
		if a.Raw != b.Raw {
			return a.Raw < b.Raw
		}
		if a.SizeGB != b.SizeGB {
			return a.SizeGB < b.SizeGB
		}
		return a.Protocol < b.Protocol
	})
	return verdicts
}

// maxRevisionBonus caps the extra points for later revisions so a made-up "v9" cannot buy a quality tier.
const maxRevisionBonus = 3

func fixReleaseBonus(rel ParsedRelease) (int, string) {
	fixed := containsSlice(rel.Flags, "repack") || containsSlice(rel.Flags, "proper")
	bonus, base, detail := 0, 0, ""
	switch {
	case containsSlice(rel.Flags, "real"):
		bonus, base, detail = 7, 2, "REAL / v2 verified fix release"
		if fixed {
			base = 3
		}
	case containsSlice(rel.Flags, "repack2"):
		bonus, base, detail = 6, 3, "REPACK2/PROPER2 revision fix release"
	case fixed:
		bonus, base, detail = 5, 2, "REPACK/PROPER fix release"
	}
	if bonus > 0 && rel.Revision > base {
		bonus += min(rel.Revision-base, maxRevisionBonus)
	}
	return bonus, detail
}

func resolutionTier(res string) int {
	switch res {
	case "480p":
		return 1
	case "720p":
		return 2
	case "1080p":
		return 3
	case "2160p":
		return 4
	default:
		return 0
	}
}

func fallbackResolutionScore(actual, preferred string) int {
	at, pt := resolutionTier(actual), resolutionTier(preferred)
	if at == 0 || pt == 0 {
		return 0
	}
	dist := pt - at
	if dist < 0 {
		dist = -dist
	}
	pts := 18 - 6*dist
	if pts < 4 {
		pts = 4
	}
	if at > pt {
		pts += 3
	}
	return pts
}

func normalizeSeparators(s string) string {
	return "." + strings.NewReplacer(" ", ".", "-", ".", "_", ".", "[", ".", "]", ".", "(", ".", ")", ".").Replace(s) + "."
}

func containsToken(s, token string) bool {
	return strings.Contains(normalizeSeparators(s), "."+token+".")
}

func containsSlice(items []string, target string) bool {
	for _, it := range items {
		if it == target {
			return true
		}
	}
	return false
}
