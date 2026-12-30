package importer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/scanner"
)

var unrelatedGenericStems = map[string]bool{
	"movie": true, "film": true, "video": true, "main": true, "feature": true,
	"disc1": true, "disc2": true, "part1": true, "part2": true,
}

var unrelatedStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "and": true, "in": true,
	"on": true, "at": true, "to": true, "for": true, "by": true, "with": true,
	"part": true, "movie": true, "film": true, "vol": true,
}

func titleContentTokens(raw string) map[string]bool {
	out := map[string]bool{}
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		tok := b.String()
		b.Reset()
		if len(tok) >= 2 && !unrelatedStopwords[tok] {
			out[tok] = true
		}
	}
	for _, r := range strings.ToLower(scanner.FoldLatinDiacritics(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func hasTokenOverlap(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return true // cannot confidently disprove match when either side has no significant tokens
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

const (
	sizeCheckMinRelease = 200 << 20 // releases smaller than this are not checked by size
	sizeCheckFactor     = 20        // a release this many times larger than its videos is a fake
)

// wrongContentReason returns why a download must be held instead of imported as its movie or
// episode: its video is clearly something else, or far too small for the release that was grabbed.
// It returns "" when nothing speaks against the video. videos is sorted largest first.
func (s *Service) wrongContentReason(ctx context.Context, item downloads.DownloadItem, videos []PickedVideo) string {
	base, size := filepath.Base(videos[0].Path), videos[0].SizeBytes
	switch {
	case item.SlotID > 0:
		var title string
		var year int
		err := s.db.Main.QueryRowContext(ctx,
			"SELECT t.title, t.year FROM slots s JOIN titles t ON t.id = s.title_id WHERE s.id = ? AND t.media_type = 'movie'",
			item.SlotID,
		).Scan(&title, &year)
		if err == nil && strings.TrimSpace(title) != "" {
			if reason := detectUnrelatedMovieFile(base, title, year, item.ReleaseTitle, size); reason != "" {
				return reason
			}
		}
	case item.EpisodeID > 0:
		if reason := s.detectOtherEpisodeFile(ctx, item, base, size); reason != "" {
			return reason
		}
	default:
		return ""
	}

	if scanner.ParseFilename(item.ReleaseTitle+".mkv", 0).IsSeasonPack {
		return ""
	}
	var releaseBytes, videoBytes int64
	if err := s.db.Main.QueryRowContext(ctx, "SELECT size_bytes FROM downloads WHERE id = ?", item.ID).Scan(&releaseBytes); err != nil {
		return ""
	}
	for _, v := range videos {
		videoBytes += v.SizeBytes
	}
	if releaseBytes >= sizeCheckMinRelease && videoBytes < releaseBytes/sizeCheckFactor {
		return fmt.Sprintf("held for review: the video %q has only %d MB although the release was listed with %d MB", base, videoBytes>>20, releaseBytes>>20)
	}
	return ""
}

// fakeUpgradeReason returns why a video must not replace the library's file: measured, its resolution
// is lower than both the file it would replace and what the release claims. An honest lower quality
// was picked on purpose, and a video that cannot be measured is let through.
func (s *Service) fakeUpgradeReason(ctx context.Context, item downloads.DownloadItem, v PickedVideo) string {
	table, id := "slots", item.SlotID
	if id == 0 {
		table, id = "episodes", item.EpisodeID
	}
	if id == 0 {
		return ""
	}
	var have string
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT measured_quality FROM "+table+" WHERE id = ? AND status = 'available' AND file_path <> ''", id).Scan(&have); err != nil {
		return ""
	}
	base := filepath.Base(v.Path)
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	insp, err := media.InspectFile(probeCtx, v.Path, base)
	if err != nil {
		return ""
	}
	measured := insp.Probe.MeasuredResolution
	haveRes, _ := qualityRanks(have)
	claimedRes, _ := qualityRanks(buildMeasuredQualityJSON(item.ReleaseTitle, base, v.SizeBytes))
	newRes, _ := qualityRanks(`{"resolution":"` + measured + `"}`)
	if newRes == 0 || newRes >= haveRes || newRes >= claimedRes {
		return ""
	}
	return fmt.Sprintf("held for review: the video %q is really %s, lower than its release name says and than the file in the library, which was kept", base, measured)
}

// detectOtherEpisodeFile returns a review reason when the video names an episode that is neither the
// wanted one nor the one the release title names. The release title counts because a release can be
// picked under a numbering the library does not store.
func (s *Service) detectOtherEpisodeFile(ctx context.Context, item downloads.DownloadItem, videoBase string, sizeBytes int64) string {
	if scanner.LooksObfuscatedStem(strings.TrimSuffix(videoBase, filepath.Ext(videoBase))) {
		return ""
	}
	got := scanner.ParseFilename(videoBase, sizeBytes)
	if got.Kind != scanner.KindEpisode || got.Season <= 0 || got.Episode <= 0 || got.Absolute > 0 || got.AirDate != "" {
		return ""
	}
	covers := func(season, episode int) bool {
		return season == got.Season && episode >= got.Episode && episode <= max(got.Episode, got.EpisodeEnd)
	}
	var title string
	var season, episode, absolute, sceneSeason, sceneEpisode int
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT t.title, e.season_number, e.episode_number, e.absolute_number, e.scene_season, e.scene_episode FROM episodes e JOIN titles t ON t.id = e.title_id WHERE e.id = ?",
		item.EpisodeID,
	).Scan(&title, &season, &episode, &absolute, &sceneSeason, &sceneEpisode); err != nil {
		return ""
	}
	if covers(season, episode) || covers(sceneSeason, sceneEpisode) || (absolute > 0 && covers(got.Season, absolute)) {
		return ""
	}
	if rel := scanner.ParseFilename(item.ReleaseTitle+".mkv", 0); rel.Kind == scanner.KindEpisode && covers(rel.Season, rel.Episode) {
		return ""
	}
	return fmt.Sprintf("held for review: extracted file %q looks like S%02dE%02d instead of S%02dE%02d of %q",
		videoBase, got.Season, got.Episode, season, episode, title)
}

// detectUnrelatedMovieFile returns a review reason only when a non-obfuscated video name clearly
// identifies a TV episode or a different movie from a different year.
func detectUnrelatedMovieFile(videoBase, expectedTitle string, expectedYear int, releaseTitle string, sizeBytes int64) string {
	stem := strings.TrimSpace(strings.TrimSuffix(videoBase, filepath.Ext(videoBase)))
	if len(stem) < 4 || scanner.LooksObfuscatedStem(stem) || unrelatedGenericStems[strings.ToLower(stem)] {
		return ""
	}
	parsed := scanner.ParseFilename(videoBase, sizeBytes)

	// Case 1: Extracted file is clearly a TV episode (e.g. "Show.S02E05.1080p.mkv") inside a movie download.
	if parsed.Kind == scanner.KindEpisode && parsed.Season > 0 && parsed.Episode > 0 {
		return fmt.Sprintf("held for review: extracted file %q looks like TV episode S%02dE%02d instead of movie %q",
			videoBase, parsed.Season, parsed.Episode, expectedTitle)
	}

	// Case 2: Extracted file parses as a different movie with a year gap >= 2 AND zero significant title overlap.
	if parsed.Kind == scanner.KindMovie && len(strings.TrimSpace(parsed.Title)) >= 4 && expectedYear > 0 && parsed.Year > 0 {
		diff := parsed.Year - expectedYear
		if diff < 0 {
			diff = -diff
		}
		if diff >= 2 {
			gotToks := titleContentTokens(parsed.Title)
			for _, alt := range parsed.AltTitles {
				for k := range titleContentTokens(alt) {
					gotToks[k] = true
				}
			}
			expToks := titleContentTokens(expectedTitle)
			if releaseTitle != "" {
				relParsed := scanner.ParseFilename(releaseTitle+".mkv", 0)
				for k := range titleContentTokens(relParsed.Title) {
					expToks[k] = true
				}
			}
			if !hasTokenOverlap(gotToks, expToks) {
				return fmt.Sprintf("held for review: extracted file %q (%s, %d) does not match movie %q (%d)",
					videoBase, parsed.Title, parsed.Year, expectedTitle, expectedYear)
			}
		}
	}
	return ""
}

// resolveTargetAndEpisodes resolves both the target media path spec and every tracked episode ID
// covered by a single imported video file (including single-file multi-episode releases such as
// 2-part premieres/finales "S01E01E02" or "S01E01-E03", and title-level TV grabs).
func (s *Service) resolveTargetAndEpisodes(ctx context.Context, item downloads.DownloadItem, videoBase string, sizeBytes int64) (Target, []int64) {
	ext := filepath.Ext(videoBase)
	spec := s.resolveTargetSpec(ctx, item, ext)
	if item.SlotID > 0 {
		return spec, nil
	}

	parseMultiCandidate := func() scanner.Parsed {
		p := scanner.ParseFilename(videoBase, sizeBytes)
		if p.Kind == scanner.KindEpisode && p.EpisodeEnd > p.Episode {
			return p
		}
		if rt := strings.TrimSpace(item.ReleaseTitle); rt != "" {
			pr := scanner.ParseFilename(rt+ext, sizeBytes)
			if pr.Kind == scanner.KindEpisode && (pr.EpisodeEnd > pr.Episode || p.Kind != scanner.KindEpisode) {
				return pr
			}
		}
		return p
	}

	if item.EpisodeID > 0 {
		epIDs := []int64{item.EpisodeID}
		var titleID int64
		var showTitle string
		var dbSeason, dbEp, sceneSeason, sceneEp int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT e.title_id, t.title, e.season_number, e.episode_number, COALESCE(e.scene_season, 0), COALESCE(e.scene_episode, 0) "+
				"FROM episodes e INNER JOIN titles t ON t.id = e.title_id WHERE e.id = ?",
			item.EpisodeID,
		).Scan(&titleID, &showTitle, &dbSeason, &dbEp, &sceneSeason, &sceneEp); err != nil {
			return spec, epIDs
		}

		parsed := parseMultiCandidate()
		if parsed.Kind == scanner.KindEpisode && parsed.Season >= 0 && parsed.Episode > 0 &&
			parsed.EpisodeEnd > parsed.Episode && parsed.EpisodeEnd-parsed.Episode <= 6 {
			// Verify the multi-episode range actually includes this target episode (canonical or scene numbering).
			matchesCanon := parsed.Season == dbSeason && dbEp >= parsed.Episode && dbEp <= parsed.EpisodeEnd
			matchesScene := sceneSeason > 0 && parsed.Season == sceneSeason && sceneEp >= parsed.Episode && sceneEp <= parsed.EpisodeEnd
			if matchesCanon || matchesScene {
				seen := map[int64]bool{}
				resolved := make([]int64, 0, parsed.EpisodeEnd-parsed.Episode+1)
				canonSeason, canonStart, canonEnd := dbSeason, dbEp, dbEp
				preferScene := matchesScene && !matchesCanon
				for epNum := parsed.Episode; epNum <= parsed.EpisodeEnd; epNum++ {
					var eid int64
					var sNum, eNum int
					var query string
					if preferScene {
						query = "SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) ORDER BY CASE WHEN scene_season > 0 AND scene_season = ? AND scene_episode = ? THEN 0 ELSE 1 END, id ASC LIMIT 1"
					} else {
						query = "SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) ORDER BY CASE WHEN season_number = ? AND episode_number = ? THEN 0 ELSE 1 END, id ASC LIMIT 1"
					}
					if qerr := s.db.Main.QueryRowContext(ctx,
						query,
						titleID, parsed.Season, epNum, parsed.Season, epNum, parsed.Season, epNum,
					).Scan(&eid, &sNum, &eNum); qerr == nil && eid > 0 && !seen[eid] {
						seen[eid] = true
						resolved = append(resolved, eid)
						if sNum == canonSeason {
							if eNum < canonStart {
								canonStart = eNum
							}
							if eNum > canonEnd {
								canonEnd = eNum
							}
						}
					}
				}
				if !seen[item.EpisodeID] {
					resolved = append([]int64{item.EpisodeID}, resolved...)
				}
				if len(resolved) > 1 && canonEnd > canonStart {
					spec = Target{
						Kind:       "episode",
						Title:      showTitle,
						Season:     canonSeason,
						Episode:    canonStart,
						EpisodeEnd: canonEnd,
						Ext:        ext,
					}
					return spec, resolved
				}
			}
		}
		return spec, epIDs
	}

	// Title-level single-file TV download (item.EpisodeID == 0, TitleID points to a TV series).
	if item.TitleID != nil && *item.TitleID > 0 && spec.Kind == "generic" {
		var mediaType, showTitle string
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT media_type, title FROM titles WHERE id = ?",
			*item.TitleID,
		).Scan(&mediaType, &showTitle); err == nil && mediaType == "tv" {
			parsed := parseMultiCandidate()
			if parsed.Kind == scanner.KindEpisode {
				var resolved []int64
				var canonSeason, canonStart, canonEnd int
				first := false
				addMatch := func(eid int64, sNum, eNum int) {
					resolved = append(resolved, eid)
					if !first {
						canonSeason, canonStart, canonEnd = sNum, eNum, eNum
						first = true
					} else if sNum == canonSeason && eNum > canonEnd {
						canonEnd = eNum
					}
				}
				if parsed.Absolute > 0 {
					endAbs := parsed.Absolute
					if parsed.EpisodeEnd > parsed.Absolute && parsed.EpisodeEnd-parsed.Absolute <= 6 {
						endAbs = parsed.EpisodeEnd
					}
					for absNum := parsed.Absolute; absNum <= endAbs; absNum++ {
						var eid int64
						var sNum, eNum int
						qerr := s.db.Main.QueryRowContext(ctx,
							"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND absolute_number = ? LIMIT 1",
							*item.TitleID, absNum,
						).Scan(&eid, &sNum, &eNum)
						if qerr != nil && parsed.Season > 0 {
							qerr = s.db.Main.QueryRowContext(ctx,
								"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) ORDER BY CASE WHEN season_number = ? AND episode_number = ? THEN 0 ELSE 1 END, id ASC LIMIT 1",
								*item.TitleID, parsed.Season, absNum, parsed.Season, absNum, parsed.Season, absNum,
							).Scan(&eid, &sNum, &eNum)
						}
						if qerr == nil && eid > 0 {
							addMatch(eid, sNum, eNum)
						}
					}
				} else if parsed.Season >= 0 && parsed.Episode > 0 {
					endEp := parsed.Episode
					if parsed.EpisodeEnd > parsed.Episode && parsed.EpisodeEnd-parsed.Episode <= 6 {
						endEp = parsed.EpisodeEnd
					}
					for epNum := parsed.Episode; epNum <= endEp; epNum++ {
						var eid int64
						var sNum, eNum int
						if qerr := s.db.Main.QueryRowContext(ctx,
							"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND ((season_number = ? AND episode_number = ?) OR (scene_season > 0 AND scene_season = ? AND scene_episode = ?)) ORDER BY CASE WHEN season_number = ? AND episode_number = ? THEN 0 ELSE 1 END, id ASC LIMIT 1",
							*item.TitleID, parsed.Season, epNum, parsed.Season, epNum, parsed.Season, epNum,
						).Scan(&eid, &sNum, &eNum); qerr == nil && eid > 0 {
							addMatch(eid, sNum, eNum)
						}
					}
				} else if parsed.AirDate != "" {
					var eid int64
					var sNum, eNum int
					if qerr := s.db.Main.QueryRowContext(ctx,
						"SELECT id, season_number, episode_number FROM episodes WHERE title_id = ? AND air_date = ? LIMIT 1",
						*item.TitleID, parsed.AirDate,
					).Scan(&eid, &sNum, &eNum); qerr == nil && eid > 0 {
						addMatch(eid, sNum, eNum)
					}
				}
				if len(resolved) > 0 {
					return Target{
						Kind:       "episode",
						Title:      showTitle,
						Season:     canonSeason,
						Episode:    canonStart,
						EpisodeEnd: canonEnd,
						Ext:        ext,
					}, resolved
				}
			}
		}
	}

	return spec, nil
}

