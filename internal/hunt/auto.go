package hunt

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/scanner"
)

type AutoHuntOptions struct {
	DryRun          bool
	MaxItems        int
	Source          string
	MinRetryHours   int           // 0 = off; skip missing targets searched within the last N hours
	MaxActiveQueue  int           // 0 = off; pause live AutoHunt when active downloads >= N
	DailyDownloadGB int           // 0 = off; pause live AutoHunt once today's UTC downloads reach N GiB
	SearchDelay     time.Duration // optional gentle pacing pause between consecutive automated searches
	IncludeUpgrades bool          // when true, also gently hunt cutoff-unmet available movie slots and TV episodes
	SkipSeasonPacks bool          // when true (e.g. single-episode request), hunt only individual episodes
}

type AutoHuntItem struct {
	Kind     TargetKind `json:"kind"`
	TitleID  int64      `json:"title_id"`
	TargetID int64      `json:"target_id"`
	Display  string     `json:"display"`
	Outcome  string     `json:"outcome"` // would_grab | grabbed | no_accepted | push_failed | vpn_skipped | error
	Release  string     `json:"release,omitempty"`
	Protocol string     `json:"protocol,omitempty"`
	Client   string     `json:"client,omitempty"`
	Score    int        `json:"score,omitempty"`
	Reason   string     `json:"reason,omitempty"`
}

type AutoHuntReport struct {
	DryRun       bool           `json:"dry_run"`
	AirDateGuard bool           `json:"air_date_guard"`
	Skipped      bool           `json:"skipped"`
	SkipReason   string         `json:"skip_reason,omitempty"`
	Considered   int            `json:"considered"`
	Searched     int            `json:"searched"`
	Grabbed      int            `json:"grabbed"`
	WouldGrab    int            `json:"would_grab"`
	NoMatch      int            `json:"no_match"`
	Failed       int            `json:"failed"`
	Items        []AutoHuntItem `json:"items"`
}

func (r AutoHuntReport) Summary() string {
	if r.Skipped && r.SkipReason != "" {
		return "skipped: " + r.SkipReason
	}
	if r.DryRun {
		return fmt.Sprintf("dry-run: %d searched, %d would grab, %d no match", r.Searched, r.WouldGrab, r.NoMatch)
	}
	parts := []string{
		fmt.Sprintf("%d searched", r.Searched),
		fmt.Sprintf("%d grabbed", r.Grabbed),
	}
	if r.NoMatch > 0 {
		parts = append(parts, fmt.Sprintf("%d no match", r.NoMatch))
	}
	if r.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", r.Failed))
	}
	return strings.Join(parts, ", ")
}

type autoTarget struct {
	kind             TargetKind
	titleID          int64
	targetID         int64
	display          string
	pinned           int
	lastSearchedAt   string
	isUpgrade        bool
	minUpgradeScore  int      // minimum candidate score required to grab an upgrade (prevents sidegrade/upgrade loops)
	currentScore     int      // current release score before minUpgradeScoreDelta
	currentResRank   int      // current resolution rank (1=480p..4=2160p); upgrades never downgrade resolution
	currentRelease   string   // lowercased last imported release title for this slot, never re-grabbed
	currentSource    string   // lowercased source of current file (e.g. bluray, webrip)
	preferredSources []string // profile source ladder ordered highest to lowest
	// failedReleases holds lowercased release titles that already failed maxSameReleaseFailures times for this target.
	failedReleases map[string]bool
	// wants lists the missing episodes a season search is for; targetID may be another one of the season.
	wants []int64
	// importedPacks holds lowercased packs that were imported without the wanted episodes.
	importedPacks map[string]bool
}

