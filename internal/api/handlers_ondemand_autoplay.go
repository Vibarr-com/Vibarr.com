package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
)

// discoverFlightGroup deduplicates concurrent indexer searches for the same Library title/episode
// so multiple household viewers clicking Play at once never stampede configured indexers.
type discoverFlight struct {
	done chan struct{}
	res  discoverSourcesOutcome
	err  error
}

type discoverSourcesOutcome struct {
	Sources         []ondemand.StreamSource
	DiscoveredCount int
	TotalCandidates int
	Query           string
	Message         string
}

var (
	ondemandFlightMu sync.Mutex
	ondemandFlights  = map[string]*discoverFlight{}
)

// ScoreOnDemandRelease ranks a candidate release specifically for instant playback (not archival).
// Returns (score, cleanViewerQualityLabel, reject).
func ScoreOnDemandRelease(
	releaseTitle string,
	proto string,
	mediaType string,
	sizeBytes int64,
	seeders int,
	seedersKnown bool,
	cfg ondemand.Config,
	vpnConnected bool,
	caps player.ClientCaps,
) (int, string, bool) {
	low := strings.ToLower(strings.TrimSpace(releaseTitle))
	if low == "" || strings.Contains(low, ".exe") || strings.Contains(low, ".iso") || strings.Contains(low, "sample.") {
		return 0, "", true
	}

	sizeGB := float64(sizeBytes) / (1024 * 1024 * 1024)
	parsed := decision.Parse(releaseTitle, sizeGB)
	for _, fl := range parsed.Flags {
		switch fl {
		case "cam", "ts", "screener", "br_disk", "sample", "3d":
			return 0, "", true
		case "dv_no_fallback":
			// Dolby Vision Profile 5 renders green/purple in standard browsers without DV support.
			if !caps.IsAppleSafari {
				return 0, "", true
			}
		}
	}

	if sizeBytes > 0 {
		// Reject suspiciously tiny files (usually samples or fakes).
		if mediaType == "tv" && sizeGB < 0.06 {
			return 0, "", true
		}
		if mediaType == "movie" && sizeGB < 0.25 {
			return 0, "", true
		}
	}

	score := 0

	// 1. Resolution vs owner's streaming quality priority.
	res := strings.ToLower(parsed.Resolution)
	switch cfg.StreamQuality {
	case ondemand.StreamQuality4KBest:
		switch res {
		case "2160p":
			score += 75
		case "1080p":
			score += 42
		case "720p":
			score += 12
		default:
			score += 5
		}
		if len(parsed.HDR) > 0 {
			score += 14
		}
	case ondemand.StreamQuality720pSaver:
		switch res {
		case "720p":
			score += 68
		case "1080p":
			score += 36
		case "480p":
			score += 18
		case "2160p":
			score -= 22
		default:
			score += 8
		}
	default: // 1080p_fast (default: fastest start + cleanest browser direct play)
		switch res {
		case "1080p":
			score += 66
		case "720p":
			score += 38
		case "2160p":
			score += 16
		case "480p":
			score -= 8
		default:
			score += 10
		}
	}

	// 2. Source format: WEB-DL / WEBRip start fastest and play cleanly everywhere; Remux is heavy.
	switch parsed.Source {
	case "web-dl":
		score += 34
	case "webrip":
		score += 26
	case "bluray":
		score += 16
	case "hdtv":
		score += 10
	case "remux":
		if cfg.StreamQuality == ondemand.StreamQuality4KBest {
			score += 4
		} else {
			score -= 36
		}
	}

	// 3. Video codec compatibility with the requesting browser/device.
	switch parsed.Codec {
	case "h264":
		score += 28
	case "hevc":
		if caps.SupportsHEVC || caps.IsAppleSafari {
			score += 20
		} else {
			score += 4
		}
	case "av1":
		if caps.SupportsAV1 {
			score += 14
		} else {
			score -= 12
		}
	case "vvc":
		score -= 25
	}

	// 3b. Release language preference: strongly prefer releases matching the viewer's language,
	// mildly deprioritize DUAL/MULTI when a pure match exists, and heavily penalize foreign-only dubs.
	score += scoreReleaseLanguage(releaseTitle, caps.PreferredAudioLang)

	// 4. Audio codec compatibility (AAC and DDP5.1/AC3 both stream smoothly; lossless TrueHD/DTS-HD are heavier).
	hasAAC, hasDDP, hasLossless := false, false, false
	for _, a := range parsed.Audio {
		switch a {
		case "AAC":
			hasAAC = true
		case "DDP5.1", "AC3":
			hasDDP = true
		case "TrueHD", "DTS-HD MA", "Atmos":
			hasLossless = true
		}
	}
	if hasDDP || hasAAC {
		score += 14
	}
	if hasLossless && cfg.StreamQuality != ondemand.StreamQuality4KBest {
		score -= 16
	}
	// Prefer clean mainstream streaming WEB-DLs over regional re-encodes when all else is equal.
	relTokens := splitReleaseLangTokens(releaseTitle)
	for _, prov := range []string{"amzn", "nf", "dsnp", "atvp", "hmax", "pmtp", "pcok", "hulu", "stan"} {
		if relTokens[prov] {
			score += 8
			break
		}
	}

	// 5. Practical streaming bitrate/size bands (fast start, minimal rolling cache churn).
	if sizeGB > 0 {
		if mediaType == "tv" {
			switch cfg.StreamQuality {
			case ondemand.StreamQuality720pSaver:
				if sizeGB >= 0.15 && sizeGB <= 1.8 {
					score += 24
				} else if sizeGB > 4.0 {
					score -= 24
				}
			case ondemand.StreamQuality4KBest:
				if sizeGB >= 1.5 && sizeGB <= 12.0 {
					score += 24
				} else if sizeGB > 22.0 {
					score -= 14
				}
			default:
				if sizeGB >= 0.25 && sizeGB <= 4.5 {
					score += 26
				} else if sizeGB > 4.5 && sizeGB <= 8.5 {
					score += 8
				} else if sizeGB > 11.0 {
					score -= 28
				}
			}
		} else {
			switch cfg.StreamQuality {
			case ondemand.StreamQuality720pSaver:
				if sizeGB >= 0.6 && sizeGB <= 3.5 {
					score += 24
				} else if sizeGB > 8.0 {
					score -= 28
				}
			case ondemand.StreamQuality4KBest:
				if sizeGB >= 5.0 && sizeGB <= 30.0 {
					score += 24
				} else if sizeGB > 55.0 {
					score -= 16
				}
			default:
				if sizeGB >= 1.2 && sizeGB <= 10.0 {
					score += 26
				} else if sizeGB > 10.0 && sizeGB <= 18.0 {
					score += 8
				} else if sizeGB > 25.0 {
					score -= 30
				}
			}
		}
	}

	// 6. Protocol & VPN preference.
	switch cfg.PreferProtocol {
	case ondemand.PreferProtocolUsenet:
		if proto == "usenet" {
			score += 40
		}
	case ondemand.PreferProtocolTorrent:
		if proto == "torrent" && vpnConnected {
			score += 40
		}
	default:
		if proto == "usenet" {
			if !vpnConnected {
				score += 45
			} else {
				score += 18
			}
		}
	}
	if proto == "torrent" {
		if seeders > 0 {
			score += min(seeders, 25)
		} else if seedersKnown {
			score -= 25
		}
	}

	// Build a clean viewer-safe quality label (zero scene group, release title, or indexer leakage).
	parts := []string{}
	switch res {
	case "2160p":
		parts = append(parts, "4K")
	case "1080p", "720p", "480p":
		parts = append(parts, strings.ToUpper(res))
	default:
		parts = append(parts, "HD")
	}
	if len(parsed.HDR) > 0 {
		parts = append(parts, parsed.HDR[0])
	}
	if hasDDP || hasLossless {
		parts = append(parts, "5.1")
	}
	label := strings.Join(parts, " · ")
	return score, label, false
}

