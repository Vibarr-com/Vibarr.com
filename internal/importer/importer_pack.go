package importer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

// isMultiEpisodeTVPack reports whether a download with >1 video file is a season/multi-episode pack
// rather than a single episode accompanied by an unrelated extra clip.
func isMultiEpisodeTVPack(releaseTitle, stagingDir string, videos []PickedVideo) bool {
	if strings.TrimSpace(releaseTitle) != "" {
		safe := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(releaseTitle)
		if p := scanner.ParseFilename(safe+".mkv", 0); p.IsSeasonPack {
			return true
		}
	}
	seen := map[[2]int]bool{}
	seenDates := map[string]bool{}
	for _, v := range videos {
		p := scanner.ParseFilename(stagingRelForParse(stagingDir, v.Path, v.RelPath), v.SizeBytes)
		if p.Kind == scanner.KindEpisode && p.Season >= 0 && p.Episode > 0 {
			seen[[2]int{p.Season, p.Episode}] = true
			if len(seen) >= 2 {
				return true
			}
		} else if p.Kind == scanner.KindEpisode && p.AirDate != "" {
			seenDates[p.AirDate] = true
			if len(seenDates) >= 2 {
				return true
			}
		}
	}
	return false
}

// releaseEpisodesNotInPack makes the episodes a pack was grabbed for but did not bring wanted again.
// What is recorded about a file they once had is cleared: an episode without any such record is how
// the automatic search knows that the pack lacks it, so it does not fetch the same pack again.
func releaseEpisodesNotInPack(ctx context.Context, tx *sql.Tx, item downloads.DownloadItem, now string) error {
	if item.TitleID == nil {
		return nil
	}
	downloads.ReleaseGrabbedTargetsTx(ctx, tx, item.ID, item.TitleID, item.SlotID, item.EpisodeID, now)
	_, err := tx.ExecContext(ctx,
		"UPDATE episodes SET measured_quality = '', file_size_bytes = 0 WHERE title_id = ? AND status = 'missing' AND file_path = '' AND updated_at = ?", *item.TitleID, now)
	return err
}

// qualityRanks returns how good a stored quality document's resolution and source are.
// Zero means unknown.
func qualityRanks(measured string) (resolution, source int) {
	var q struct {
		Resolution string `json:"resolution"`
		Source     string `json:"source"`
	}
	_ = json.Unmarshal([]byte(measured), &q)
	switch strings.ToLower(q.Resolution) {
	case "2160p", "4k":
		resolution = 4
	case "1080p":
		resolution = 3
	case "720p":
		resolution = 2
	case "480p":
		resolution = 1
	}
	switch strings.ToLower(q.Source) {
	case "remux", "br_disk":
		source = 7
	case "bluray":
		source = 6
	case "web-dl":
		source = 5
	case "webrip":
		source = 4
	case "hdtv":
		source = 3
	case "dvdrip":
		source = 2
	case "screener", "cam":
		source = 1
	}
	return resolution, source
}

