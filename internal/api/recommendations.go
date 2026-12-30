package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
)

const (
	maxNewEpisodeRailItems    = 16
	maxRecommendationRails    = 3
	maxFallbackLibraryRails   = 2
	maxRecommendationRailHits = 14
	maxWatchlistItemsPerUser  = 500
	recommendationsTimeout    = 3500 * time.Millisecond
)

var watchlistPosterPathRe = regexp.MustCompile(`^/[A-Za-z0-9._-]+$`)

// NewEpisodeRailItem represents a TV series the viewer has previously watched that now has
// newer available episodes ready to play.
type NewEpisodeRailItem struct {
	TitleID                 int64  `json:"title_id"`
	TMDBID                  int64  `json:"tmdb_id"`
	MediaType               string `json:"media_type"`
	Title                   string `json:"title"`
	PosterURL               string `json:"poster_url"`
	NextSeason              int    `json:"next_season"`
	NextEpisode             int    `json:"next_episode"`
	SeasonNumber            int    `json:"season_number"`
	EpisodeNumber           int    `json:"episode_number"`
	EpisodeTitle            string `json:"episode_title"`
	EpisodeID               int64  `json:"episode_id"`
	UnwatchedAvailableCount int    `json:"unwatched_available_count"`
	UnwatchedCount          int    `json:"unwatched_count"`
	Playable                bool   `json:"playable"`
}

// RecommendationRail groups recommendation hits under a personalized or library-inspired seed.
type RecommendationRail struct {
	Kind          string                    `json:"kind"`
	Label         string                    `json:"label"`
	Title         string                    `json:"title"`
	SeedTitle     string                    `json:"seed_title,omitempty"`
	SeedTMDBID    int64                     `json:"seed_tmdb_id"`
	SeedMediaType string                    `json:"seed_media_type"`
	Items         []metadata.MovieSearchHit `json:"items"`
}

// WatchlistItem represents a caller's personal bookmarked movie or TV series.
type WatchlistItem struct {
	ID              int64  `json:"id"`
	MediaType       string `json:"media_type"`
	TMDBID          int64  `json:"tmdb_id"`
	Title           string `json:"title"`
	Year            int    `json:"year"`
	PosterPath      string `json:"poster_path"`
	PosterURL       string `json:"poster_url,omitempty"`
	AutoRequest     bool   `json:"auto_request"`
	CreatedAt       string `json:"created_at"`
	TitleID         int64  `json:"title_id,omitempty"`
	Playable        bool   `json:"playable"`
	NewlyPlayable   bool   `json:"newly_playable"`
	RequestStatus   string `json:"request_status,omitempty"`
	AutoRequested   bool   `json:"auto_requested,omitempty"`
	AutoRequestNote string `json:"auto_request_note,omitempty"`
}

func (s *Server) handleDiscoverRecommendations(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := metadata.WithLanguage(r.Context(), r.URL.Query().Get("lang"))
	scope := s.currentMediaScope(ctx)
	allowedTitles := s.visibleTitleIDs(ctx, user)
	if scope == "none" || (allowedTitles != nil && len(allowedTitles) == 0) {
		writeJSON(w, http.StatusOK, map[string]any{
			"new_episodes_label": "Continue Bingeing — New Episodes Available",
			"new_episodes":       []NewEpisodeRailItem{},
			"rails":              []RecommendationRail{},
		})
		return
	}

	var kidAllowedKeys map[string]bool
	if user.Role == "kid" {
		kidAllowedKeys = s.auth.AllowedKeysForKid(ctx, user.ID)
		if len(kidAllowedKeys) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"new_episodes_label": "Continue Bingeing — New Episodes Available",
				"new_episodes":       []NewEpisodeRailItem{},
				"rails":              []RecommendationRail{},
			})
			return
		}
	}

	hidden := map[string]bool{}
	if user.ID > 0 && s.blacklist != nil {
		hidden = s.blacklist.HiddenKeys(ctx, user.Username)
	}

	newEpisodes := []NewEpisodeRailItem{}
	if user.ID > 0 && matchesMediaScope(scope, "tv") {
		newEpisodes = s.loadNewEpisodesRail(ctx, user, allowedTitles, hidden)
	}

	rails := s.loadRecommendationRails(ctx, user, scope, allowedTitles, kidAllowedKeys, hidden)
	writeJSON(w, http.StatusOK, map[string]any{
		"new_episodes_label": "Continue Bingeing — New Episodes Available",
		"new_episodes":       newEpisodes,
		"rails":              rails,
	})
}

type seriesWatchSummary struct {
	lastWatchedAt string
	maxSeason     int
	maxEpisode    int
	completedEps  map[int64]bool
	completedSE   map[[2]int]bool
	completedPath map[string]bool
}