// scoreReleaseLanguage favors releases that match the viewer's preferred language (default English).
func scoreReleaseLanguage(releaseTitle, preferredLang string) int {
	want := player.NormalizeAudioLang(preferredLang)
	if want == "" {
		want = "en"
	}
	tokens := splitReleaseLangTokens(releaseTitle)
	if len(tokens) == 0 {
		return 0
	}
	has := func(list ...string) bool {
		for _, k := range list {
			if tokens[k] {
				return true
			}
		}
		return false
	}

	isDualOrMulti := has("dual", "multi", "multilang")
	foreignMap := map[string][]string{
		"fr": {"french", "truefrench", "vff", "vfq", "vf2", "vfi", "subfrench"},
		"de": {"german", "deutsch"},
		"es": {"spanish", "castellano", "latino", "espanol"},
		"it": {"italian", "italiano", "ita"},
		"pt": {"portuguese", "portugues", "dublado", "ptbr", "nacional"},
		"ru": {"russian", "rus", "dub"},
		"pl": {"polish", "lektor", "pldub"},
		"nl": {"dutch", "flemish"},
		"hi": {"hindi", "tamil", "telugu"},
		"tr": {"turkish"},
		"sv": {"swedish", "nordic"},
		"no": {"norwegian"},
		"da": {"danish"},
		"cs": {"czech"},
		"hu": {"hungarian"},
		"ar": {"arabic"},
		"ja": {"japanese"},
		"ko": {"korean"},
		"zh": {"chinese", "mandarin", "cantonese"},
	}
	hasEngTag := has("english", "eng")

	if want == "en" {
		hasHardsubOrRegional := has(
			"arasub", "korsub", "chisub", "spasub", "fresub", "gersub", "subita",
			"hardsub", "hc", "vostfr", "tod",
		)
		hasForeignTag := false
		for _, keys := range foreignMap {
			if has(keys...) {
				hasForeignTag = true
				break
			}
		}
		switch {
		case hasForeignTag && !isDualOrMulti && !hasEngTag:
			return -95
		case hasHardsubOrRegional:
			return -60
		case hasForeignTag && isDualOrMulti:
			return -28
		case isDualOrMulti:
			return -18
		case hasEngTag:
			return 14
		default:
			return 10
		}
	}

	if keys, ok := foreignMap[want]; ok && has(keys...) {
		return 24
	}
	if isDualOrMulti {
		return 6
	}
	return 0
}