// keepsLibraryEpisode reports whether an episode already has a file in the library that the pack's
// video must not replace: only a higher resolution, or a better source at the same resolution, may.
// The episode the release was picked for is also replaced at an equal resolution, except the first
// of a season: a search for the whole season names that one too. A library file whose quality
// cannot be told is kept.
func (s *Service) keepsLibraryEpisode(ctx context.Context, item downloads.DownloadItem, epID int64, mediaDir, destRootID string, v PickedVideo) bool {
	var rel, measured, rootID, rootPath string
	var size int64
	var firstOfSeason bool
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT file_path, file_size_bytes, measured_quality, "+
			"NOT EXISTS (SELECT 1 FROM episodes f WHERE f.title_id = e.title_id AND f.season_number = e.season_number AND f.episode_number < e.episode_number), "+
			library.EffectiveRootSQL("e")+", "+
			"COALESCE((SELECT r.path FROM library_roots r WHERE r.id = "+library.EffectiveRootSQL("e")+"), '') "+
			"FROM episodes e WHERE e.id = ? AND e.status = 'available' AND e.file_path <> ''", epID,
	).Scan(&rel, &size, &measured, &firstOfSeason, &rootID, &rootPath)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		return true
	}
	if rootPath == "" || rootID == destRootID {
		rootPath = mediaDir
	}
	abs, err := player.SafeResolve(rootPath, rel)
	if err != nil {
		return false
	}
	fi, serr := os.Stat(abs)
	if serr != nil && !errors.Is(serr, os.ErrNotExist) {
		return true
	}
	if serr != nil && rootPath != mediaDir {
		// Another library folder that is missing or empty is a drive that is not connected.
		entries, derr := os.ReadDir(rootPath)
		return derr != nil || len(entries) == 0
	}
	if serr != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return false
	}
	haveRes, haveSource := qualityRanks(measured)
	if haveRes == 0 {
		name := filepath.Base(abs)
		haveRes, haveSource = qualityRanks(buildMeasuredQualityWithProbe(ctx, abs, rel, name, name, size))
	}
	newRes, newSource := qualityRanks(buildMeasuredQualityWithProbe(ctx, v.Path, v.RelPath, item.ReleaseTitle, filepath.Base(v.Path), v.SizeBytes))
	if haveRes > 0 && newRes > haveRes {
		return false
	}
	picked := epID == item.EpisodeID && !firstOfSeason
	if haveRes > 0 && newRes == haveRes && (picked || (haveSource > 0 && newSource > haveSource)) {
		return false
	}
	// This very video, placed by an earlier try of the same pack, is not a different copy to protect.
	return !sameFileOrContent(ctx, v.Path, abs)
}

