package hunt

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

// HuntTitle runs a targeted search and grab for a single movie or TV series (for example right
// after a request is approved). For TV series it prefers complete aired season packs before
// falling back to individual aired missing episodes, while respecting protocol policy, VPN gate,
// air-date guard, blocklist, and active-download checks.
func (s *Service) HuntTitle(ctx context.Context, mediaType string, titleID int64, opts AutoHuntOptions) (AutoHuntReport, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 10
	}
	if maxItems > 20 {
		maxItems = 20
	}
	source := strings.TrimSpace(opts.Source)
	if source == "" {
		source = "request_hunt"
	}

	guard := s.AirDateGuardEnabled(ctx)
	rep := AutoHuntReport{DryRun: opts.DryRun, AirDateGuard: guard, Items: []AutoHuntItem{}}
	if titleID <= 0 {
		rep.Skipped = true
		rep.SkipReason = "invalid title id"
		return rep, nil
	}
	if !opts.DryRun && s.lowDiskActive() {
		rep.Skipped = true
		rep.SkipReason = "low disk safety brake is active"
		return rep, nil
	}

	// Request-triggered searches are user-initiated, so use all enabled indexers rather than
	// filtering to periodic AutoHunt-only indexers.
	huntCtx := ctx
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
	allowed := map[string]bool{
		"usenet":  usenetAllowed && (opts.DryRun || haveUsenet),
		"torrent": torrentAllowed && torrentOK && (opts.DryRun || haveTorrent),
	}

	waitPacing := func(searchedSoFar int) bool {
		if searchedSoFar <= 0 || opts.SearchDelay <= 0 {
			return true
		}
		timer := time.NewTimer(opts.SearchDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}

	consecutivePushFails := 0
	consecutiveSearchFails := 0

	tryGrab := func(tgt autoTarget, out SearchOutcome, labelForItem string) (grabbed bool, stop bool) {
		tgt.failedReleases = s.repeatedlyFailedReleases(ctx, tgt.kind, tgt.targetID)
		tgt.importedPacks = s.packsImportedWithout(ctx, tgt)
		picked, skippedVPN, missingProto := s.pickAutoCandidateForTarget(out.Candidates, allowed, torrentOK, tgt)
		if picked == nil {
			rep.NoMatch++
			outcome := "no_accepted"
			reason := "no accepted release found"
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
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
				Outcome: outcome, Reason: reason,
			})
			return false, false
		}

		if opts.DryRun {
			rep.WouldGrab++
			rep.Items = append(rep.Items, AutoHuntItem{
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
				Outcome: "would_grab", Release: picked.ReleaseTitle, Protocol: picked.Protocol, Score: picked.Score,
			})
			return true, false
		}

		res, gerr := s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, labelForItem, source)
		if errors.Is(gerr, downloads.ErrTorrentBlocked) {
			torrentOK = false
			allowed["torrent"] = false
			if fallback, _, _ := s.pickAutoCandidateForTarget(out.Candidates, allowed, false, tgt); fallback != nil {
				picked = fallback
				res, gerr = s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, labelForItem, source)
			} else {
				rep.NoMatch++
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
					Outcome: "vpn_skipped", Reason: "VPN kill-switch blocked torrent grab",
				})
				return false, false
			}
		}

		if gerr != nil && errors.Is(gerr, downloads.ErrClientPushFailed) && isBadReleasePushError(gerr) {
			s.rememberPushRejection(picked.ReleaseTitle)
			if fallback, _, _ := s.pickAutoCandidateForTarget(out.Candidates, allowed, torrentOK, tgt); fallback != nil {
				picked = fallback
				res, gerr = s.grab(ctx, tgt.kind, tgt.titleID, tgt.targetID, picked.ID, false, labelForItem, source)
			}
		}

		if gerr != nil {
			if errors.Is(gerr, downloads.ErrDuplicateDownload) {
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
					Outcome: "already_queued", Release: picked.ReleaseTitle, Protocol: picked.Protocol,
					Reason: downloads.RedactError(gerr),
				})
				return false, false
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
				Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
				Outcome: itemOutcome, Release: picked.ReleaseTitle, Protocol: picked.Protocol,
				Reason: downloads.RedactError(gerr),
			})
			return false, consecutivePushFails >= 2
		}

		consecutivePushFails = 0
		rep.Grabbed++
		activeQueue++
		if picked.SizeGB > 0 {
			todayBytes += int64(picked.SizeGB * (1 << 30))
		}
		rep.Items = append(rep.Items, AutoHuntItem{
			Kind: tgt.kind, TitleID: tgt.titleID, TargetID: tgt.targetID, Display: labelForItem,
			Outcome: "grabbed", Release: res.Download.ReleaseTitle, Protocol: res.Download.Protocol,
			Client: res.Dispatch.ClientName, Score: picked.Score,
		})
		if opts.MaxActiveQueue > 0 && activeQueue >= opts.MaxActiveQueue {
			return true, true
		}
		if dailyCapBytes > 0 && todayBytes >= dailyCapBytes {
			return true, true
		}
		return true, false
	}

	if mt == "movie" {
		targets, err := s.pickMissingMovieSlotsForTitle(ctx, titleID)
		if err != nil {
			return rep, err
		}
		rep.Considered = len(targets)
		if len(targets) == 0 {
			rep.Skipped = true
			rep.SkipReason = "no monitored missing movie slots"
			return rep, nil
		}
		for _, tgt := range targets {
			if ctx.Err() != nil || !waitPacing(rep.Searched) {
				break
			}
			out, serr := s.SearchMovie(huntCtx, tgt.titleID, tgt.targetID)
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
			if _, stop := tryGrab(tgt, out, tgt.display); stop {
				break
			}
		}
		return rep, nil
	}

	// TV series: load missing aired episodes grouped by season and prefer season packs when complete.
	seasons, err := s.pickMissingTVSeasonsForTitle(ctx, titleID, guard)
	if err != nil {
		return rep, err
	}
	totalEligible := 0
	for _, se := range seasons {
		totalEligible += len(se.episodes)
	}
	rep.Considered = totalEligible
	if totalEligible == 0 {
		rep.Skipped = true
		rep.SkipReason = "no monitored aired missing episodes"
		return rep, nil
	}

	for _, se := range seasons {
		if ctx.Err() != nil || rep.Searched >= maxItems {
			break
		}
		// Prefer a single season pack when the entire season has aired and at least 2 episodes are missing,
		// unless this hunt was triggered for an episode-only granular request.
		if !opts.SkipSeasonPacks && se.allAired && len(se.episodes) >= 2 {
			if !waitPacing(rep.Searched) {
				break
			}
			out, serr := s.SearchSeason(huntCtx, titleID, se.season, "")
			rep.Searched++
			seasonDisplay := fmt.Sprintf("%s S%02d", se.seriesTitle, se.season)
			firstEp := se.episodes[0]
			if serr == nil {
				consecutiveSearchFails = 0
				packTargetID := out.EpisodeID
				if packTargetID == 0 {
					packTargetID = firstEp.targetID
				}
				packTarget := autoTarget{
					kind:     TargetEpisode,
					titleID:  titleID,
					targetID: packTargetID,
					display:  seasonDisplay,
				}
				for _, ep := range se.episodes {
					packTarget.wants = append(packTarget.wants, ep.targetID)
				}
				grabbed, stop := tryGrab(packTarget, out, packTarget.display)
				if grabbed {
					for _, ep := range se.episodes {
						s.stampLastSearched(ctx, TargetEpisode, ep.targetID)
					}
					if stop {
						break
					}
					continue
				}
				if stop {
					break
				}
			} else {
				rep.Failed++
				consecutiveSearchFails++
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: TargetEpisode, TitleID: titleID, TargetID: firstEp.targetID, Display: seasonDisplay,
					Outcome: "error", Reason: downloads.RedactError(serr),
				})
				if consecutiveSearchFails >= 2 {
					break
				}
			}
		}

		// Fall back to individual aired missing episodes when no season pack was grabbed.
		for _, ep := range se.episodes {
			if ctx.Err() != nil || rep.Searched >= maxItems {
				break
			}
			if !waitPacing(rep.Searched) {
				return rep, nil
			}
			out, serr := s.SearchEpisode(huntCtx, ep.titleID, ep.targetID, "")
			s.stampLastSearched(ctx, ep.kind, ep.targetID)
			rep.Searched++
			if serr != nil {
				rep.Failed++
				consecutiveSearchFails++
				rep.Items = append(rep.Items, AutoHuntItem{
					Kind: ep.kind, TitleID: ep.titleID, TargetID: ep.targetID, Display: ep.display,
					Outcome: "error", Reason: downloads.RedactError(serr),
				})
				if consecutiveSearchFails >= 2 {
					return rep, nil
				}
				continue
			}
			consecutiveSearchFails = 0
			if _, stop := tryGrab(ep, out, ep.display); stop {
				return rep, nil
			}
		}
		if rep.Searched >= maxItems {
			break
		}
	}

	return rep, nil
}