// AutoHunt searches up to MaxItems (1..10, default 3) monitored missing movie slots and aired TV episodes
// rotated fairly by last_searched_at, grabbing the top accepted release when DryRun is false.
func (s *Service) AutoHunt(ctx context.Context, opts AutoHuntOptions) (AutoHuntReport, error) {
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 3
	}
	if maxItems > 10 {
		maxItems = 10
	}
	source := strings.TrimSpace(opts.Source)
	if source == "" {
		source = "missing_hunt"
	}

	guard := s.AirDateGuardEnabled(ctx)
	rep := AutoHuntReport{DryRun: opts.DryRun, AirDateGuard: guard, Items: []AutoHuntItem{}}
	// Restrict automated background hunts to indexers that have not been opted out of AutoHunt.
	huntCtx := indexers.WithAutoHuntOnly(ctx)

	healthy, err := s.checkIndexers(huntCtx)
	if err != nil {
		return rep, err
	}
	if healthy == 0 {
		rep.Skipped = true
		rep.SkipReason = allIndexersCoolingDown
		return rep, nil
	}

	usenetAllowed := s.dl.ProtocolAllowed(ctx, "usenet") == nil
	torrentAllowed := s.dl.ProtocolAllowed(ctx, "torrent") == nil

	haveUsenet, err := s.dl.HasClientFor(ctx, "usenet")
	if err != nil {
		return rep, err
	}
	haveTorrent, err := s.dl.HasClientFor(ctx, "torrent")
	if err != nil {
		return rep, err
	}
	haveUsenet = haveUsenet && usenetAllowed
	haveTorrent = haveTorrent && torrentAllowed
	if !opts.DryRun && !haveUsenet && !haveTorrent {
		rep.Skipped = true
		if !usenetAllowed && !torrentAllowed {
			rep.SkipReason = "native downloads disabled in Workspace Mode"
		} else {
			rep.SkipReason = "no download client configured"
		}
		return rep, nil
	}

	activeQueue := 0
	if !opts.DryRun && opts.MaxActiveQueue > 0 {
		activeQueue = s.activeDownloadCount(ctx)
		if activeQueue >= opts.MaxActiveQueue {
			rep.Skipped = true
			rep.SkipReason = fmt.Sprintf("active download queue limit reached (%d/%d)", activeQueue, opts.MaxActiveQueue)
			return rep, nil
		}
	}

	var todayBytes, dailyCapBytes int64
	if !opts.DryRun && opts.DailyDownloadGB > 0 {
		dailyCapBytes = int64(opts.DailyDownloadGB) * (1 << 30)
		todayBytes = s.todayGrabbedBytes(ctx)
		if todayBytes >= dailyCapBytes {
			rep.Skipped = true
			rep.SkipReason = fmt.Sprintf("daily download cap reached (%.1f / %d GB)", float64(todayBytes)/(1<<30), opts.DailyDownloadGB)
			return rep, nil
		}
	}

	torrentOK := false
	vpnReason := ""
	if torrentAllowed {
		torrentOK, vpnReason = s.dl.TorrentGateOK(ctx, source)
	}

	targets, skippedCooldown, err := s.pickMissingTargets(ctx, maxItems, guard, opts.MinRetryHours)
	if err != nil {
		return rep, err
	}
	if opts.IncludeUpgrades && len(targets) < maxItems {
		upTargets, upCooldown, uerr := s.pickUpgradeTargets(ctx, maxItems-len(targets), opts.MinRetryHours)
		if uerr != nil {
			if len(targets) == 0 {
				return rep, uerr
			}
			slog.Warn("upgrade target selection failed during auto-hunt", "error", uerr)
		} else {
			targets = append(targets, upTargets...)
			skippedCooldown += upCooldown
		}
	}
	rep.Considered = len(targets)
	if len(targets) == 0 {
		rep.Skipped = true
		if skippedCooldown > 0 && opts.MinRetryHours > 0 {
			rep.SkipReason = fmt.Sprintf("all %d eligible target(s) in search cooldown (retry every %dh)", skippedCooldown, opts.MinRetryHours)
		} else {
			rep.SkipReason = "no monitored missing targets"
		}
		return rep, nil
	}

	consecutivePushFails := 0
	consecutiveSearchFails := 0
	for idx, tgt := range targets {
		if ctx.Err() != nil {
			break
		}
		if idx > 0 && opts.SearchDelay > 0 {
			timer := time.NewTimer(opts.SearchDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return rep, nil
			case <-timer.C:
			}
		}
		// A target searched while every indexer is cooling down would be marked searched without being asked for.
		if idx > 0 {
			if h, herr := s.checkIndexers(huntCtx); herr == nil && h == 0 {
				rep.SkipReason = allIndexersCoolingDown
				break
			}
		}
		var out SearchOutcome
		var serr error
		if tgt.kind == TargetMovieSlot {
			out, serr = s.SearchMovie(huntCtx, tgt.titleID, tgt.targetID)
		} else {
			out, serr = s.SearchEpisode(huntCtx, tgt.titleID, tgt.targetID, "")
		}
		s.stampLastSearched(ctx, tgt.kind, tgt.targetID)
		rep.Searched++

		if serr != nil {
			rep.Failed++
			consecutiveSearchFails++
			rep.Items = append(rep.Items, AutoHuntItem{
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
				Outcome: "error", Reason: downloads.RedactError(serr),
			})
			if consecutiveSearchFails >= 2 {
				break
			}
			continue
		}
		consecutiveSearchFails = 0

		allowed := map[string]bool{
			"usenet":  usenetAllowed && (opts.DryRun || haveUsenet),
			"torrent": torrentAllowed && torrentOK && (opts.DryRun || haveTorrent),
		}
		tgt.failedReleases = s.repeatedlyFailedReleases(ctx, tgt.kind, tgt.targetID)
		tgt.importedPacks = s.packsImportedWithout(ctx, tgt)
		picked, skippedVPN, missingProto := s.pickAutoCandidateForTarget(out.Candidates, allowed, torrentOK, tgt)
		if picked == nil {
			rep.NoMatch++
			outcome := "no_accepted"
			reason := "no accepted release found"
			if tgt.isUpgrade {
				outcome = "no_upgrade"
				reason = fmt.Sprintf("no release beats current quality threshold (need score >= %d)", tgt.minUpgradeScore)
			}
			if skippedVPN {
				outcome = "vpn_skipped"
				reason = "only torrent candidates accepted while VPN kill-switch blocked"
				if vpnReason != "" {
					reason = vpnReason
				}
			} else if missingProto != "" {
				reason = fmt.Sprintf("accepted %s release found, but no enabled %s download client is configured", missingProto, missingProto)
			}
			if outcome == "no_accepted" && missingProto == "" {
				reason = cmp.Or(tgt.whyNothingLeft(out.Candidates), reason)
			}
			rep.Items = append(rep.Items, AutoHuntItem{
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
				Outcome: outcome, Reason: reason,
			})
			continue
		}

		if opts.DryRun {
			rep.WouldGrab++
			rep.Items = append(rep.Items, AutoHuntItem{
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
				Outcome: "would_grab", Release: picked.ReleaseTitle, Protocol: picked.Protocol, Score: picked.Score,
			})
			continue
		}

		// Live mode: NEVER force rejected/blocklisted candidates.
		res, gerr := s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, tgt.display, source)
		if errors.Is(gerr, downloads.ErrTorrentBlocked) {
			// VPN dropped mid-run: disable torrents for the rest of this run and try Usenet fallback once.
			torrentOK = false
			allowed["torrent"] = false
			if fallback, _, _ := s.pickAutoCandidateForTarget(out.Candidates, allowed, false, tgt); fallback != nil {
				picked = fallback
				res, gerr = s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, tgt.display, source)
			} else {
				rep.NoMatch++
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
					Outcome: "vpn_skipped", Reason: "VPN kill-switch blocked torrent grab",
				})
				continue
			}
		}

		if gerr != nil && errors.Is(gerr, downloads.ErrClientPushFailed) && isBadReleasePushError(gerr) {
			// Top release was dead/malformed (404/410/corrupt NZB/invalid torrent): remember rejection
			// and immediately try the next best accepted candidate once instead of waiting for next cycle.
			s.rememberPushRejection(picked.ReleaseTitle)
			if fallback, _, _ := s.pickAutoCandidateForTarget(out.Candidates, allowed, torrentOK, tgt); fallback != nil {
				picked = fallback
				res, gerr = s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, tgt.display, source)
			}
		}

		if gerr != nil {
			if errors.Is(gerr, downloads.ErrDuplicateDownload) {
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
					Outcome: "already_queued", Release: picked.ReleaseTitle, Protocol: picked.Protocol,
					Reason: downloads.RedactError(gerr),
				})
				continue
			}
			rep.Failed++
			itemOutcome := "error"
			if errors.Is(gerr, downloads.ErrClientPushFailed) {
				itemOutcome = "push_failed"
				if isBadReleasePushError(gerr) {
					s.rememberPushRejection(picked.ReleaseTitle)
				} else {
					s.notePushFailure(picked.ReleaseTitle)
					consecutivePushFails++
				}
			}
			rep.Items = append(rep.Items, AutoHuntItem{
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
				Outcome: itemOutcome, Release: picked.ReleaseTitle, Protocol: picked.Protocol,
				Reason: downloads.RedactError(gerr),
			})
			if consecutivePushFails >= 2 {
				break
			}
			continue
		}

		consecutivePushFails = 0
		rep.Grabbed++
		activeQueue++
		if picked.SizeGB > 0 {
			todayBytes += int64(picked.SizeGB * (1 << 30))
		}
		rep.Items = append(rep.Items, AutoHuntItem{
			Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: tgt.display,
			Outcome: "grabbed", Release: res.Download.ReleaseTitle, Protocol: res.Download.Protocol,
			Client: res.Dispatch.ClientName, Score: picked.Score,
		})
		if opts.MaxActiveQueue > 0 && activeQueue >= opts.MaxActiveQueue {
			break
		}
		if dailyCapBytes > 0 && todayBytes >= dailyCapBytes {
			break
		}
	}

	return rep, nil
}