// importSeasonPack matches every playable video in a multi-episode TV pack to its episodes row,
// placing each file + sidecar subtitles and updating all matched episodes atomically.
func (s *Service) importSeasonPack(ctx context.Context, item downloads.DownloadItem, titleID int64, showTitle, stagingDir, mediaDir, destRootID string, videos []PickedVideo) (Result, error) {
	lowDisk := s.cfg.LowDisk != nil && s.cfg.LowDisk()
	type placedEp struct {
		episodeIDs      []int64
		relTarget       string
		dstAbs          string
		srcPath         string
		sizeBytes       int64
		method          string
		inPlaceReplaced bool
	}
	var placed []placedEp
	placedTargets := map[string]bool{}
	placedEpisodes := map[int64]bool{}
	var totalBytes int64
	var totalSubs int
	var totalEpisodes int
	var replacedInPlaceCount int
	var firstRel string
	var firstMethod string
	var firstCopyLinkErr error
	var retryErr error
	var waitErr error // a temporary error that should clear by itself, such as a full disk
	leftBehind := 0
	keptInLibrary := 0 // videos not needed because the library copy is as good or better
	var unmatched []string
	noteUnmatched := func(videoPath, why string) {
		if len(unmatched) < 3 {
			unmatched = append(unmatched, fmt.Sprintf("%s (%s)", filepath.Base(videoPath), why))
		}
	}

	for _, v := range videos {
		parsed := scanner.ParseFilename(stagingRelForParse(stagingDir, v.Path, v.RelPath), v.SizeBytes)
		if parsed.Kind != scanner.KindEpisode || (parsed.Absolute <= 0 && parsed.Episode <= 0 && parsed.AirDate == "") {
			noteUnmatched(v.Path, "no episode number in the name")
			leftBehind++
			continue
		}
		var epIDs []int64
		canonSeason, canonEpStart, canonEpEnd := parsed.Season, parsed.Episode, parsed.Episode
		if parsed.Absolute > 0 {
			endAbs := parsed.Absolute
			if parsed.EpisodeEnd > parsed.Absolute && parsed.EpisodeEnd-parsed.Absolute <= 6 {
				endAbs = parsed.EpisodeEnd
			}
			firstMatched := false
			for absNum := parsed.Absolute; absNum <= endAbs; absNum++ {
				var epID int64
				var dbSeason, dbEp int
				err := s.db.Main.QueryRowContext(
					ctx,
					"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND absolute_number = ? LIMIT 1",
					titleID, absNum,
				).Scan(&epID, &dbSeason, &dbEp)
				if err != nil && parsed.Season > 0 {
					err = s.db.Main.QueryRowContext(
						ctx,
						"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) LIMIT 1",
						titleID, parsed.Season, absNum, parsed.Season, absNum,
					).Scan(&epID, &dbSeason, &dbEp)
				}
				if err == nil && epID > 0 {
					epIDs = append(epIDs, epID)
					if !firstMatched {
						canonSeason, canonEpStart, canonEpEnd = dbSeason, dbEp, dbEp
						firstMatched = true
					} else if dbSeason == canonSeason && dbEp > canonEpEnd {
						canonEpEnd = dbEp
					}
				}
			}
		} else if parsed.Season >= 0 && parsed.Episode > 0 {
			endEp := parsed.Episode
			if parsed.EpisodeEnd > parsed.Episode && parsed.EpisodeEnd-parsed.Episode <= 6 {
				endEp = parsed.EpisodeEnd
			}
			firstMatched := false
			for epNum := parsed.Episode; epNum <= endEp; epNum++ {
				var epID int64
				var dbSeason, dbEp int
				err := s.db.Main.QueryRowContext(
					ctx,
					"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) LIMIT 1",
					titleID, parsed.Season, epNum, parsed.Season, epNum,
				).Scan(&epID, &dbSeason, &dbEp)
				if err == nil && epID > 0 {
					epIDs = append(epIDs, epID)
					if !firstMatched {
						canonSeason, canonEpStart, canonEpEnd = dbSeason, dbEp, dbEp
						firstMatched = true
					} else if dbSeason == canonSeason && dbEp > canonEpEnd {
						canonEpEnd = dbEp
					}
				}
			}
		} else if parsed.AirDate != "" {
			var epID int64
			var dbSeason, dbEp int
			err := s.db.Main.QueryRowContext(
				ctx,
				"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND air_date = ? LIMIT 1",
				titleID, parsed.AirDate,
			).Scan(&epID, &dbSeason, &dbEp)
			if err == nil && epID > 0 {
				epIDs = append(epIDs, epID)
				canonSeason, canonEpStart, canonEpEnd = dbSeason, dbEp, dbEp
			}
		}
		if len(epIDs) == 0 {
			what := fmt.Sprintf("S%02dE%02d", parsed.Season, parsed.Episode)
			if parsed.Absolute > 0 {
				what = fmt.Sprintf("episode %d", parsed.Absolute)
			} else if parsed.Episode <= 0 {
				what = parsed.AirDate
			}
			noteUnmatched(v.Path, what+" is not an episode of this show")
		}
		// Videos come largest first: an episode already placed from this pack keeps that copy.
		fresh := epIDs[:0]
		for _, id := range epIDs {
			if !placedEpisodes[id] {
				fresh = append(fresh, id)
			}
		}
		epIDs = fresh
		if len(epIDs) == 0 {
			leftBehind++
			continue
		}
		wanted := epIDs[:0]
		for _, id := range epIDs {
			if !s.keepsLibraryEpisode(ctx, item, id, mediaDir, destRootID, v) {
				wanted = append(wanted, id)
			}
		}
		epIDs = wanted
		if len(epIDs) == 0 {
			keptInLibrary++
			continue
		}
		relTarget, err := BuildTarget(Target{
			Kind:       "episode",
			Title:      showTitle,
			Season:     canonSeason,
			Episode:    canonEpStart,
			EpisodeEnd: canonEpEnd,
			Ext:        filepath.Ext(v.Path),
		})
		if err != nil {
			leftBehind++
			continue
		}
		relTarget = s.homeInTitleFolder(ctx, mediaDir, titleID, relTarget, true, canonSeason)
		if len(placed) == 0 {
			if oerr := s.targetFolderOffline(ctx, mediaDir, destRootID, relTarget); oerr != nil {
				s.recordWaitingNote(ctx, item.ID, "Waiting to import: "+oerr.Error())
				return Result{DownloadID: item.ID, Status: "skipped", Reason: oerr.Error()}, oerr
			}
		}
		targetKey := strings.ToLower(relTarget)
		if placedTargets[targetKey] {
			// A larger video for this same episode was already placed earlier in this pack run.
			leftBehind++
			continue
		}
		dstAbs, err := player.SafeResolve(mediaDir, relTarget)
		if err != nil || player.IsContained(stagingDir, dstAbs) {
			leftBehind++
			continue
		}
		inPlaceReplaced := false
		method, linkErr, err := placeFileDetailed(ctx, mediaDir, v.Path, dstAbs, lowDisk)
		if err != nil {
			if errors.Is(err, ErrTargetExists) && s.isOwnedEpisodeSetTarget(ctx, mediaDir, epIDs, relTarget) {
				method, linkErr, err = replaceFileDetailed(ctx, mediaDir, v.Path, dstAbs, lowDisk)
				if err == nil {
					inPlaceReplaced = true
					replacedInPlaceCount++
				}
			}
			if errors.Is(err, ErrTargetExists) && s.isUnrecordedCopyOf(ctx, v.Path, dstAbs, relTarget) {
				method, linkErr, err = "existing", nil, nil
			}
			if err != nil {
				if retryErr == nil && isTransientPlaceErr(ctx, err) {
					retryErr = err
				}
				if waitErr == nil && isTransientPlaceErr(ctx, err) && !errors.Is(err, ErrTargetExists) {
					waitErr = err
				}
				leftBehind++
				continue
			}
		}
		if method == "copy" && linkErr != nil && firstCopyLinkErr == nil {
			firstCopyLinkErr = linkErr
		}
		if firstRel == "" {
			firstRel = relTarget
			firstMethod = method
		}
		totalBytes += v.SizeBytes
		totalEpisodes += len(epIDs)
		placedTargets[targetKey] = true
		for _, id := range epIDs {
			placedEpisodes[id] = true
		}
		placed = append(placed, placedEp{
			episodeIDs:      epIDs,
			relTarget:       relTarget,
			dstAbs:          dstAbs,
			srcPath:         v.Path,
			sizeBytes:       v.SizeBytes,
			method:          method,
			inPlaceReplaced: inPlaceReplaced,
		})
	}
	if len(placed) == 0 && retryErr != nil {
		return Result{DownloadID: item.ID, Status: "failed", Reason: retryErr.Error()}, retryErr
	}
	if len(placed) == 0 && ctx.Err() != nil {
		return Result{DownloadID: item.ID, Status: "failed", Reason: ctx.Err().Error()}, ctx.Err()
	}
	if len(placed) == 0 {
		msg := "no episodes in season pack matched tracked TV episodes"
		if keptInLibrary > 0 {
			msg = "nothing to import: these episodes are already in the library in the same or better quality; to use this pack anyway, delete them from the library and import it again"
		} else if len(unmatched) > 0 {
			msg += ": " + strings.Join(unmatched, "; ")
		}
		err := errors.New(msg)
		s.markFailed(ctx, item, "failed", err.Error(), false, false)
		return Result{DownloadID: item.ID, Status: "failed", Reason: err.Error()}, err
	}

	var replacedPaths []string
	seenReplaced := map[string]bool{}
	packMQ := make([]string, len(placed))
	for i, p := range placed {
		packMQ[i] = buildMeasuredQualityWithProbe(ctx, p.dstAbs, p.relTarget, item.ReleaseTitle, filepath.Base(p.srcPath), p.sizeBytes)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	txErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curState string
		if err := tx.QueryRowContext(ctx, "SELECT state FROM downloads WHERE id = ?", item.ID).Scan(&curState); err != nil {
			return err
		}
		if curState == "imported" {
			return nil
		}
		if curState == "failed" || curState == "blocked" {
			return fmt.Errorf("download is in terminal state %q", curState)
		}
		// With episodes still waiting on a temporary error the download stays active, so the
		// next pass places them and the job is not cleaned up meanwhile.
		if waitErr == nil {
			if err := s.dl.AdvanceTx(ctx, tx, item.ID, curState, "imported", placed[0].srcPath, firstRel, downloads.PartialImportMarker(leftBehind)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE downloads SET final_root_id = ?, final_root_source = 'import' WHERE id = ?", destRootID, item.ID); err != nil {
				return err
			}
		}
		var epRoot any
		if destRootID != "" {
			epRoot = destRootID
		}
		for i, p := range placed {
			for _, epID := range p.episodeIDs {
				var oldPath string
				_ = tx.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", epID).Scan(&oldPath)
				if oldPath != "" && oldPath != p.relTarget && !seenReplaced[oldPath] {
					seenReplaced[oldPath] = true
					replacedPaths = append(replacedPaths, oldPath)
				}
				if _, err := tx.ExecContext(ctx,
					"UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, root_id = COALESCE(?, root_id), updated_at = ? WHERE id = ?",
					p.relTarget, p.sizeBytes, packMQ[i], epRoot, now, epID,
				); err != nil {
					return err
				}
			}
		}
		if waitErr != nil {
			return nil
		}
		return releaseEpisodesNotInPack(ctx, tx, item, now)
	})
	if txErr != nil {
		for _, p := range placed {
			if p.method != "existing" && !p.inPlaceReplaced {
				_ = os.Remove(p.dstAbs)
			}
		}
		return Result{DownloadID: item.ID, Status: "failed", Reason: txErr.Error()}, txErr
	}

	for _, oldRel := range replacedPaths {
		s.cleanupReplacedFile(ctx, mediaDir, oldRel)
	}
	for _, p := range placed {
		if p.inPlaceReplaced {
			removeSubtitlesOf(p.dstAbs)
		}
		totalSubs += importSidecarSubtitles(ctx, mediaDir, p.srcPath, p.dstAbs, lowDisk)
	}
	if waitErr != nil {
		slog.Warn("season pack import stopped part-way and will retry",
			"download_id", item.ID,
			"episodes_placed", totalEpisodes,
			"left_behind", leftBehind,
			"reason", waitErr.Error(),
		)
		return Result{DownloadID: item.ID, Status: "failed", Reason: waitErr.Error(), LeftBehind: leftBehind}, waitErr
	}
	s.clearRetry(item.ID)
	note := copyFallbackNote(firstMethod, firstCopyLinkErr)
	if note == "" && firstCopyLinkErr != nil {
		note = copyFallbackNote("copy", firstCopyLinkErr)
	}
	if note != "" {
		slog.Warn("season pack import fell back from hardlink to copy",
			"download_id", item.ID,
			"episodes_imported", totalEpisodes,
			"note", note,
		)
	}
	if s.ev != nil {
		payload := map[string]any{
			"id":                 item.ID,
			"title_id":           item.TitleID,
			"method":             firstMethod,
			"final_path":         firstRel,
			"episodes_imported":  totalEpisodes,
			"size_bytes":         totalBytes,
			"subtitles_imported": totalSubs,
			"client_name":        item.ClientName,
		}
		if rc := replacedInPlaceCount + len(replacedPaths); rc > 0 {
			payload["replaced_count"] = rc
		}
		if note != "" {
			payload["note"] = note
		}
		_, _ = s.ev.Publish(ctx, "download.imported", payload, "download", strconv.FormatInt(item.ID, 10))
	}
	reason := fmt.Sprintf("imported %d episodes from season pack", len(placed))
	if keptInLibrary > 0 {
		reason += fmt.Sprintf("; kept %d already in the library in the same or better quality", keptInLibrary)
	}
	return Result{
		DownloadID:        item.ID,
		Status:            "imported",
		Method:            firstMethod,
		FinalPath:         firstRel,
		SizeBytes:         totalBytes,
		SubtitlesImported: totalSubs,
		Reason:            reason,
		Note:              note,
		LeftBehind:        leftBehind,
	}, nil
}