func (s *Server) loadNewEpisodesRail(ctx context.Context, user *auth.User, allowedTitles map[int64]bool, hidden map[string]bool) []NewEpisodeRailItem {
	if user == nil || user.ID <= 0 || s.db == nil || s.db.Main == nil {
		return []NewEpisodeRailItem{}
	}

	watched := map[int64]*seriesWatchSummary{}
	ensureSummary := func(tid int64) *seriesWatchSummary {
		sw := watched[tid]
		if sw == nil {
			sw = &seriesWatchSummary{
				completedEps:  map[int64]bool{},
				completedSE:   map[[2]int]bool{},
				completedPath: map[string]bool{},
			}
			watched[tid] = sw
		}
		return sw
	}
	bumpMax := func(sw *seriesWatchSummary, season, episode int) {
		if season <= 0 && episode <= 0 {
			return
		}
		if season > sw.maxSeason || (season == sw.maxSeason && episode > sw.maxEpisode) {
			sw.maxSeason = season
			sw.maxEpisode = episode
		}
	}

	// 1. Collect TV engagement and completed episodes from watch_progress.
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT wp.title_id, COALESCE(wp.episode_id, 0), COALESCE(ep.season_number, 0), COALESCE(ep.episode_number, 0),
		       wp.rel_path, wp.position_s, wp.completed, wp.updated_at
		FROM watch_progress wp
		LEFT JOIN episodes ep ON ep.id = wp.episode_id
		WHERE wp.user_id = ? AND wp.title_id IS NOT NULL AND wp.title_id > 0`,
		user.ID,
	); err == nil {
		for rows.Next() {
			var tid, epID int64
			var season, episode, comp int
			var relPath, updatedAt string
			var pos float64
			if rows.Scan(&tid, &epID, &season, &episode, &relPath, &pos, &comp, &updatedAt) != nil {
				continue
			}
			if allowedTitles != nil && !allowedTitles[tid] {
				continue
			}
			engaged := comp != 0 || pos >= 60
			if !engaged && watched[tid] == nil {
				continue
			}
			sw := ensureSummary(tid)
			if engaged && updatedAt > sw.lastWatchedAt {
				sw.lastWatchedAt = updatedAt
			}
			if engaged {
				bumpMax(sw, season, episode)
			}
			if comp != 0 {
				if epID > 0 {
					sw.completedEps[epID] = true
				}
				if season > 0 && episode > 0 {
					sw.completedSE[[2]int{season, episode}] = true
				}
				if clean := strings.ToLower(normalizeRelPath(relPath)); clean != "" {
					sw.completedPath[clean] = true
				}
			}
		}
		_ = rows.Close()
	}

	// 2. Collect TV engagement and completed episodes from watch_history.
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT title_id, season, episode, rel_path, watched_sec, completed, updated_at
		FROM watch_history
		WHERE user_id = ? AND title_id > 0`,
		user.ID,
	); err == nil {
		for rows.Next() {
			var tid int64
			var season, episode, watchedSec, comp int
			var relPath, updatedAt string
			if rows.Scan(&tid, &season, &episode, &relPath, &watchedSec, &comp, &updatedAt) != nil {
				continue
			}
			if allowedTitles != nil && !allowedTitles[tid] {
				continue
			}
			engaged := comp != 0 || watchedSec >= 60
			if !engaged && watched[tid] == nil {
				continue
			}
			sw := ensureSummary(tid)
			if engaged && updatedAt > sw.lastWatchedAt {
				sw.lastWatchedAt = updatedAt
			}
			if engaged {
				bumpMax(sw, season, episode)
			}
			if comp != 0 {
				if season > 0 && episode > 0 {
					sw.completedSE[[2]int{season, episode}] = true
				}
				if clean := strings.ToLower(normalizeRelPath(relPath)); clean != "" {
					sw.completedPath[clean] = true
				}
			}
		}
		_ = rows.Close()
	}

	var titleIDs []int64
	for tid, sw := range watched {
		if sw.lastWatchedAt != "" {
			titleIDs = append(titleIDs, tid)
		}
	}
	if len(titleIDs) == 0 {
		return []NewEpisodeRailItem{}
	}
	sort.Slice(titleIDs, func(i, j int) bool {
		return watched[titleIDs[i]].lastWatchedAt > watched[titleIDs[j]].lastWatchedAt
	})
	if len(titleIDs) > 64 {
		titleIDs = titleIDs[:64]
	}

	// Also match watch_progress / watch_history rel_path against episode file_path for maxSeason/maxEpisode
	// when a progress row did not populate episode_id or season/episode directly.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(titleIDs)), ",")
	args := make([]any, len(titleIDs))
	for i, id := range titleIDs {
		args[i] = id
	}

	type availEp struct {
		epID      int64
		season    int
		episode   int
		epTitle   string
		filePath  string
		title     string
		tmdbID    int64
		posterURL string
	}
	byTitle := map[int64][]availEp{}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT t.id, COALESCE(t.tmdb_id, 0), t.title, t.poster_url,
		        e.id, e.season_number, e.episode_number, COALESCE(e.name, ''), COALESCE(e.file_path, '')
		 FROM episodes e
		 INNER JOIN titles t ON t.id = e.title_id
		 WHERE t.id IN (`+placeholders+`) AND lower(trim(t.media_type)) = 'tv' AND e.status = 'available'
		 ORDER BY t.id ASC, e.season_number ASC, e.episode_number ASC`,
		args...,
	)
	if err != nil {
		return []NewEpisodeRailItem{}
	}
	for rows.Next() {
		var tid int64
		var ae availEp
		if rows.Scan(&tid, &ae.tmdbID, &ae.title, &ae.posterURL, &ae.epID, &ae.season, &ae.episode, &ae.epTitle, &ae.filePath) != nil {
			continue
		}
		if ae.season <= 0 {
			continue
		}
		sw := watched[tid]
		if sw != nil && ae.filePath != "" {
			lowFP := strings.ToLower(normalizeRelPath(ae.filePath))
			if sw.completedPath[lowFP] {
				sw.completedEps[ae.epID] = true
				sw.completedSE[[2]int{ae.season, ae.episode}] = true
				bumpMax(sw, ae.season, ae.episode)
			}
		}
		byTitle[tid] = append(byTitle[tid], ae)
	}
	_ = rows.Close()

	out := make([]NewEpisodeRailItem, 0, min(len(titleIDs), maxNewEpisodeRailItems))
	for _, tid := range titleIDs {
		eps := byTitle[tid]
		if len(eps) == 0 {
			continue
		}
		first := eps[0]
		if first.tmdbID > 0 && hidden[fmt.Sprintf("tv:%d", first.tmdbID)] {
			continue
		}
		sw := watched[tid]
		var next *availEp
		unwatchedCount := 0
		for i := range eps {
			ep := &eps[i]
			lowFP := strings.ToLower(normalizeRelPath(ep.filePath))
			if sw.completedEps[ep.epID] || sw.completedSE[[2]int{ep.season, ep.episode}] || (lowFP != "" && sw.completedPath[lowFP]) {
				continue
			}
			if sw.maxSeason > 0 || sw.maxEpisode > 0 {
				if ep.season < sw.maxSeason || (ep.season == sw.maxSeason && ep.episode <= sw.maxEpisode) {
					continue
				}
			}
			unwatchedCount++
			if next == nil {
				next = ep
			}
		}
		if next == nil || unwatchedCount == 0 {
			continue
		}
		out = append(out, NewEpisodeRailItem{
			TitleID:                 tid,
			TMDBID:                  next.tmdbID,
			MediaType:               "tv",
			Title:                   next.title,
			PosterURL:               metadata.SafePosterURL(next.posterURL),
			NextSeason:              next.season,
			NextEpisode:             next.episode,
			SeasonNumber:            next.season,
			EpisodeNumber:           next.episode,
			EpisodeTitle:            next.epTitle,
			EpisodeID:               next.epID,
			UnwatchedAvailableCount: unwatchedCount,
			UnwatchedCount:          unwatchedCount,
			Playable:                true,
		})
		if len(out) >= maxNewEpisodeRailItems {
			break
		}
	}
	return out
}

type recSeed struct {
	mediaType  string
	tmdbID     int64
	title      string
	updatedAt  string
	isFallback bool
}

func (s *Server) loadRecommendationRails(
	ctx context.Context,
	user *auth.User,
	scope string,
	allowedTitles map[int64]bool,
	kidAllowedKeys map[string]bool,
	hidden map[string]bool,
) []RecommendationRail {
	if s.meta == nil || s.db == nil || s.db.Main == nil {
		return []RecommendationRail{}
	}

	seeds, completedKeys := s.highEngagementSeedsForUser(ctx, user, scope, allowedTitles, kidAllowedKeys, hidden)
	if len(seeds) == 0 {
		seeds = s.fallbackLibrarySeeds(ctx, scope, allowedTitles, kidAllowedKeys, hidden)
	}
	if len(seeds) == 0 {
		return []RecommendationRail{}
	}

	openReq := s.openRequestStatusByKey(ctx)
	rails := make([]RecommendationRail, 0, len(seeds))

	for _, sd := range seeds {
		recCtx, cancel := context.WithTimeout(ctx, recommendationsTimeout)
		hits, err := s.meta.RecommendationsFor(recCtx, sd.mediaType, sd.tmdbID)
		cancel()
		if err != nil || len(hits) == 0 {
			continue
		}

		seedKey := fmt.Sprintf("%s:%d", sd.mediaType, sd.tmdbID)
		filtered := make([]metadata.MovieSearchHit, 0, min(len(hits), maxRecommendationRailHits))
		seenInRail := map[string]bool{seedKey: true}

		for _, h := range hits {
			mt := strings.ToLower(strings.TrimSpace(h.MediaType))
			if mt != "movie" && mt != "tv" {
				mt = sd.mediaType
				h.MediaType = mt
			}
			if h.TMDBID <= 0 || !matchesMediaScope(scope, mt) {
				continue
			}
			key := fmt.Sprintf("%s:%d", mt, h.TMDBID)
			if seenInRail[key] || completedKeys[key] || hidden[key] {
				continue
			}
			if user.Role == "kid" {
				if !kidAllowedKeys[key] {
					continue
				}
				if s.cachedRatingExceedsKidMax(ctx, mt, h.TMDBID, user.MaxRating) {
					continue
				}
			}
			seenInRail[key] = true
			h.TitleID = 0
			h.Playable = false
			h.BecauseTitle = sd.title
			h.BecauseTMDBID = sd.tmdbID
			if st := openReq[key]; st != "" {
				h.RequestStatus = st
			}
			filtered = append(filtered, h)
			if len(filtered) >= maxRecommendationRailHits {
				break
			}
		}

		if len(filtered) == 0 {
			continue
		}
		s.decorateHitsWithLibraryStatus(ctx, user, filtered)

		kind := "because_you_watched"
		label := "Because You Watched " + sd.title
		seedTitle := sd.title
		if sd.isFallback {
			kind = "library_inspired"
			label = "Inspired by Your Library: " + sd.title
			seedTitle = ""
		}
		rails = append(rails, RecommendationRail{
			Kind:          kind,
			Label:         label,
			Title:         label,
			SeedTitle:     seedTitle,
			SeedTMDBID:    sd.tmdbID,
			SeedMediaType: sd.mediaType,
			Items:         filtered,
		})
	}
	return rails
}

func (s *Server) highEngagementSeedsForUser(
	ctx context.Context,
	user *auth.User,
	scope string,
	allowedTitles map[int64]bool,
	kidAllowedKeys map[string]bool,
	hidden map[string]bool,
) ([]recSeed, map[string]bool) {
	completedKeys := map[string]bool{}
	if user == nil || user.ID <= 0 {
		return nil, completedKeys
	}

	var candidates []recSeed
	// 1. Collect completed keys & high-engagement seeds (completed = 1 or position_s > 300) from watch_progress.
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT COALESCE(NULLIF(lower(trim(wp.media_type)), ''), lower(trim(COALESCE(t.media_type, '')))),
		       CASE WHEN wp.tmdb_id > 0 THEN wp.tmdb_id ELSE COALESCE(t.tmdb_id, 0) END AS eff_tmdb,
		       COALESCE(t.id, 0),
		       COALESCE(t.title, ''),
		       wp.position_s,
		       wp.completed,
		       wp.updated_at
		FROM watch_progress wp
		LEFT JOIN titles t ON t.id = wp.title_id
		WHERE wp.user_id = ?
		ORDER BY wp.updated_at DESC LIMIT 60`,
		user.ID,
	); err == nil {
		for rows.Next() {
			var mt, title, updatedAt string
			var tmdbID, tid int64
			var pos float64
			var comp int
			if rows.Scan(&mt, &tmdbID, &tid, &title, &pos, &comp, &updatedAt) != nil {
				continue
			}
			if (mt != "movie" && mt != "tv") || tmdbID <= 0 {
				continue
			}
			key := fmt.Sprintf("%s:%d", mt, tmdbID)
			if comp != 0 && mt == "movie" {
				completedKeys[key] = true
			}
			if comp == 0 && pos <= 300 {
				continue
			}
			if !matchesMediaScope(scope, mt) || hidden[key] {
				continue
			}
			if allowedTitles != nil && (tid == 0 || !allowedTitles[tid]) && !kidAllowedKeys[key] {
				continue
			}
			if strings.TrimSpace(title) == "" {
				continue
			}
			candidates = append(candidates, recSeed{
				mediaType: mt,
				tmdbID:    tmdbID,
				title:     strings.TrimSpace(title),
				updatedAt: updatedAt,
			})
		}
		_ = rows.Close()
	}

	// 2. Collect completed keys & high-engagement seeds (completed = 1 or watched_sec > 300) from watch_history.
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT COALESCE(NULLIF(lower(trim(wh.media_type)), ''), lower(trim(COALESCE(t.media_type, '')))),
		       CASE WHEN wh.tmdb_id > 0 THEN wh.tmdb_id ELSE COALESCE(t.tmdb_id, 0) END AS eff_tmdb,
		       COALESCE(t.id, wh.title_id),
		       COALESCE(NULLIF(t.title, ''), wh.title),
		       wh.watched_sec,
		       wh.completed,
		       wh.updated_at
		FROM watch_history wh
		LEFT JOIN titles t ON t.id = wh.title_id
		WHERE wh.user_id = ?
		ORDER BY wh.updated_at DESC LIMIT 60`,
		user.ID,
	); err == nil {
		for rows.Next() {
			var mt, title, updatedAt string
			var tmdbID, tid int64
			var watchedSec, comp int
			if rows.Scan(&mt, &tmdbID, &tid, &title, &watchedSec, &comp, &updatedAt) != nil {
				continue
			}
			if (mt != "movie" && mt != "tv") || tmdbID <= 0 {
				continue
			}
			key := fmt.Sprintf("%s:%d", mt, tmdbID)
			if comp != 0 && mt == "movie" {
				completedKeys[key] = true
			}
			if comp == 0 && watchedSec <= 300 {
				continue
			}
			if !matchesMediaScope(scope, mt) || hidden[key] {
				continue
			}
			if allowedTitles != nil && (tid == 0 || !allowedTitles[tid]) && !kidAllowedKeys[key] {
				continue
			}
			if strings.TrimSpace(title) == "" {
				continue
			}
			candidates = append(candidates, recSeed{
				mediaType: mt,
				tmdbID:    tmdbID,
				title:     strings.TrimSpace(title),
				updatedAt: updatedAt,
			})
		}
		_ = rows.Close()
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].updatedAt > candidates[j].updatedAt
	})

	seen := map[string]bool{}
	out := make([]recSeed, 0, maxRecommendationRails)
	for _, c := range candidates {
		k := fmt.Sprintf("%s:%d", c.mediaType, c.tmdbID)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
		if len(out) >= maxRecommendationRails {
			break
		}
	}
	return out, completedKeys
}

func (s *Server) fallbackLibrarySeeds(
	ctx context.Context,
	scope string,
	allowedTitles map[int64]bool,
	kidAllowedKeys map[string]bool,
	hidden map[string]bool,
) []recSeed {
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT t.id, lower(trim(t.media_type)), t.tmdb_id, t.title, t.updated_at
		FROM titles t
		WHERE t.tmdb_id IS NOT NULL AND t.tmdb_id > 0
		  AND (
		    (lower(trim(t.media_type)) = 'tv' AND EXISTS(SELECT 1 FROM episodes e WHERE e.title_id = t.id AND e.status = 'available'))
		    OR
		    (lower(trim(t.media_type)) = 'movie' AND EXISTS(SELECT 1 FROM slots sl WHERE sl.title_id = t.id AND sl.status = 'available'))
		  )
		ORDER BY t.updated_at DESC, t.id DESC LIMIT 24`,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	out := make([]recSeed, 0, maxFallbackLibraryRails)
	seen := map[string]bool{}
	for rows.Next() {
		var tid, tmdbID int64
		var mt, title, updatedAt string
		if rows.Scan(&tid, &mt, &tmdbID, &title, &updatedAt) != nil {
			continue
		}
		if (mt != "movie" && mt != "tv") || !matchesMediaScope(scope, mt) {
			continue
		}
		if allowedTitles != nil && !allowedTitles[tid] {
			continue
		}
		key := fmt.Sprintf("%s:%d", mt, tmdbID)
		if hidden[key] || seen[key] {
			continue
		}
		if kidAllowedKeys != nil && !kidAllowedKeys[key] {
			continue
		}
		seen[key] = true
		out = append(out, recSeed{
			mediaType:  mt,
			tmdbID:     tmdbID,
			title:      strings.TrimSpace(title),
			updatedAt:  updatedAt,
			isFallback: true,
		})
		if len(out) >= maxFallbackLibraryRails {
			break
		}
	}
	return out
}