func splitReleaseLangTokens(s string) map[string]bool {
	out := map[string]bool{}
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out[cur.String()] = true
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// discoverOnDemandSourcesForTarget runs deduplicated indexer discovery for a verified Library item,
// applies strict hunt.MatchIdentity + playback-first scoring, prunes stale mismatched auto-discovered
// rows, and saves up to 8 top candidates into stream_sources.
func (s *Server) discoverOnDemandSourcesForTarget(
	ctx context.Context,
	mt string,
	titleID int64,
	epID int64,
	caps player.ClientCaps,
) (discoverSourcesOutcome, error) {
	if s.ondemand == nil || s.indexers == nil {
		return discoverSourcesOutcome{}, errors.New("on-demand indexer discovery unavailable")
	}
	key := fmt.Sprintf("%s:%d:%d", mt, titleID, epID)

	ondemandFlightMu.Lock()
	if fl, ok := ondemandFlights[key]; ok {
		ondemandFlightMu.Unlock()
		select {
		case <-fl.done:
			return fl.res, fl.err
		case <-ctx.Done():
			return discoverSourcesOutcome{}, ctx.Err()
		}
	}
	fl := &discoverFlight{done: make(chan struct{})}
	ondemandFlights[key] = fl
	ondemandFlightMu.Unlock()

	defer func() {
		close(fl.done)
		ondemandFlightMu.Lock()
		delete(ondemandFlights, key)
		ondemandFlightMu.Unlock()
	}()

	// Detach discovery from a single caller's cancellation so viewer #1 leaving doesn't abort viewer #2.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	var titleName, profile string
	var year int
	if err := s.db.ReadMain().QueryRowContext(runCtx,
		"SELECT title, year, COALESCE(profile, '') FROM titles WHERE id = ? AND media_type = ?",
		titleID, mt,
	).Scan(&titleName, &year, &profile); err != nil {
		fl.err = errors.New("title must be added to your library before streaming on demand")
		return discoverSourcesOutcome{}, fl.err
	}

	cleanTitle := cleanIndexerQueryTitle(titleName)
	query := cleanTitle
	target := hunt.TargetIdentity{
		Kind:  hunt.TargetMovieSlot,
		Title: titleName,
		Year:  year,
	}
	var season, epNum int
	if mt == "tv" {
		if err := s.db.ReadMain().QueryRowContext(runCtx,
			"SELECT season_number, episode_number FROM episodes WHERE id = ? AND title_id = ?",
			epID, titleID,
		).Scan(&season, &epNum); err != nil {
			fl.err = errors.New("episode not found in library")
			return discoverSourcesOutcome{}, fl.err
		}
		query = fmt.Sprintf("%s S%02dE%02d", cleanTitle, season, epNum)
		target = hunt.TargetIdentity{
			Kind:    hunt.TargetEpisode,
			Title:   titleName,
			Year:    year,
			Season:  season,
			Episode: epNum,
		}
	} else if year > 0 {
		query = fmt.Sprintf("%s %d", cleanTitle, year)
	}

	results, verdicts, searchErr := s.indexers.SearchAll(runCtx, query, profile)
	if searchErr != nil && len(results) == 0 {
		existing, _ := s.ondemand.Store().ListForLibrary(runCtx, mt, titleID, epID)
		fl.res = discoverSourcesOutcome{
			Sources: existing,
			Query:   query,
			Message: searchErr.Error(),
		}
		return fl.res, nil
	}

	filterMatched := func(in []indexers.SearchResult) []indexers.SearchResult {
		out := make([]indexers.SearchResult, 0, len(in))
		for _, res := range in {
			if ok, _ := hunt.MatchIdentity(res.Title, target); ok {
				out = append(out, res)
			}
		}
		return out
	}

	matchedResults := filterMatched(results)
	if len(matchedResults) == 0 && mt == "tv" && strings.Contains(titleName, ":") {
		if base := cleanIndexerQueryTitle(strings.SplitN(titleName, ":", 2)[0]); base != "" && base != cleanTitle {
			fallbackQ := fmt.Sprintf("%s S%02dE%02d", base, season, epNum)
			if fbRes, fbVerdicts, fbErr := s.indexers.SearchAll(runCtx, fallbackQ, profile); fbErr == nil && len(fbRes) > 0 {
				if fbMatched := filterMatched(fbRes); len(fbMatched) > 0 {
					matchedResults = fbMatched
					verdicts = fbVerdicts
					query = fallbackQ
				}
			}
		}
	}

	verdictAccept := map[string]bool{}
	for _, v := range verdicts {
		if k := strings.ToLower(strings.TrimSpace(v.Release.Raw)); k != "" {
			verdictAccept[k] = v.Accepted
		}
	}

	cfg := s.ondemand.Config(runCtx)
	vpn := s.ondemand.VPNStatus(runCtx)

	type scoredCand struct {
		res          indexers.SearchResult
		proto        string
		score        int
		qualityLabel string
	}
	cands := make([]scoredCand, 0, len(matchedResults))
	for _, res := range matchedResults {
		link := strings.TrimSpace(res.Link)
		if link == "" {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(res.Protocol))
		switch proto {
		case "newznab", "usenet", "nzb":
			proto = "usenet"
		case "torznab", "torrent":
			proto = "torrent"
		default:
			if strings.HasPrefix(strings.ToLower(link), "magnet:") || strings.Contains(strings.ToLower(link), ".torrent") {
				proto = "torrent"
			} else {
				proto = "usenet"
			}
		}
		sizeBytes := int64(res.SizeGB * 1024 * 1024 * 1024)
		sc, qLabel, reject := ScoreOnDemandRelease(res.Title, proto, mt, sizeBytes, res.Seeders, res.SeedersKnown, cfg, vpn.Connected, caps)
		if reject {
			continue
		}
		if verdictAccept[strings.ToLower(strings.TrimSpace(res.Title))] {
			sc += 25
		}
		cands = append(cands, scoredCand{res: res, proto: proto, score: sc, qualityLabel: qLabel})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })

	existing, _ := s.ondemand.Store().ListForLibrary(runCtx, mt, titleID, epID)
	seenURI := map[string]bool{}
	seenTitle := map[string]bool{}
	for _, ex := range existing {
		if ex.IndexerName != "" {
			if ok, _ := hunt.MatchIdentity(ex.ReleaseTitle, target); !ok {
				_ = s.ondemand.Store().DeleteSource(runCtx, ex.ID)
				continue
			}
		}
		seenURI[strings.TrimSpace(ex.SourceURI)] = true
		seenTitle[strings.ToLower(strings.TrimSpace(ex.ReleaseTitle))] = true
	}

	discovered := 0
	const maxAttach = 8
	for _, c := range cands {
		if discovered >= maxAttach {
			break
		}
		uri := strings.TrimSpace(c.res.Link)
		lowTitle := strings.ToLower(strings.TrimSpace(c.res.Title))
		if seenURI[uri] || (lowTitle != "" && seenTitle[lowTitle]) {
			continue
		}
		sizeBytes := int64(c.res.SizeGB * 1024 * 1024 * 1024)
		summary := fmt.Sprintf("Found on %s", c.res.IndexerName)
		if c.res.SizeGB > 0 {
			summary += fmt.Sprintf(" · %.2f GB", c.res.SizeGB)
		}
		if c.proto == "torrent" && c.res.SeedersKnown {
			summary += fmt.Sprintf(" · %d seeders", c.res.Seeders)
		}
		if _, err := s.ondemand.Store().UpsertSource(runCtx, ondemand.StreamSource{
			MediaType:           mt,
			TitleID:             titleID,
			EpisodeID:           epID,
			Protocol:            c.proto,
			ReleaseTitle:        strings.TrimSpace(c.res.Title),
			SourceURI:           uri,
			FileIndex:           -1,
			FileSize:            sizeBytes,
			IndexerName:         strings.TrimSpace(c.res.IndexerName),
			QualityLabel:        c.qualityLabel,
			HealthStatus:        "unknown",
			HealthSummary:       summary,
			StreamableContainer: true,
		}); err == nil {
			seenURI[uri] = true
			if lowTitle != "" {
				seenTitle[lowTitle] = true
			}
			discovered++
		}
	}

	updated, err := s.ondemand.Store().ListForLibrary(runCtx, mt, titleID, epID)
	if err != nil {
		fl.err = errors.New("could not load discovered stream sources")
		return discoverSourcesOutcome{}, fl.err
	}
	msg := ""
	if len(updated) == 0 {
		msg = fmt.Sprintf("No matching streamable releases found for %q.", query)
	}
	fl.res = discoverSourcesOutcome{
		Sources:         updated,
		DiscoveredCount: discovered,
		TotalCandidates: len(cands),
		Query:           query,
		Message:         msg,
	}
	return fl.res, nil
}