func (s *Service) resolveTargetSpec(ctx context.Context, item downloads.DownloadItem, ext string) Target {
	if item.SlotID > 0 {
		var title, label string
		var year int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT t.title, t.year, s.label FROM slots s INNER JOIN titles t ON t.id = s.title_id WHERE s.id = ?",
			item.SlotID,
		).Scan(&title, &year, &label); err == nil {
			return Target{Kind: "movie", Title: title, Year: year, SlotLabel: label, Ext: ext}
		}
	}
	if item.EpisodeID > 0 {
		var title string
		var se, ep int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT t.title, e.season_number, e.episode_number FROM episodes e INNER JOIN titles t ON t.id = e.title_id WHERE e.id = ?",
			item.EpisodeID,
		).Scan(&title, &se, &ep); err == nil {
			return Target{Kind: "episode", Title: title, Season: se, Episode: ep, Ext: ext}
		}
	}
	if item.TitleID != nil && *item.TitleID > 0 {
		var mediaType, title string
		var year int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT media_type, title, year FROM titles WHERE id = ?",
			*item.TitleID,
		).Scan(&mediaType, &title, &year); err == nil && mediaType == "movie" {
			return Target{Kind: "movie", Title: title, Year: year, Ext: ext}
		}
	}
	return Target{Kind: "generic", ReleaseName: item.ReleaseTitle, Ext: ext}
}