func contentRatingRank(raw string) int {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "G", "TV-Y", "TV-G":
		return 1
	case "PG", "TV-Y7", "TV-Y7-FV", "TV-PG":
		return 2
	case "PG-13", "TV-14", "12", "12A":
		return 3
	case "R", "TV-MA", "NC-17", "15", "18":
		return 4
	default:
		return 0
	}
}

func (s *Server) cachedRatingExceedsKidMax(ctx context.Context, mediaType string, tmdbID int64, maxRating string) bool {
	maxRank := contentRatingRank(maxRating)
	if maxRank <= 0 || s.db == nil || s.db.Cache == nil {
		return false
	}
	var payload string
	err := s.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json FROM tmdb_cache WHERE cache_key IN (?, ?, ?) LIMIT 1",
		fmt.Sprintf("%s:%d", mediaType, tmdbID),
		fmt.Sprintf("detail:%s:%d", mediaType, tmdbID),
		fmt.Sprintf("tmdb:%s:%d", mediaType, tmdbID),
	).Scan(&payload)
	if err != nil || payload == "" {
		return false
	}
	var parsed struct {
		Certification string `json:"certification"`
		ContentRating string `json:"content_rating"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil {
		return false
	}
	cert := strings.TrimSpace(parsed.Certification)
	if cert == "" {
		cert = strings.TrimSpace(parsed.ContentRating)
	}
	rank := contentRatingRank(cert)
	return rank > 0 && rank > maxRank
}

func sanitizeWatchlistPoster(raw string) (posterPath, posterURL string) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", ""
	}
	if len(clean) <= 256 && !strings.Contains(clean, "..") && watchlistPosterPathRe.MatchString(clean) {
		return clean, "https://image.tmdb.org/t/p/w342" + clean
	}
	if safe := metadata.SafePosterURL(clean); safe != "" {
		if idx := strings.LastIndex(safe, "/"); idx >= 0 && watchlistPosterPathRe.MatchString(safe[idx:]) {
			return safe[idx:], safe
		}
		return safe, safe
	}
	return "", ""
}

func (s *Server) decorateWatchlistItems(ctx context.Context, user *auth.User, items []WatchlistItem, markNotified bool) []WatchlistItem {
	if len(items) == 0 {
		return items
	}
	hits := make([]metadata.MovieSearchHit, len(items))
	for i, it := range items {
		hits[i] = metadata.MovieSearchHit{
			TMDBID:    it.TMDBID,
			MediaType: it.MediaType,
			Title:     it.Title,
			Year:      it.Year,
		}
	}
	s.decorateHitsWithLibraryStatus(ctx, user, hits)
	openReq := s.openRequestStatusByKey(ctx)

	var toMarkIDs []int64
	for i := range items {
		_, items[i].PosterURL = sanitizeWatchlistPoster(items[i].PosterPath)
		items[i].TitleID = hits[i].TitleID
		items[i].Playable = hits[i].Playable
		key := fmt.Sprintf("%s:%d", items[i].MediaType, items[i].TMDBID)
		if st := openReq[key]; st != "" {
			items[i].RequestStatus = st
		} else if hits[i].RequestStatus != "" {
			items[i].RequestStatus = hits[i].RequestStatus
		}
		if items[i].NewlyPlayable {
			toMarkIDs = append(toMarkIDs, items[i].ID)
		}
	}

	if markNotified && len(toMarkIDs) > 0 && user != nil && user.ID > 0 {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			for _, id := range toMarkIDs {
				_, err := tx.ExecContext(ctx,
					"UPDATE user_watchlist SET notified_at = ? WHERE id = ? AND user_id = ? AND notified_at = ''",
					now, id, user.ID,
				)
				if err != nil {
					return err
				}
			}
			return nil
		})
	}
	return items
}

func (s *Server) handleListWatchlist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.ID <= 0 {
		writeJSON(w, http.StatusOK, []WatchlistItem{})
		return
	}

	var kidAllowed map[string]bool
	if user.Role == "kid" {
		kidAllowed = s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if len(kidAllowed) == 0 {
			writeJSON(w, http.StatusOK, []WatchlistItem{})
			return
		}
	}

	rows, err := s.db.ReadMain().QueryContext(r.Context(), `
		SELECT id, media_type, tmdb_id, title, year, poster_path, auto_request, notified_at, created_at
		FROM user_watchlist
		WHERE user_id = ?
		ORDER BY id DESC LIMIT ?`,
		user.ID, maxWatchlistItemsPerUser,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load watchlist")
		return
	}
	type rawRow struct {
		item       WatchlistItem
		notifiedAt string
	}
	raw := []rawRow{}
	for rows.Next() {
		var rr rawRow
		var autoReq int
		if err := rows.Scan(
			&rr.item.ID, &rr.item.MediaType, &rr.item.TMDBID, &rr.item.Title, &rr.item.Year,
			&rr.item.PosterPath, &autoReq, &rr.notifiedAt, &rr.item.CreatedAt,
		); err != nil {
			_ = rows.Close()
			writeError(w, http.StatusInternalServerError, "failed to load watchlist")
			return
		}
		if kidAllowed != nil && !kidAllowed[fmt.Sprintf("%s:%d", rr.item.MediaType, rr.item.TMDBID)] {
			continue
		}
		rr.item.AutoRequest = autoReq != 0
		raw = append(raw, rr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		writeError(w, http.StatusInternalServerError, "failed to load watchlist")
		return
	}
	_ = rows.Close()

	items := make([]WatchlistItem, len(raw))
	for i := range raw {
		items[i] = raw[i].item
	}
	// First compute live playable status, then flag newly_playable where playable && notified_at == "".
	items = s.decorateWatchlistItems(r.Context(), user, items, false)
	var newlyIDs []int64
	for i := range items {
		if items[i].Playable && raw[i].notifiedAt == "" {
			items[i].NewlyPlayable = true
			newlyIDs = append(newlyIDs, items[i].ID)
		}
	}
	ack := r.URL.Query().Get("ack")
	shouldAck := ack != "0" && !strings.EqualFold(ack, "false")
	if shouldAck && len(newlyIDs) > 0 {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_ = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
			for _, id := range newlyIDs {
				if _, err := tx.ExecContext(r.Context(),
					"UPDATE user_watchlist SET notified_at = ? WHERE id = ? AND user_id = ? AND notified_at = ''",
					now, id, user.ID,
				); err != nil {
					return err
				}
			}
			return nil
		})
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleAddWatchlist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in struct {
		MediaType   string `json:"media_type"`
		TMDBID      int64  `json:"tmdb_id"`
		Title       string `json:"title"`
		Year        int    `json:"year"`
		PosterPath  string `json:"poster_path"`
		PosterURL   string `json:"poster_url"`
		AutoRequest bool   `json:"auto_request"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	mt := strings.ToLower(strings.TrimSpace(in.MediaType))
	if mt == "" {
		mt = "movie"
	}
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "media_type must be movie or tv")
		return
	}
	if in.TMDBID <= 0 {
		writeError(w, http.StatusBadRequest, "tmdb_id must be positive")
		return
	}
	title := db.NormalizeTitle(in.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "title is required")
		return
	}
	if utf8.RuneCountInString(title) > 300 {
		writeError(w, http.StatusBadRequest, "title is too long")
		return
	}
	for _, ch := range title {
		if ch < 0x20 || ch == 0x7f {
			writeError(w, http.StatusBadRequest, "title must not contain control characters")
			return
		}
	}
	if in.Year < 0 || in.Year > 2100 {
		writeError(w, http.StatusBadRequest, "invalid year")
		return
	}
	if user.ID <= 0 {
		writeError(w, http.StatusForbidden, "sign in with a personal account to save a watchlist")
		return
	}
	if user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("%s:%d", mt, in.TMDBID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}

	rawPoster := strings.TrimSpace(in.PosterPath)
	if rawPoster == "" {
		rawPoster = strings.TrimSpace(in.PosterURL)
	}
	posterPath, _ := sanitizeWatchlistPoster(rawPoster)
	autoReqInt := 0
	if in.AutoRequest {
		autoReqInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var saved WatchlistItem
	var notifiedAt string
	var capReached bool
	err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var existingID int64
		existsErr := tx.QueryRowContext(r.Context(),
			"SELECT id FROM user_watchlist WHERE user_id = ? AND media_type = ? AND tmdb_id = ?",
			user.ID, mt, in.TMDBID,
		).Scan(&existingID)
		if errors.Is(existsErr, sql.ErrNoRows) {
			var count int
			if err := tx.QueryRowContext(r.Context(),
				"SELECT COUNT(*) FROM user_watchlist WHERE user_id = ?", user.ID,
			).Scan(&count); err != nil {
				return err
			}
			if count >= maxWatchlistItemsPerUser {
				capReached = true
				return nil
			}
		} else if existsErr != nil {
			return existsErr
		}

		if _, err := tx.ExecContext(r.Context(), `
			INSERT INTO user_watchlist (user_id, media_type, tmdb_id, title, year, poster_path, auto_request, notified_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, '', ?)
			ON CONFLICT(user_id, media_type, tmdb_id) DO UPDATE SET
				title = excluded.title,
				year = CASE WHEN excluded.year > 0 THEN excluded.year ELSE user_watchlist.year END,
				poster_path = CASE WHEN excluded.poster_path != '' THEN excluded.poster_path ELSE user_watchlist.poster_path END,
				auto_request = excluded.auto_request`,
			user.ID, mt, in.TMDBID, title, in.Year, posterPath, autoReqInt, now,
		); err != nil {
			return err
		}

		var ar int
		return tx.QueryRowContext(r.Context(), `
			SELECT id, media_type, tmdb_id, title, year, poster_path, auto_request, notified_at, created_at
			FROM user_watchlist WHERE user_id = ? AND media_type = ? AND tmdb_id = ?`,
			user.ID, mt, in.TMDBID,
		).Scan(&saved.ID, &saved.MediaType, &saved.TMDBID, &saved.Title, &saved.Year, &saved.PosterPath, &ar, &notifiedAt, &saved.CreatedAt)
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save watchlist item")
		return
	}
	if capReached {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("watchlist limit reached (%d items)", maxWatchlistItemsPerUser))
		return
	}
	saved.AutoRequest = in.AutoRequest

	decorated := s.decorateWatchlistItems(r.Context(), user, []WatchlistItem{saved}, false)
	item := decorated[0]
	if item.Playable && notifiedAt == "" {
		// Already playable at the time of bookmarking: stamp notified_at so it does not falsely alert later.
		_ = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
			_, uerr := tx.ExecContext(r.Context(),
				"UPDATE user_watchlist SET notified_at = ? WHERE id = ? AND user_id = ?",
				now, item.ID, user.ID,
			)
			return uerr
		})
	}

	if in.AutoRequest && !item.Playable && item.TitleID == 0 && item.RequestStatus == "" && s.requests != nil {
		res, rerr := s.requests.SubmitWorkflow(r.Context(), requesterFor(user), requests.CreateInput{
			MediaType: mt,
			TMDBID:    in.TMDBID,
			Title:     title,
			Year:      in.Year,
		}, s.requestGates())
		if rerr == nil {
			created := res.Request
			item.AutoRequested = true
			item.RequestStatus = created.Status
			if s.events != nil {
				_, _ = s.events.Publish(r.Context(), "request.created", map[string]any{"title": created.Title, "by": created.RequestedBy}, "request", strconv.FormatInt(created.ID, 10))
			}
			if res.AutoApproved {
				s.forwardApprovedRequestToApps(r.Context(), &created)
				if s.events != nil {
					_, _ = s.events.Publish(r.Context(), "request.approved", map[string]any{"title": created.Title, "by": created.RequestedBy, "auto": true}, "request", strconv.FormatInt(created.ID, 10))
				}
			}
		} else {
			_, msg := requestSubmitError(rerr, user)
			item.AutoRequestNote = msg
			// Nothing asks again later, so the saved entry must not promise a request.
			item.AutoRequest = false
			_ = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
				_, uerr := tx.ExecContext(r.Context(),
					"UPDATE user_watchlist SET auto_request = 0 WHERE id = ? AND user_id = ?", item.ID, user.ID,
				)
				return uerr
			})
		}
	}

	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleRemoveWatchlist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	mt := strings.ToLower(strings.TrimSpace(r.PathValue("mediaType")))
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "mediaType must be movie or tv")
		return
	}
	tmdbID, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || tmdbID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid tmdbId")
		return
	}
	if user.ID <= 0 {
		writeError(w, http.StatusForbidden, "sign in with a personal account to modify watchlist")
		return
	}

	var removed int64
	err = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		res, derr := tx.ExecContext(r.Context(),
			"DELETE FROM user_watchlist WHERE user_id = ? AND media_type = ? AND tmdb_id = ?",
			user.ID, mt, tmdbID,
		)
		if derr != nil {
			return derr
		}
		removed, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove watchlist item")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": removed > 0})
}