func (s *Service) pickMissingMovieSlotsForTitle(ctx context.Context, titleID int64) ([]autoTarget, error) {
	rows, err := s.db.Main.QueryContext(ctx, `
		SELECT s.id, s.title_id, t.title, s.label, t.pinned, s.last_searched_at
		FROM slots s
		INNER JOIN titles t ON t.id = s.title_id
		WHERE t.id = ? AND t.media_type = 'movie' AND t.monitored = 1 AND s.status = 'missing'
		  AND NOT EXISTS (
			SELECT 1 FROM downloads d
			WHERE d.slot_id = s.id AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
		  )
		ORDER BY s.id ASC`, titleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []autoTarget
	for rows.Next() {
		var tgt autoTarget
		var title, label string
		if err := rows.Scan(&tgt.targetID, &tgt.titleID, &title, &label, &tgt.pinned, &tgt.lastSearchedAt); err != nil {
			return nil, err
		}
		tgt.kind = TargetMovieSlot
		tgt.display = fmt.Sprintf("%s (%s)", title, label)
		out = append(out, tgt)
	}
	return out, rows.Err()
}

type titleSeasonPlan struct {
	seriesTitle string
	season      int
	allAired    bool
	episodes    []autoTarget
}

func (s *Service) pickMissingTVSeasonsForTitle(ctx context.Context, titleID int64, airDateGuard bool) ([]titleSeasonPlan, error) {
	var seriesTitle, metaSyncedAt string
	var monitored, pinned int
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT title, monitored, pinned, meta_synced_at FROM titles WHERE id = ? AND media_type = 'tv'",
		titleID,
	).Scan(&seriesTitle, &monitored, &pinned, &metaSyncedAt)
	if err != nil {
		return nil, err
	}
	if monitored == 0 {
		return nil, nil
	}

	// Skip series if an active series-wide download already exists.
	var seriesWideActive int
	_ = s.db.Main.QueryRowContext(
		ctx,
		"SELECT COUNT(*) FROM downloads WHERE title_id = ? AND COALESCE(slot_id, 0) = 0 AND COALESCE(episode_id, 0) = 0 AND state IN ("+downloads.ActiveDownloadStatesSQL+")",
		titleID,
	).Scan(&seriesWideActive)
	if seriesWideActive > 0 {
		return nil, nil
	}

	rows, err := s.db.Main.QueryContext(ctx, `
		SELECT e.id, e.season_number, e.episode_number, e.air_date, e.status, e.last_searched_at,
		       EXISTS (
		         SELECT 1 FROM downloads d
		         WHERE d.episode_id = e.id AND d.state IN (`+downloads.ActiveDownloadStatesSQL+`)
		       ) AS has_active
		FROM episodes e
		WHERE e.title_id = ? AND e.monitored = 1
		ORDER BY e.season_number ASC, e.episode_number ASC`, titleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type epRow struct {
		id, se, ep     int64
		airDate        string
		status         string
		lastSearchedAt string
		hasActive      bool
	}
	var allEps []epRow
	hasAnyDated := false
	for rows.Next() {
		var r epRow
		var active int
		if err := rows.Scan(&r.id, &r.se, &r.ep, &r.airDate, &r.status, &r.lastSearchedAt, &active); err != nil {
			return nil, err
		}
		r.hasActive = active != 0
		if strings.TrimSpace(r.airDate) != "" {
			hasAnyDated = true
		}
		allEps = append(allEps, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	todayUTC := s.todayUTC()
	// When a series has been synced with TMDB and already has dated episodes, undated episodes
	// belong to unannounced future seasons and should not be hunted while air-date guard is on.
	skipUndated := airDateGuard && strings.TrimSpace(metaSyncedAt) != "" && hasAnyDated

	isEligibleAired := func(airDate string) bool {
		if !airDateGuard {
			return true
		}
		d := strings.TrimSpace(airDate)
		if d == "" {
			return !skipUndated
		}
		return d <= todayUTC
	}

	bySeason := map[int]*titleSeasonPlan{}
	hasRegularSeason := false
	for _, r := range allEps {
		if r.se > 0 {
			hasRegularSeason = true
		}
	}

	for _, r := range allEps {
		if hasRegularSeason && r.se <= 0 {
			continue
		}
		seNum := int(r.se)
		pl := bySeason[seNum]
		if pl == nil {
			pl = &titleSeasonPlan{seriesTitle: seriesTitle, season: seNum, allAired: true}
			bySeason[seNum] = pl
		}
		aired := isEligibleAired(r.airDate)
		if !aired {
			pl.allAired = false
			continue
		}
		if r.status != "missing" || r.hasActive {
			continue
		}
		pl.episodes = append(pl.episodes, autoTarget{
			kind:           TargetEpisode,
			titleID:        titleID,
			targetID:       r.id,
			display:        fmt.Sprintf("%s S%02dE%02d", seriesTitle, r.se, r.ep),
			pinned:         pinned,
			lastSearchedAt: r.lastSearchedAt,
		})
	}

	plans := make([]titleSeasonPlan, 0, len(bySeason))
	for _, pl := range bySeason {
		if len(pl.episodes) > 0 {
			plans = append(plans, *pl)
		}
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].season < plans[j].season })
	return plans, nil
}