const allIndexersCoolingDown = "every indexer is cooling down after errors; the next run tries again"

func isBadReleasePushError(err error) bool {
	var pe *downloads.PushError
	if !errors.As(err, &pe) || len(pe.Attempts) == 0 {
		return false
	}
	for _, att := range pe.Attempts {
		low := strings.ToLower(att.Detail)
		for _, tok := range []string{
			"invalid torrent",
			"corrupt torrent",
			"bad torrent",
			"invalid magnet",
			"hybrid torrent",
			"padding mismatch",
			"malformed",
			"refused the torrent",
			"rejected the torrent",
			"refused the nzb",
			"rejected the nzb",
			"not a valid nzb",
			"not a valid .nzb",
			"not a valid torrent",
			"not a valid bencoded .torrent",
			"corrupt nzb",
			"built-in usenet rejected nzb",
			"blocked dangerous file",
			"fails.",
			"http 404",
			"http 410",
			"returned html",
			"empty payload",
			"empty release payload",
			"xml error",
			"error 300:",
		} {
			if strings.Contains(low, tok) {
				return true
			}
		}
	}
	return false
}

func (s *Service) pickAutoCandidateForTarget(cands []Candidate, allowed map[string]bool, torrentOK bool, tgt autoTarget) (*Candidate, bool, string) {
	sawBlockedTorrent := false
	missingProto := ""
	for i := range cands {
		c := &cands[i]
		if !c.Accepted || c.Blocklisted || s.isRecentlyRejected(c.ReleaseTitle) {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(c.ReleaseTitle))
		if tgt.failedReleases[name] || tgt.importedPacks[name] {
			continue
		}
		if tgt.isUpgrade {
			baseScore := tgt.currentScore
			if baseScore == 0 && tgt.minUpgradeScore > minUpgradeScoreDelta {
				baseScore = tgt.minUpgradeScore - minUpgradeScoreDelta
			}
			if c.Score < tgt.minUpgradeScore &&
				!isProperRepackUpgrade(tgt.currentRelease, c.ReleaseTitle, baseScore, c.Score) &&
				!isPreferredSourceUpgrade(tgt.preferredSources, tgt.currentSource, c.ReleaseTitle, baseScore, c.Score) {
				continue
			}
			if tgt.currentResRank > 0 {
				candRes := resRank(decision.Parse(c.ReleaseTitle, c.SizeGB).Resolution)
				if candRes > 0 && candRes < tgt.currentResRank {
					continue
				}
			}
			if tgt.currentRelease != "" && strings.EqualFold(strings.TrimSpace(c.ReleaseTitle), tgt.currentRelease) {
				continue
			}
		}
		if allowed[c.Protocol] {
			return c, false, ""
		}
		if c.Protocol == "torrent" && !torrentOK {
			sawBlockedTorrent = true
		} else if missingProto == "" {
			missingProto = c.Protocol
		}
	}
	return nil, sawBlockedTorrent, missingProto
}

const minUpgradeScoreDelta = 15

func repackRevisionRank(flags []string) int {
	hasRepack, hasRepack2, hasReal := false, false, false
	for _, f := range flags {
		switch f {
		case "repack", "proper":
			hasRepack = true
		case "repack2":
			hasRepack2 = true
		case "real":
			hasReal = true
		}
	}
	switch {
	case hasRepack2 && hasReal:
		return 3
	case hasRepack2 || hasReal:
		return 2
	case hasRepack:
		return 1
	default:
		return 0
	}
}

// isProperRepackUpgrade allows a higher-revision PROPER/REPACK from the same release group,
// resolution, and source to replace a broken release without requiring the full +15 score jump.
func isProperRepackUpgrade(currentRelease, candidateTitle string, curScore, candScore int) bool {
	if strings.TrimSpace(currentRelease) == "" || candScore <= curScore {
		return false
	}
	cur := decision.Parse(currentRelease, 0)
	cand := decision.Parse(candidateTitle, 0)
	if cur.Group == "" || !strings.EqualFold(cur.Group, cand.Group) {
		return false
	}
	if cur.Resolution == "" || !strings.EqualFold(cur.Resolution, cand.Resolution) {
		return false
	}
	if cur.Source == "" || !strings.EqualFold(cur.Source, cand.Source) {
		return false
	}
	return decision.IsRevisionUpgrade(cur, cand) || repackRevisionRank(cand.Flags) > repackRevisionRank(cur.Flags)
}