func (s *Server) handleGetPersonFilmography(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	rawID := strings.TrimSpace(r.PathValue("id"))
	if rawID == "" {
		rawID = strings.TrimSpace(r.PathValue("personId"))
	}
	personID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || personID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid person id")
		return
	}
	if s.kidHasEmptyAllowlist(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":               personID,
			"name":             "",
			"department":       "",
			"credits":          []metadata.MovieSearchHit{},
			"owned_keys":       map[string]bool{},
			"in_library_count": 0,
			"playable_count":   0,
			"missing_count":    0,
		})
		return
	}

	ctx := metadata.WithLanguage(r.Context(), r.URL.Query().Get("lang"))
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res, err := s.meta.PersonFilmography(pCtx, personID)
	cancel()
	if err != nil {
		var found bool
		res, found = s.fallbackLocalPersonFilmography(r.Context(), personID)
		if !found {
			writeError(w, http.StatusBadGateway, "unable to load person filmography")
			return
		}
	}

	scope := s.currentMediaScope(r.Context())
	credits := s.filterBlacklisted(r, filterByMediaScope(scope, res.Credits))
	if credits == nil {
		credits = []metadata.MovieSearchHit{}
	}

	userOwned := s.ownedTMDBKeysForUser(r.Context(), user)
	owned := make(map[string]bool, len(credits))
	inLibraryCount := 0
	playableCount := 0
	for _, c := range credits {
		mt := "movie"
		if strings.EqualFold(c.MediaType, "tv") {
			mt = "tv"
		}
		k := fmt.Sprintf("%s:%d", mt, c.TMDBID)
		if userOwned[k] || c.TitleID > 0 {
			owned[k] = true
			inLibraryCount++
		}
		if c.Playable {
			playableCount++
		}
	}
	missingCount := len(credits) - inLibraryCount
	if missingCount < 0 {
		missingCount = 0
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":               res.ID,
		"name":             res.Name,
		"department":       res.Department,
		"biography":        res.Biography,
		"birthday":         res.Birthday,
		"place_of_birth":   res.PlaceOfBirth,
		"profile_url":      res.ProfileURL,
		"credits":          credits,
		"owned_keys":       owned,
		"in_library_count": inLibraryCount,
		"playable_count":   playableCount,
		"missing_count":    missingCount,
	})
}