// targetTitleID returns the title a download imports into, looked up through its slot or episode
// when the download itself does not name one.
func (s *Service) targetTitleID(ctx context.Context, item downloads.DownloadItem) int64 {
	if item.TitleID != nil && *item.TitleID > 0 {
		return *item.TitleID
	}
	var id int64
	switch {
	case item.SlotID > 0:
		_ = s.db.Main.QueryRowContext(ctx, "SELECT title_id FROM slots WHERE id = ?", item.SlotID).Scan(&id)
	case item.EpisodeID > 0:
		_ = s.db.Main.QueryRowContext(ctx, "SELECT title_id FROM episodes WHERE id = ?", item.EpisodeID).Scan(&id)
	}
	return id
}

// moveReplacedToFittingVersion hands the file a movie version is about to lose to another version of
// the movie that has none and that the file fits better, for example a 1080p file that was filed
// under the 4K version. It reports whether the file was moved; otherwise it is replaced as usual.
func moveReplacedToFittingVersion(ctx context.Context, tx *sql.Tx, slotID int64, profiles []decision.IntentProfile, now string) (bool, error) {
	var titleID int64
	var profile, path, measured string
	if err := tx.QueryRowContext(ctx, "SELECT title_id, profile, file_path, measured_quality FROM slots WHERE id = ?", slotID).Scan(&titleID, &profile, &path, &measured); err != nil {
		return false, err
	}
	name := scanner.ParseFilename(path, 0).Quality
	var known struct {
		Resolution string `json:"resolution"`
	}
	_ = json.Unmarshal([]byte(measured), &known)
	resolution := known.Resolution
	if resolution == "" || resolution == "unknown" {
		resolution = name.Resolution
	}
	other, fit, err := scanner.OpenVersionFor(ctx, tx, titleID, resolution, name.Edition, profiles)
	if err != nil || other == 0 || fit <= scanner.VersionFit(profile, resolution, profiles) {
		return false, err
	}
	_, err = tx.ExecContext(ctx,
		"UPDATE slots SET (status, file_path, file_size_bytes, measured_quality, root_id) = "+
			"(SELECT 'available', file_path, file_size_bytes, measured_quality, root_id FROM slots WHERE id = ?), updated_at = ? WHERE id = ?",
		slotID, now, other)
	return err == nil, err
}