// isPreferredSourceUpgrade allows a strictly higher preferred-source tier (for example Bluray to Remux)
// to upgrade without hitting minUpgradeScoreDelta when the single-tier ladder gap is smaller than +15,
// while still requiring a strictly higher score and known current source to prevent loops or regressions.
func isPreferredSourceUpgrade(preferredSources []string, currentSource, candidateTitle string, curScore, candScore int) bool {
	if len(preferredSources) == 0 || candScore <= curScore {
		return false
	}
	curSrc := strings.ToLower(strings.TrimSpace(currentSource))
	if curSrc == "" || curSrc == "unknown" {
		return false
	}
	candSrc := decision.Parse(candidateTitle, 0).Source
	if candSrc == "" || candSrc == "unknown" {
		return false
	}
	candIdx := sourceIndex(preferredSources, candSrc)
	if candIdx < 0 {
		return false
	}
	curIdx := sourceIndex(preferredSources, curSrc)
	if curIdx < 0 {
		return true
	}
	return candIdx < curIdx
}

// maxSameReleaseFailures is how many times automated hunting downloads one release for one target
// before leaving it alone. Failures such as an import error or a replacement held for review are
// not blocklisted, so without this limit the same release would be fetched again on every hunt.
const maxSameReleaseFailures = 2

// whyNothingLeft explains why no accepted candidate is downloaded when all of them were left out for
// what happened to them before. It is empty when that is not the reason.
func (t autoTarget) whyNothingLeft(cands []Candidate) string {
	if onlyAcceptedIn(cands, t.failedReleases) {
		return fmt.Sprintf("every accepted release already failed %d times for this title and is not downloaded again", maxSameReleaseFailures)
	}
	if onlyAcceptedIn(cands, t.importedPacks) {
		return "every accepted release is a season pack that was already imported without this episode"
	}
	return ""
}

// onlyAcceptedIn reports whether accepted candidates exist and all of them are in names.
func onlyAcceptedIn(cands []Candidate, names map[string]bool) bool {
	accepted := 0
	for _, c := range cands {
		if !c.Accepted || c.Blocklisted {
			continue
		}
		accepted++
		if !names[strings.ToLower(strings.TrimSpace(c.ReleaseTitle))] {
			return false
		}
	}
	return accepted > 0
}

// packsImportedWithout returns the packs already imported for the show of a missing episode. An
// episode that never had a file was not in them, so downloading them again would not help. One whose
// file was lost has its quality on record and may get the same pack again.
func (s *Service) packsImportedWithout(ctx context.Context, tgt autoTarget) map[string]bool {
	if tgt.kind != TargetEpisode || tgt.isUpgrade {
		return nil
	}
	wants := tgt.wants
	if len(wants) == 0 {
		wants = []int64{tgt.targetID}
	}
	ids, _ := json.Marshal(wants)
	rows, err := s.db.Main.QueryContext(ctx, `
		SELECT DISTINCT release_title FROM downloads
		WHERE title_id = ? AND COALESCE(slot_id, 0) = 0 AND state = 'imported'
		  AND NOT EXISTS (SELECT 1 FROM episodes WHERE id IN (SELECT value FROM json_each(?)) AND (measured_quality <> '' OR file_size_bytes > 0))`,
		tgt.titleID, string(ids))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var title string
		if rows.Scan(&title) == nil && scanner.HoldsSeveralEpisodes(title) {
			out[strings.ToLower(strings.TrimSpace(title))] = true
		}
	}
	return out
}

func (s *Service) repeatedlyFailedReleases(ctx context.Context, kind TargetKind, targetID int64) map[string]bool {
	col := "episode_id"
	if kind == TargetMovieSlot {
		col = "slot_id"
	}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT release_title FROM downloads WHERE "+col+" = ? AND state IN ('failed','blocked')", targetID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var title string
		if rows.Scan(&title) == nil {
			counts[strings.ToLower(strings.TrimSpace(title))]++
		}
	}
	out := map[string]bool{}
	for title, n := range counts {
		if title != "" && n >= maxSameReleaseFailures {
			out[title] = true
		}
	}
	return out
}

func resRank(res string) int {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "2160p", "4k":
		return 4
	case "1080p":
		return 3
	case "720p":
		return 2
	case "480p":
		return 1
	default:
		return 0
	}
}

func sourceIndex(list []string, src string) int {
	s := strings.ToLower(strings.TrimSpace(src))
	for i, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), s) {
			return i
		}
	}
	return -1
}

func resolveSlotSource(measuredQualityJSON, filePath, lastRelease string, fileSizeBytes int64) string {
	var mq struct {
		Source string `json:"source"`
	}
	_ = json.Unmarshal([]byte(measuredQualityJSON), &mq)
	src := strings.ToLower(strings.TrimSpace(mq.Source))
	if src != "" && src != "unknown" {
		return src
	}
	sizeGB := float64(fileSizeBytes) / (1 << 30)
	if filePath != "" {
		if parsed := strings.ToLower(strings.TrimSpace(decision.Parse(filePath, sizeGB).Source)); parsed != "" && parsed != "unknown" {
			return parsed
		}
	}
	if lastRelease != "" {
		if parsed := strings.ToLower(strings.TrimSpace(decision.Parse(lastRelease, sizeGB).Source)); parsed != "" && parsed != "unknown" {
			return parsed
		}
	}
	return ""
}