// buildOnDemandPlayPayload constructs the playback JSON response while strictly redacting
// internal release filenames, indexer names, protocol internals, and VPN IPs for non-owner viewers.
func buildOnDemandPlayPayload(
	user *auth.User,
	sess *ondemand.ActiveSession,
	src ondemand.StreamSource,
	hlsInfo player.LiveSessionInfo,
	dec player.PlaybackDecision,
	hasHLS bool,
	hudVPN ondemand.VPNStatusSnapshot,
	isOwner bool,
	hasBackupSources bool,
) map[string]any {
	snap := sess.Snapshot(hudVPN)
	qLabel := strings.TrimSpace(src.QualityLabel)
	if qLabel == "" {
		_, parsedLabel, _ := ScoreOnDemandRelease(src.ReleaseTitle, src.Protocol, src.MediaType, src.FileSize, 0, false, ondemand.DefaultConfig(), hudVPN.Connected, player.ClientCaps{})
		qLabel = parsedLabel
	}
	if qLabel == "" {
		qLabel = "HD"
	}

	outDec := dec
	mediaInfo := map[string]any{
		"duration_s": sess.Inspect.DurationSeconds,
		"container":  sess.Inspect.Container,
		"has_video":  len(sess.Inspect.Video) > 0,
		"has_audio":  len(sess.Inspect.Audio) > 0,
	}
	if isOwner {
		mediaInfo["file_name"] = sess.FileName
		mediaInfo["size_bytes"] = sess.FileSize
	} else {
		// Fail-closed guest redaction: hide scene release names, indexer names, protocol, swarm & cache telemetry.
		snap.ReleaseTitle = ""
		snap.FileName = qLabel + " · Stream"
		snap.FileSize = 0
		snap.Protocol = ""
		snap.IsRAR = false
		snap.Peers = 0
		snap.Seeds = 0
		snap.WebSeeds = 0
		snap.DownloadRate = 0
		snap.BufferedPct = 0
		snap.CacheUsedMB = 0
		snap.CacheCapMB = 0
		snap.VPN = ondemand.VPNStatusSnapshot{}
		outDec.Reason = ""
	}

	resp := map[string]any{
		"session":            snap,
		"source_id":          src.ID,
		"quality_label":      qLabel,
		"has_backup_sources": hasBackupSources,
		"decision":           outDec,
		"direct_url":         "/api/v1/ondemand/sessions/" + sess.ID + "/stream",
		"fmp4_url":           "/api/v1/ondemand/sessions/" + sess.ID + "/fmp4",
		"media":              mediaInfo,
	}
	if isOwner {
		resp["vpn"] = hudVPN
	}
	if hasHLS {
		if !isOwner {
			hlsInfo.Title, hlsInfo.Reason = "", ""
		}
		resp["hls_session"] = liveSessionForViewer(hlsInfo, user)
		resp["playlist_url"] = hlsInfo.PlaylistURL
	}
	return resp
}