// fallbackLocalPersonFilmography reconstructs a person's credits from cached title credits
// and local library titles when TMDB is unreachable offline.
func (s *Server) fallbackLocalPersonFilmography(ctx context.Context, personID int64) (metadata.PersonFilmographyResult, bool) {
	out := metadata.PersonFilmographyResult{
		ID:      personID,
		Credits: []metadata.MovieSearchHit{},
	}
	if s.db == nil || s.db.Cache == nil || s.db.Main == nil {
		return out, false
	}

	type creditRef struct {
		mediaType string
		tmdbID    int64
		role      string
	}
	var refs []creditRef
	seen := map[string]bool{}

	rows, err := s.db.Cache.QueryContext(ctx,
		"SELECT cache_key, payload_json FROM tmdb_cache WHERE kind = 'credits' ORDER BY updated_at DESC LIMIT 500",
	)
	if err != nil {
		return out, false
	}
	for rows.Next() {
		var key, raw string
		if rows.Scan(&key, &raw) != nil {
			continue
		}
		// cache_key format: "credits:<movie|tv>:<tmdb_id>:<lang>"
		parts := strings.Split(key, ":")
		if len(parts) < 3 {
			continue
		}
		mt := parts[1]
		tid, perr := strconv.ParseInt(parts[2], 10, 64)
		if perr != nil || tid <= 0 || (mt != "movie" && mt != "tv") {
			continue
		}
		var tc metadata.TitleCreditsResult
		if json.Unmarshal([]byte(raw), &tc) != nil {
			continue
		}
		matchPerson := func(p metadata.CreditPerson, defaultDept string) {
			if p.ID != personID {
				return
			}
			if out.Name == "" && p.Name != "" {
				out.Name = p.Name
				out.Department = p.Department
				if out.Department == "" {
					out.Department = defaultDept
				}
				out.ProfileURL = p.ProfileURL
			}
			rk := fmt.Sprintf("%s:%d", mt, tid)
			if !seen[rk] {
				seen[rk] = true
				refs = append(refs, creditRef{mediaType: mt, tmdbID: tid, role: p.Role})
			}
		}
		for _, d := range tc.Directors {
			matchPerson(d, "Directing")
		}
		for _, c := range tc.Cast {
			matchPerson(c, "Acting")
		}
	}
	_ = rows.Close()

	if out.Name == "" && len(refs) == 0 {
		return out, false
	}

	for _, ref := range refs {
		var title, overview, poster string
		var year int
		err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT title, year, overview, poster_url FROM titles WHERE lower(trim(media_type)) = ? AND tmdb_id = ? LIMIT 1",
			ref.mediaType, ref.tmdbID,
		).Scan(&title, &year, &overview, &poster)
		if err != nil || strings.TrimSpace(title) == "" {
			continue
		}
		out.Credits = append(out.Credits, metadata.MovieSearchHit{
			TMDBID:    ref.tmdbID,
			MediaType: ref.mediaType,
			Title:     title,
			Year:      year,
			Overview:  overview,
			PosterURL: metadata.SafePosterURL(poster),
			Reason:    ref.role,
		})
	}
	return out, true
}