// evaluateSlotUpgrade inspects an available movie slot or episode's current quality against its IntentProfile
// and returns (needsUpgrade, minScoreRequired, currentResRank). Evaluating both measured_quality and the last
// imported release title (preserving Atmos/DV/PROPER bonuses) plus a +15 margin prevents upgrade loops.
func evaluateSlotUpgrade(measuredQualityJSON, filePath, lastRelease string, fileSizeBytes int64, prof decision.IntentProfile) (bool, int, int) {
	var mq struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr"`
		Audio      []string `json:"audio"`
	}
	_ = json.Unmarshal([]byte(measuredQualityJSON), &mq)
	sizeGB := float64(fileSizeBytes) / (1 << 30)
	if filePath != "" && (mq.Resolution == "" || mq.Resolution == "unknown" || len(mq.Audio) == 0 || len(mq.HDR) == 0) {
		parsed := decision.Parse(filePath, sizeGB)
		if mq.Resolution == "" || mq.Resolution == "unknown" {
			mq.Resolution = parsed.Resolution
		}
		if mq.Source == "" || mq.Source == "unknown" {
			mq.Source = parsed.Source
		}
		if mq.Codec == "" || mq.Codec == "unknown" {
			mq.Codec = parsed.Codec
		}
		if len(mq.HDR) == 0 {
			mq.HDR = parsed.HDR
		}
		if len(mq.Audio) == 0 {
			mq.Audio = parsed.Audio
		}
	}
	// If we still cannot tell what resolution the file has, skip automatic upgrade rather than risking a downgrade.
	curResRank := resRank(mq.Resolution)
	wantResRank := resRank(prof.PreferredRes)
	if curResRank == 0 || wantResRank == 0 {
		return false, 0, 0
	}
	belowRes := curResRank < wantResRank
	belowTopSource := false
	if curResRank == wantResRank && len(prof.PreferredSources) > 0 && mq.Source != "" && mq.Source != "unknown" {
		idx := sourceIndex(prof.PreferredSources, mq.Source)
		if idx < 0 || idx > 0 {
			belowTopSource = true
		}
	}
	if !belowRes && !belowTopSource {
		return false, 0, curResRank
	}
	parts := []string{"Current.Title.2024", mq.Resolution}
	if mq.Source != "" && mq.Source != "unknown" {
		parts = append(parts, mq.Source)
	}
	if mq.Codec != "" && mq.Codec != "unknown" {
		parts = append(parts, mq.Codec)
	}
	parts = append(parts, mq.HDR...)
	parts = append(parts, mq.Audio...)
	curScore := decision.Evaluate(
		decision.Parse(strings.Join(parts, "."), sizeGB),
		prof,
	).Score
	if fp := strings.TrimSpace(filePath); fp != "" {
		if fpScore := decision.Evaluate(decision.Parse(fp, sizeGB), prof).Score; fpScore > curScore {
			curScore = fpScore
		}
	}
	if lr := strings.TrimSpace(lastRelease); lr != "" {
		if lrScore := decision.Evaluate(decision.Parse(lr, sizeGB), prof).Score; lrScore > curScore {
			curScore = lrScore
		}
	}
	minScore := curScore + minUpgradeScoreDelta
	if minScore < minUpgradeScoreDelta {
		minScore = minUpgradeScoreDelta
	}
	return true, minScore, curResRank
}

// upgradeCutoffMetSQL is true for a row whose stored measured quality already meets the profile cutoff
// (preferred resolution with the top preferred source, or any higher resolution). Such rows are never
// searched, so they keep the oldest search stamp; leaving them in the candidate window would hide the
// rows that still need an upgrade. Arguments: preferred resolution, top source (twice), higher resolutions.
const upgradeCutoffMetSQL = `CASE WHEN json_valid(%[1]s.measured_quality) THEN
			(lower(COALESCE(json_extract(%[1]s.measured_quality, '$.resolution'), '')) = ?
				AND (? = '' OR lower(COALESCE(json_extract(%[1]s.measured_quality, '$.source'), '')) = ?))
			OR instr(?, '|' || lower(COALESCE(json_extract(%[1]s.measured_quality, '$.resolution'), '')) || '|') > 0
		ELSE 0 END`

// upgradeCutoffArgs returns the upgradeCutoffMetSQL arguments for prof, or ok=false when the profile
// names no usable preferred resolution and therefore can never ask for an upgrade.
func upgradeCutoffArgs(prof decision.IntentProfile) (args []any, ok bool) {
	want := resRank(prof.PreferredRes)
	if want == 0 {
		return nil, false
	}
	topSource := ""
	if len(prof.PreferredSources) > 0 {
		topSource = strings.ToLower(strings.TrimSpace(prof.PreferredSources[0]))
	}
	higher := "|"
	for _, res := range []string{"480p", "720p", "1080p", "2160p", "4k"} {
		if resRank(res) > want {
			higher += res + "|"
		}
	}
	return []any{strings.ToLower(strings.TrimSpace(prof.PreferredRes)), topSource, topSource, higher}, true
}

// maxUpgradeScanRows bounds how many rows past the first page one run evaluates for one profile.
var maxUpgradeScanRows = 20000

// upgradeScanResume returns where the last run stopped reading for key and, when next >= 0, stores next.
func (s *Service) upgradeScanResume(key string, next int) int {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	prev := s.scanFrom[key]
	if next >= 0 {
		if s.scanFrom == nil {
			s.scanFrom = map[string]int{}
		}
		s.scanFrom[key] = next
	}
	return prev
}

// upgradeRow is one available movie slot or episode read from the database before it is evaluated.
type upgradeRow struct {
	target                    autoTarget
	title, label              string
	season, episode           int
	measuredQuality, filePath string
	lastRelease               string
	sizeBytes                 int64
}