// handleOnDemandAutoPlay delivers a Plex/Debrid/NZBDav-grade 1-click streaming experience:
// discovers strictly-matched releases if needed, ranks them for instant browser playback,
// silently health-cascades through candidates in bounded parallel waves, skips dead/compressed
// archives automatically, enforces fail-closed guest VPN & redaction boundaries, and immediately
// returns a ready-to-play stream.
func (s *Server) handleOnDemandAutoPlay(w http.ResponseWriter, r *http.Request) {
	if s.ondemand == nil {
		writeError(w, http.StatusServiceUnavailable, "on-demand manager unavailable")
		return
	}
	if !s.checkOnDemandCoolOff(w, r, 15) {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user == nil || user.ID <= 0 {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	isOwner := hasOwnerPrivilege(user)
	cfg := s.ondemand.Config(r.Context())
	if !cfg.Enabled() {
		writeError(w, http.StatusConflict, ondemand.ErrOnDemandDisabled.Error())
		return
	}
	if !isOwner && !user.CanStreamOnDemand {
		writeError(w, http.StatusForbidden, ondemand.ErrUserNotAllowed.Error())
		return
	}
	if blocked, pStatus, pCode, pDetail := s.CheckPlaybackPolicy(r.Context(), user); blocked {
		writeJSON(w, pStatus, map[string]string{"error": pDetail, "code": pCode, "detail": pDetail})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req struct {
		MediaType        string             `json:"media_type"`
		TitleID          int64              `json:"title_id"`
		EpisodeID        int64              `json:"episode_id"`
		Quality          string             `json:"quality"`
		StartS           float64            `json:"start_s"`
		AcknowledgeNoVPN bool               `json:"acknowledge_no_vpn"`
		DontShowAgain    bool               `json:"dont_show_again"`
		ExcludeSourceIDs []int64            `json:"exclude_source_ids"`
		Client           *player.ClientCaps `json:"client"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if math.IsNaN(req.StartS) || math.IsInf(req.StartS, 0) || req.StartS < 0 {
		req.StartS = 0
	}
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	if (mt != "movie" && mt != "tv") || req.TitleID <= 0 {
		writeError(w, http.StatusBadRequest, "title must be in your library (media_type and title_id required)")
		return
	}
	if mt == "tv" && req.EpisodeID <= 0 {
		writeError(w, http.StatusBadRequest, "choose an episode to play")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, mt, req.TitleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	// Verify Library-first invariant before doing any work.
	var titleName string
	var year int
	if err := s.db.ReadMain().QueryRowContext(r.Context(),
		"SELECT title, year FROM titles WHERE id = ? AND media_type = ?",
		req.TitleID, mt,
	).Scan(&titleName, &year); err != nil {
		writeError(w, http.StatusNotFound, "title must be added to your library before streaming on demand")
		return
	}
	target := hunt.TargetIdentity{Kind: hunt.TargetMovieSlot, Title: titleName, Year: year}
	if mt == "tv" {
		var se, ep int
		if err := s.db.ReadMain().QueryRowContext(r.Context(),
			"SELECT season_number, episode_number FROM episodes WHERE id = ? AND title_id = ?",
			req.EpisodeID, req.TitleID,
		).Scan(&se, &ep); err != nil {
			writeError(w, http.StatusNotFound, "episode not found in library")
			return
		}
		target = hunt.TargetIdentity{Kind: hunt.TargetEpisode, Title: titleName, Year: year, Season: se, Episode: ep}
	}

	caps := player.ClientCapsFromUserAgent(r.UserAgent())
	if req.Client != nil {
		caps = *req.Client
	}

	excluded := map[int64]bool{}
	for _, eid := range req.ExcludeSourceIDs {
		if eid > 0 {
			excluded[eid] = true
		}
	}

	// 1. Load saved sources (auto-pruning stale mismatched indexer entries).
	sources, _ := s.ondemand.Store().ListForLibrary(r.Context(), mt, req.TitleID, req.EpisodeID)
	validSources := make([]ondemand.StreamSource, 0, len(sources))
	hasEligible := false
	for _, src := range sources {
		if src.IndexerName != "" {
			if ok, _ := hunt.MatchIdentity(src.ReleaseTitle, target); !ok {
				_ = s.ondemand.Store().DeleteSource(r.Context(), src.ID)
				continue
			}
		}
		validSources = append(validSources, src)
		if src.HealthStatus != "dead" && src.StreamableContainer && !excluded[src.ID] {
			hasEligible = true
		}
	}

	// 2. Auto-discover from configured indexers if no eligible sources are saved yet.
	if !hasEligible && s.indexers != nil {
		if disc, err := s.discoverOnDemandSourcesForTarget(r.Context(), mt, req.TitleID, req.EpisodeID, caps); err == nil {
			validSources = disc.Sources
		}
	}

	vpn := s.ondemand.VPNStatus(r.Context())
	hudVPN := vpn
	if !isOwner {
		hudVPN.PublicIP = ""
	}

	// 3. Rank eligible candidates for instant playback, enforcing strict VPN boundaries.
	type rankedSource struct {
		src   ondemand.StreamSource
		score int
	}
	usenetCands := []rankedSource{}
	torrentCands := []rankedSource{}
	for _, src := range validSources {
		if src.HealthStatus == "dead" || !src.StreamableContainer || excluded[src.ID] {
			continue
		}
		// Guests/members NEVER stream torrents when VPN is disconnected (fail-closed IP protection).
		if src.Protocol == "torrent" && !vpn.Connected && (!isOwner || vpn.KillSwitchEnabled) {
			continue
		}
		sc, qLabel, reject := ScoreOnDemandRelease(src.ReleaseTitle, src.Protocol, mt, src.FileSize, 0, false, cfg, vpn.Connected, caps)
		if reject && src.IndexerName != "" {
			// Keep manually attached owner sources even if their label is custom, only filter indexer noise.
			continue
		}
		if src.QualityLabel == "" && qLabel != "" {
			src.QualityLabel = qLabel
		}
		if src.HealthStatus == "healthy" {
			sc += 60
		} else if src.HealthStatus == "degraded" {
			sc -= 20
		}
		if src.Protocol == "usenet" {
			usenetCands = append(usenetCands, rankedSource{src: src, score: sc})
		} else {
			torrentCands = append(torrentCands, rankedSource{src: src, score: sc})
		}
	}
	sort.SliceStable(usenetCands, func(i, j int) bool { return usenetCands[i].score > usenetCands[j].score })
	sort.SliceStable(torrentCands, func(i, j int) bool { return torrentCands[i].score > torrentCands[j].score })

	// Order candidates: when VPN is off, ALWAYS exhaust all Usenet candidates before considering any torrent.
	ordered := make([]rankedSource, 0, len(usenetCands)+len(torrentCands))
	if !vpn.Connected {
		ordered = append(ordered, usenetCands...)
		ordered = append(ordered, torrentCands...)
	} else {
		ordered = append(ordered, usenetCands...)
		ordered = append(ordered, torrentCands...)
		sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].score > ordered[j].score })
	}

	if len(ordered) == 0 {
		if !isOwner {
			writeJSON(w, http.StatusNotFound, map[string]any{
				"detail": "This title isn't available for instant streaming right now. Try again later or ask the server owner.",
			})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{
			"detail":  "No matching streamable releases found. Attach a source manually or check your indexers.",
			"sources": sanitizeStreamSourcesForUser(validSources, true),
			"vpn":     hudVPN,
		})
		return
	}

	// Cap cascade to top 6 candidates; give probes a 20s cascade budget while giving OpenSession
	// its own 45s budget so multi-volume Store-RARs and cold Usenet reads never starve.
	if len(ordered) > 6 {
		ordered = ordered[:6]
	}

	cascadeCtx, cascadeCancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cascadeCancel()

	tried := 0
	var lastErr error
	var pendingOwnerTorrent *ondemand.StreamSource

	tryOpen := func(src ondemand.StreamSource, preFetched []byte, alreadyProbed bool) (*ondemand.ActiveSession, bool, bool, error) {
		if src.Protocol == "torrent" && !vpn.Connected {
			if vpn.KillSwitchEnabled {
				return nil, false, false, ondemand.ErrVPNKillSwitchBlocked
			}
			if !req.AcknowledgeNoVPN && !user.OnDemandVPNWarnDismissed {
				cp := src
				pendingOwnerTorrent = &cp
				return nil, false, false, nil
			}
			if req.AcknowledgeNoVPN && req.DontShowAgain && user.ID > 0 {
				_ = s.auth.SetOnDemandVPNWarnDismissed(r.Context(), user.ID, true)
			}
		}
		openCtx, openCancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer openCancel()
		maxPerUser := 0
		if !isOwner {
			maxPerUser = auth.ClampMaxStreams(user.MaxStreams)
		}
		params := ondemand.StartParams{
			UserID:          user.ID,
			Username:        user.Username,
			IsOwner:         isOwner,
			CanStream:       user.CanStreamOnDemand,
			MaxPerUser:      maxPerUser,
			Source:          src,
			SkipHealthProbe: alreadyProbed,
			AllowNoVPN:      isOwner && (req.AcknowledgeNoVPN || user.OnDemandVPNWarnDismissed),
		}
		if len(preFetched) > 0 {
			if src.Protocol == "usenet" {
				params.NZBBytes = preFetched
			} else {
				params.TorrentBytes = preFetched
			}
		}
		sess, reused, err := s.ondemand.OpenSessionWithReuse(openCtx, params)
		if err != nil {
			return nil, false, false, err
		}
		return sess, reused, true, nil
	}

	var chosenSrc ondemand.StreamSource
	var chosenSess *ondemand.ActiveSession

	// 4. Silent Pre-Flight Health Cascade (probes unknowns in bounded waves of 2, 5s per probe).
	for i := 0; i < len(ordered) && chosenSess == nil; {
		if cascadeCtx.Err() != nil {
			break
		}
		cur := ordered[i].src

		// Fast path: already verified healthy -> open immediately without re-probing!
		if cur.HealthStatus == "healthy" && cur.StreamableContainer {
			tried++
			sess, _, ok, err := tryOpen(cur, nil, false)
			if ok {
				chosenSrc = cur
				chosenSess = sess
				break
			}
			if pendingOwnerTorrent != nil && err == nil {
				// Owner needs to confirm un-VPN'd torrent; stop cascade and prompt.
				break
			}
			if errors.Is(err, ondemand.ErrTooManyOnDemandStreams) {
				writeError(w, http.StatusTooManyRequests, err.Error())
				return
			}
			lastErr = err
			i++
			continue
		}

		// Probe a wave of up to 2 unknown candidates concurrently (strict 5s per probe).
		waveEnd := min(i+2, len(ordered))
		wave := ordered[i:waveEnd]
		type probeRes struct {
			idx     int
			src     ondemand.StreamSource
			rep     ondemand.HealthReport
			payload []byte
			err     error
		}
		resultsCh := make([]probeRes, len(wave))
		var wg sync.WaitGroup
		for wi, cand := range wave {
			wg.Add(1)
			go func(slot int, src ondemand.StreamSource) {
				defer wg.Done()
				pctx, pcancel := context.WithTimeout(cascadeCtx, 5*time.Second)
				defer pcancel()
				rep, payload, err := s.ondemand.ProbeSourceWithPayload(pctx, src)
				resultsCh[slot] = probeRes{idx: slot, src: src, rep: rep, payload: payload, err: err}
			}(wi, cand.src)
		}
		wg.Wait()

		for _, pr := range resultsCh {
			tried++
			if pr.err != nil {
				lastErr = pr.err
				continue
			}
			if pr.rep.Status == "dead" || pr.rep.Status == "unstreamable" || !pr.rep.Streamable {
				lastErr = errors.New(pr.rep.Summary)
				continue
			}
			sess, _, ok, err := tryOpen(pr.src, pr.payload, true)
			if ok {
				chosenSrc = pr.src
				chosenSess = sess
				break
			}
			if pendingOwnerTorrent != nil && err == nil {
				break
			}
			if errors.Is(err, ondemand.ErrTooManyOnDemandStreams) {
				writeError(w, http.StatusTooManyRequests, err.Error())
				return
			}
			lastErr = err
		}
		if pendingOwnerTorrent != nil {
			break
		}
		i = waveEnd
	}

	if chosenSess == nil && pendingOwnerTorrent != nil && isOwner {
		writeJSON(w, http.StatusOK, map[string]any{
			"vpn_warning_required": true,
			"protocol":             "torrent",
			"source_id":            pendingOwnerTorrent.ID,
			"vpn":                  hudVPN,
			"message":              "No active VPN detected. Streaming via BitTorrent exposes your IP address to peers in the swarm.",
		})
		return
	}

	if chosenSess == nil {
		if !isOwner {
			writeJSON(w, http.StatusNotFound, map[string]any{
				"detail": "This title isn't available for instant streaming right now. Try again in a moment or ask the server owner.",
			})
			return
		}
		refreshed, _ := s.ondemand.Store().ListForLibrary(r.Context(), mt, req.TitleID, req.EpisodeID)
		detail := "Could not find a healthy streamable release for this title."
		if lastErr != nil {
			detail = fmt.Sprintf("Checked %d release(s) — none were streamable (%s).", tried, lastErr.Error())
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":        detail,
			"sources":       sanitizeStreamSourcesForUser(refreshed, true),
			"cascade_tried": tried,
			"vpn":           hudVPN,
		})
		return
	}

	hlsInfo, dec, hasHLS, err := s.startHLSForOnDemand(r.Context(), r, user, chosenSess, req.Quality, req.StartS, false, req.Client)
	if err != nil {
		s.ondemand.ReleaseFailedOpen(chosenSess.ID, user.ID, isOwner)
		writeLiveError(w, err)
		return
	}

	// Count remaining non-dead backup candidates (excluding the active one + any excluded ones).
	refreshed, _ := s.ondemand.Store().ListForLibrary(r.Context(), mt, req.TitleID, req.EpisodeID)
	backups := 0
	for _, sItem := range refreshed {
		if sItem.ID == chosenSrc.ID || excluded[sItem.ID] || sItem.HealthStatus == "dead" || !sItem.StreamableContainer {
			continue
		}
		if sItem.Protocol == "torrent" && !vpn.Connected && !isOwner {
			continue
		}
		backups++
	}

	if r.Context().Err() != nil {
		s.ondemand.ReleaseFailedOpen(chosenSess.ID, user.ID, isOwner)
		if hasHLS && hlsInfo.ID != "" && s.liveTranscode != nil {
			_ = s.liveTranscode.StopSession(hlsInfo.ID, user.ID)
		}
		return
	}

	slog.Info("ondemand auto-play dispatched",
		"session", chosenSess.ID, "user", user.Username, "title", titleName,
		"protocol", chosenSrc.Protocol, "source_id", chosenSrc.ID, "tried", tried,
		"mode", dec.Mode, "audio_stream", dec.AudioStream, "has_hls", hasHLS)

	payload := buildOnDemandPlayPayload(user, chosenSess, chosenSrc, hlsInfo, dec, hasHLS, hudVPN, isOwner, backups > 0)
	if isOwner {
		payload["sources"] = sanitizeStreamSourcesForUser(refreshed, true)
		payload["cascade_tried"] = tried
	}
	writeJSON(w, http.StatusOK, payload)
}