func (s *Service) pickUpgradeTargets(ctx context.Context, limit int, minRetryHours int) ([]autoTarget, int, error) {
	if limit <= 0 {
		return nil, 0, nil
	}
	var cooldownCutoff time.Time
	if minRetryHours > 0 {
		cooldownCutoff = s.now().UTC().Add(-time.Duration(minRetryHours) * time.Hour)
	}
	queryLimit := max(limit*10, 100)
	out := make([]autoTarget, 0, limit*2)
	skippedCooldown := 0
	// The main database has a single connection: every cursor below is read to the end and closed
	// before a profile is resolved, because resolving a custom profile runs its own query.
	collect := func(rows []upgradeRow, prof decision.IntentProfile, kind TargetKind) {
		for _, r := range rows {
			t := r.target
			needsUp, minScore, curRes := evaluateSlotUpgrade(r.measuredQuality, r.filePath, r.lastRelease, r.sizeBytes, prof)
			if !needsUp {
				continue
			}
			if minRetryHours > 0 && inSearchCooldown(t.lastSearchedAt, cooldownCutoff, minRetryHours) {
				skippedCooldown++
				continue
			}
			t.kind = kind
			if kind == TargetMovieSlot {
				t.display = fmt.Sprintf("%s (%s · upgrade)", r.title, r.label)
			} else {
				t.display = fmt.Sprintf("%s S%02dE%02d (upgrade)", r.title, r.season, r.episode)
			}
			t.isUpgrade = true
			t.minUpgradeScore = minScore
			if minScore > minUpgradeScoreDelta {
				t.currentScore = minScore - minUpgradeScoreDelta
			}
			t.currentResRank = curRes
			t.currentRelease = strings.ToLower(strings.TrimSpace(r.lastRelease))
			t.currentSource = resolveSlotSource(r.measuredQuality, r.filePath, r.lastRelease, r.sizeBytes)
			t.preferredSources = prof.PreferredSources
			out = append(out, t)
		}
	}

	// Rows the evaluator turns down (unreadable quality) are never stamped and sort first on every run,
	// so a full first page that yields too few targets is followed by further pages. One run reads at
	// most maxUpgradeScanRows of them per profile; a run that used them all up is continued by the next.
	scan := func(key string, prof decision.IntentProfile, kind TargetKind, fetch func(size, offset int) ([]upgradeRow, error)) error {
		before := len(out) + skippedCooldown
		enough := func() bool { return len(out)+skippedCooldown-before >= limit }
		rows, err := fetch(queryLimit, 0)
		if err != nil {
			return err
		}
		collect(rows, prof, kind)
		if len(rows) < queryLimit || enough() {
			return nil
		}
		offset, next := max(s.upgradeScanResume(key, -1), queryLimit), queryLimit
		for read, size := 0, queryLimit; ; size *= 2 {
			if read >= maxUpgradeScanRows {
				next = offset
				break
			}
			size = min(size, maxUpgradeScanRows-read)
			rows, err := fetch(size, offset)
			if err != nil {
				return err
			}
			collect(rows, prof, kind)
			read += len(rows)
			if enough() {
				break
			}
			if len(rows) < size {
				if read == 0 && offset > queryLimit {
					// The stored position is past the end: start over.
					offset = queryLimit
					continue
				}
				break
			}
			offset += len(rows)
		}
		s.upgradeScanResume(key, next)
		return nil
	}

	// 1. Cutoff-unmet movie slots, one query per profile in use so each applies its own cutoff.
	profRows, err := s.db.Main.QueryContext(ctx, `
		SELECT DISTINCT s.profile
		FROM slots s
		INNER JOIN titles t ON t.id = s.title_id
		WHERE t.media_type = 'movie' AND t.monitored = 1 AND s.status = 'available' AND s.file_path != ''`)
	if err != nil {
		return nil, 0, err
	}
	var profileIDs []string
	for profRows.Next() {
		var id string
		if err := profRows.Scan(&id); err != nil {
			_ = profRows.Close()
			return nil, 0, err
		}
		profileIDs = append(profileIDs, id)
	}
	if err := profRows.Err(); err != nil {
		_ = profRows.Close()
		return nil, 0, err
	}
	_ = profRows.Close()
	sort.Strings(profileIDs)
	for _, profID := range profileIDs {
		prof, err := decision.ResolveOrStrict(ctx, s.db, profID, defaultProfileID)
		if err != nil {
			return nil, 0, err
		}
		cutoffArgs, ok := upgradeCutoffArgs(prof)
		if !ok {
			continue
		}
		args := append([]any{profID}, cutoffArgs...)
		if err := scan("movie:"+profID, prof, TargetMovieSlot, func(size, offset int) ([]upgradeRow, error) {
			rows, err := s.db.Main.QueryContext(ctx, `
		SELECT c.id, c.title_id, c.title, c.label, c.measured_quality, c.file_path, c.file_size_bytes, c.pinned, c.last_searched_at,
		       COALESCE((SELECT d.release_title FROM downloads d WHERE d.slot_id = c.id AND d.state = 'imported' ORDER BY d.id DESC LIMIT 1), '')
		FROM (
			SELECT s.id, s.title_id, t.title, s.label, s.measured_quality, s.file_path, s.file_size_bytes, t.pinned, s.last_searched_at
			FROM slots s
			INNER JOIN titles t ON t.id = s.title_id
			WHERE t.media_type = 'movie' AND t.monitored = 1 AND s.status = 'available' AND s.file_path != ''
			  AND s.profile = ?
			  AND NOT (`+fmt.Sprintf(upgradeCutoffMetSQL, "s")+`)
			  AND NOT EXISTS (
				SELECT 1 FROM downloads d
				WHERE d.slot_id = s.id AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
			  )
			ORDER BY t.pinned DESC, s.last_searched_at ASC, s.id ASC
			LIMIT ? OFFSET ?
		) c
		ORDER BY c.pinned DESC, c.last_searched_at ASC, c.id ASC`, append(args, size, offset)...)
			if err != nil {
				return nil, err
			}
			var slotRows []upgradeRow
			for rows.Next() {
				var r upgradeRow
				if err := rows.Scan(&r.target.targetID, &r.target.titleID, &r.title, &r.label, &r.measuredQuality, &r.filePath, &r.sizeBytes, &r.target.pinned, &r.target.lastSearchedAt, &r.lastRelease); err != nil {
					_ = rows.Close()
					return nil, err
				}
				slotRows = append(slotRows, r)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return nil, err
			}
			_ = rows.Close()
			return slotRows, nil
		}); err != nil {
			return nil, 0, err
		}
	}

	// 2. Cutoff-unmet TV episodes grouped by each series' assigned quality profile
	tvProfRows, err := s.db.Main.QueryContext(ctx, `
		SELECT DISTINCT COALESCE(NULLIF(t.profile, ''), 'any')
		FROM episodes e
		INNER JOIN titles t ON t.id = e.title_id
		WHERE t.media_type = 'tv' AND t.monitored = 1 AND e.monitored = 1 AND e.status = 'available' AND e.file_path != ''`)
	if err != nil {
		return nil, 0, err
	}
	var tvProfileIDs []string
	for tvProfRows.Next() {
		var id string
		if err := tvProfRows.Scan(&id); err != nil {
			_ = tvProfRows.Close()
			return nil, 0, err
		}
		tvProfileIDs = append(tvProfileIDs, id)
	}
	if err := tvProfRows.Err(); err != nil {
		_ = tvProfRows.Close()
		return nil, 0, err
	}
	_ = tvProfRows.Close()
	sort.Strings(tvProfileIDs)
	for _, tvProfID := range tvProfileIDs {
		tvProf, err := decision.ResolveOrStrict(ctx, s.db, tvProfID, defaultProfileID)
		if err != nil {
			return nil, 0, err
		}
		cutoffArgs, ok := upgradeCutoffArgs(tvProf)
		if !ok {
			continue
		}
		epArgs := append([]any{tvProfID}, cutoffArgs...)
		// The last imported release is looked up only for the rows that survive the LIMIT.
		if err := scan("tv:"+tvProfID, tvProf, TargetEpisode, func(size, offset int) ([]upgradeRow, error) {
			epRows, err := s.db.Main.QueryContext(ctx, `
		SELECT c.id, c.title_id, c.title, c.season_number, c.episode_number, c.measured_quality, c.file_path, c.file_size_bytes, c.pinned, c.last_searched_at,
		       COALESCE((SELECT d.release_title FROM downloads d WHERE d.episode_id = c.id AND d.state = 'imported' ORDER BY d.id DESC LIMIT 1), '')
		FROM (
			SELECT e.id, e.title_id, t.title, e.season_number, e.episode_number, e.measured_quality, e.file_path, e.file_size_bytes, t.pinned, e.last_searched_at
			FROM episodes e
			INNER JOIN titles t ON t.id = e.title_id
			WHERE t.media_type = 'tv' AND t.monitored = 1 AND e.monitored = 1 AND e.status = 'available' AND e.file_path != ''
			  AND COALESCE(NULLIF(t.profile, ''), 'any') = ?
			  AND NOT (`+fmt.Sprintf(upgradeCutoffMetSQL, "e")+`)
			  AND NOT EXISTS (
				SELECT 1 FROM downloads d
				WHERE (d.episode_id = e.id OR (d.title_id = e.title_id AND COALESCE(d.slot_id, 0) = 0 AND COALESCE(d.episode_id, 0) = 0))
				  AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
			  )
			ORDER BY t.pinned DESC, e.last_searched_at ASC, e.id ASC
			LIMIT ? OFFSET ?
		) c
		ORDER BY c.pinned DESC, c.last_searched_at ASC, c.id ASC`, append(epArgs, size, offset)...)
			if err != nil {
				return nil, err
			}
			var episodeRows []upgradeRow
			for epRows.Next() {
				var r upgradeRow
				if err := epRows.Scan(&r.target.targetID, &r.target.titleID, &r.title, &r.season, &r.episode, &r.measuredQuality, &r.filePath, &r.sizeBytes, &r.target.pinned, &r.target.lastSearchedAt, &r.lastRelease); err != nil {
					_ = epRows.Close()
					return nil, err
				}
				episodeRows = append(episodeRows, r)
			}
			if err := epRows.Err(); err != nil {
				_ = epRows.Close()
				return nil, err
			}
			_ = epRows.Close()
			return episodeRows, nil
		}); err != nil {
			return nil, 0, err
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].pinned != out[j].pinned {
			return out[i].pinned > out[j].pinned
		}
		if out[i].lastSearchedAt != out[j].lastSearchedAt {
			return out[i].lastSearchedAt < out[j].lastSearchedAt
		}
		return out[i].targetID < out[j].targetID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, skippedCooldown, nil
}

func (s *Service) activeDownloadCount(ctx context.Context) int {
	var n int
	_ = s.db.Main.QueryRowContext(
		ctx,
		"SELECT COUNT(*) FROM downloads WHERE state IN ("+downloads.ActiveDownloadStatesSQL+")",
	).Scan(&n)
	return n
}

// configuredLocation is the time zone chosen in Settings, or the server's own zone when none is set.
func (s *Service) configuredLocation(ctx context.Context) *time.Location {
	var raw, name string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'timezone'").Scan(&raw); err == nil {
		if json.Unmarshal([]byte(raw), &name) == nil && strings.TrimSpace(name) != "" {
			if loc, err := time.LoadLocation(strings.TrimSpace(name)); err == nil {
				return loc
			}
		}
	}
	return time.Local
}

func (s *Service) todayGrabbedBytes(ctx context.Context) int64 {
	now := s.now().In(s.configuredLocation(ctx))
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// Bound the SQL scan to the last ~48h (lexicographically safe for ISO-8601 UTC & offset timestamps)
	// before applying exact local midnight filtering in Go.
	sqlLower := dayStart.UTC().Add(-24 * time.Hour).Format("2006-01-02")
	rows, err := s.db.Main.QueryContext(
		ctx,
		"SELECT size_bytes, created_at FROM downloads WHERE created_at >= ? AND size_bytes > 0 AND state NOT IN ('blocked','cancelled')",
		sqlLower,
	)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var sz int64
		var createdAt string
		if rows.Scan(&sz, &createdAt) != nil {
			continue
		}
		if ts, ok := parseAutoHuntTS(createdAt); ok && !ts.Before(dayStart) {
			total += sz
		}
	}
	return total
}

// inSearchCooldown reports whether a target last searched at lastSearched is still inside the retry
// window that began at cutoff. A stamp later than the present (the clock ran ahead and was corrected)
// is ignored, otherwise the target would wait until the clock caught up with it.
func inSearchCooldown(lastSearched string, cutoff time.Time, minRetryHours int) bool {
	ts, ok := parseAutoHuntTS(lastSearched)
	if !ok || !ts.After(cutoff) {
		return false
	}
	now := cutoff.Add(time.Duration(minRetryHours) * time.Hour)
	return !ts.After(now.Add(time.Minute))
}

func parseAutoHuntTS(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (s *Service) pickMissingTargets(ctx context.Context, limit int, airDateGuard bool, minRetryHours int) ([]autoTarget, int, error) {
	todayUTC := s.todayUTC()
	guardFlag := 0
	if airDateGuard {
		guardFlag = 1
	}
	var cooldownCutoff time.Time
	if minRetryHours > 0 {
		cooldownCutoff = s.now().UTC().Add(-time.Duration(minRetryHours) * time.Hour)
	}
	queryLimit := limit
	if minRetryHours > 0 {
		// Read wider window before filtering out targets currently inside per-title cooldown.
		queryLimit = max(limit*10, 100)
	}
	out := make([]autoTarget, 0, limit*2)
	skippedCooldown := 0

	// Movie slots: monitored, missing, digital/physical release reached when dated, no active download
	mRows, err := s.db.Main.QueryContext(ctx, `
		SELECT s.id, s.title_id, t.title, s.label, t.pinned, s.last_searched_at
		FROM slots s
		INNER JOIN titles t ON t.id = s.title_id
		WHERE t.media_type = 'movie' AND t.monitored = 1 AND s.status = 'missing'
		  AND (COALESCE(t.digital_release_date, '') = '' OR t.digital_release_date <= ?)
		  AND NOT EXISTS (
			SELECT 1 FROM downloads d
			WHERE d.slot_id = s.id AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
		  )
		ORDER BY t.pinned DESC, s.last_searched_at ASC, s.id ASC
		LIMIT ?`, todayUTC, queryLimit)
	if err != nil {
		return nil, 0, err
	}
	for mRows.Next() {
		var t autoTarget
		var title, label string
		if err := mRows.Scan(&t.targetID, &t.titleID, &title, &label, &t.pinned, &t.lastSearchedAt); err != nil {
			_ = mRows.Close()
			return nil, 0, err
		}
		if minRetryHours > 0 {
			if inSearchCooldown(t.lastSearchedAt, cooldownCutoff, minRetryHours) {
				skippedCooldown++
				continue
			}
		}
		t.kind = TargetMovieSlot
		t.display = fmt.Sprintf("%s (%s)", title, label)
		out = append(out, t)
	}
	if err := mRows.Err(); err != nil {
		_ = mRows.Close()
		return nil, 0, err
	}
	_ = mRows.Close()

	// TV episodes: monitored, missing, aired (or undated and not unannounced; or any when air_date_guard is off), no active download
	eRows, err := s.db.Main.QueryContext(ctx, `
		SELECT e.id, e.title_id, t.title, e.season_number, e.episode_number, t.pinned, e.last_searched_at
		FROM episodes e
		INNER JOIN titles t ON t.id = e.title_id
		WHERE t.media_type = 'tv' AND t.monitored = 1 AND e.monitored = 1 AND e.status = 'missing'
		  AND (? = 0 OR (e.air_date <= ? AND NOT `+fmt.Sprintf(unannouncedEpisodeSQL, "e")+`))
		  AND NOT EXISTS (
			SELECT 1 FROM downloads d
			WHERE (d.episode_id = e.id OR (d.title_id = e.title_id AND COALESCE(d.slot_id, 0) = 0 AND COALESCE(d.episode_id, 0) = 0))
			  AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
		  )
		ORDER BY t.pinned DESC, e.last_searched_at ASC, e.id ASC
		LIMIT ?`, guardFlag, todayUTC, queryLimit)
	if err != nil {
		return nil, 0, err
	}
	for eRows.Next() {
		var t autoTarget
		var title string
		var se, ep int
		if err := eRows.Scan(&t.targetID, &t.titleID, &title, &se, &ep, &t.pinned, &t.lastSearchedAt); err != nil {
			_ = eRows.Close()
			return nil, 0, err
		}
		if minRetryHours > 0 {
			if inSearchCooldown(t.lastSearchedAt, cooldownCutoff, minRetryHours) {
				skippedCooldown++
				continue
			}
		}
		t.kind = TargetEpisode
		t.display = fmt.Sprintf("%s S%02dE%02d", title, se, ep)
		out = append(out, t)
	}
	if err := eRows.Err(); err != nil {
		_ = eRows.Close()
		return nil, 0, err
	}
	_ = eRows.Close()

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].pinned != out[j].pinned {
			return out[i].pinned > out[j].pinned
		}
		if out[i].lastSearchedAt != out[j].lastSearchedAt {
			return out[i].lastSearchedAt < out[j].lastSearchedAt
		}
		return out[i].targetID < out[j].targetID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, skippedCooldown, nil
}

func (s *Service) stampLastSearched(ctx context.Context, kind TargetKind, targetID int64) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if kind == TargetMovieSlot {
			_, err := tx.ExecContext(ctx, "UPDATE slots SET last_searched_at = ? WHERE id = ?", now, targetID)
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET last_searched_at = ? WHERE id = ?", now, targetID)
		return err
	})
}
