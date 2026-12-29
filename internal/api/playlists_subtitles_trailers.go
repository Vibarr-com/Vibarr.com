package api

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/subtext"
)

const (
	maxPlaylistsPerUser         = 50
	maxItemsPerPlaylist         = 500
	maxPlaylistPayloadBytes     = 64 << 10  // 64 KiB
	maxPlaylistItemPathBytes    = 4096      // longest stored media path
	maxSubtitleUploadBodyBytes  = 1 << 20   // 1 MiB raw request body cap
	maxSubtitleVTTStoredBytes   = 512 << 10 // 512 KiB normalized WebVTT cap
	maxUploadedSubtitlesPerUser = 20
	maxSubtitleCleanupPasses    = 4
	smartPlaylistDefaultLimit   = 100
	smartPlaylistMaxLimit       = 250
	recentlyAddedWindowDays     = 90
	fallbackTMDBReadKey         = "9265b0bd0cd1962f7f3225989fcd7192"
)

var (
	youtubeKeyRe       = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	subtitleLangRe     = regexp.MustCompile(`^[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})?$`)
	scriptTagStripRe   = regexp.MustCompile(`(?i)</?script\b[^>]*>`)
	subtitleOverrideRe = regexp.MustCompile(`\{\\[^{}]*\}`)
	assTimeRe          = regexp.MustCompile(`^\s*(\d{1,2}):(\d{2}):(\d{2})[.,](\d{1,3})\s*$`)
	fourKHDRTokenRe    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(2160p|4k|uhd|hdr10\+?|hdr|dovi|dv|dolby[\s._-]*vision)(?:$|[^a-z0-9])`)

	trailerTMDBAPIBase = "https://api.themoviedb.org/3"
	trailerHTTPClient  = &http.Client{
		Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

// registerPlaylistsSubtitlesTrailersRoutes registers playlist, uploaded-subtitle, and trailer routes on s.mux.
// Note: trailer routes use explicit /movie/ and /tv/ literal segments so Go's ServeMux does not conflict
// with existing /api/v1/discover/credits/{mediaType}/{tmdbId} routes, and uploaded subtitle VTT serving
// uses full-segment {id} while stripping an optional ".vtt" suffix inside handleServeUploadedSubtitleVTT.
func (s *Server) registerPlaylistsSubtitlesTrailersRoutes() {
	s.handleAuth("GET /api/v1/playlists", s.handleListPlaylists)
	s.handleAuth("POST /api/v1/playlists", s.handleCreatePlaylist)
	s.handleAuth("GET /api/v1/playlists/{id}", s.handleGetPlaylist)
	s.handleAuth("PATCH /api/v1/playlists/{id}", s.handlePatchPlaylist)
	s.handleAuth("DELETE /api/v1/playlists/{id}", s.handleDeletePlaylist)
	s.handleAuth("POST /api/v1/playlists/{id}/items", s.handleAddPlaylistItem)
	s.handleAuth("DELETE /api/v1/playlists/{id}/items/{itemId}", s.handleRemovePlaylistItem)

	s.handleAuth("POST /api/v1/player/subtitles/upload", s.handleUploadSubtitle)
	s.handleAuth("GET /api/v1/player/subtitles/uploaded", s.handleListUploadedSubtitles)
	s.handleAuth("GET /api/v1/player/subtitles/uploaded/{id}", s.handleServeUploadedSubtitleVTT)
	s.handleAuth("DELETE /api/v1/player/subtitles/uploaded/{id}", s.handleDeleteUploadedSubtitle)

	s.handleAuth("GET /api/v1/discover/movie/{tmdbId}/trailer", s.handleDiscoverTrailer)
	s.handleAuth("GET /api/v1/discover/tv/{tmdbId}/trailer", s.handleDiscoverTrailer)
}

// ── Granular Parental Blocked Genres Helper ────────────────────────────────

var canonicalGenreAliases = map[string]string{
	"action":             "action",
	"action & adventure": "action",
	"action/adventure":   "action",
	"adventure":          "adventure",
	"animation":          "animation",
	"animated":           "animation",
	"comedy":             "comedy",
	"crime":              "crime",
	"documentary":        "documentary",
	"drama":              "drama",
	"family":             "family",
	"kids":               "family",
	"fantasy":            "fantasy",
	"history":            "history",
	"horror":             "horror",
	"music":              "music",
	"mystery":            "mystery",
	"romance":            "romance",
	"sci-fi":             "scifi",
	"scifi":              "scifi",
	"science fiction":    "scifi",
	"sci-fi & fantasy":   "scifi",
	"thriller":           "thriller",
	"suspense":           "thriller",
	"war":                "war",
	"war & politics":     "war",
	"western":            "western",
}

func normalizeGenreTokens(raw string) []string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return nil
	}
	if mapped, ok := canonicalGenreAliases[clean]; ok {
		if clean == "sci-fi & fantasy" {
			return []string{"scifi", "fantasy"}
		}
		if clean == "action & adventure" || clean == "action/adventure" {
			return []string{"action", "adventure"}
		}
		return []string{mapped}
	}
	parts := strings.FieldsFunc(clean, func(r rune) bool {
		return r == '&' || r == '/' || r == ','
	})
	var out []string
	seen := map[string]bool{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if mapped, ok := canonicalGenreAliases[p]; ok {
			p = mapped
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{clean}
	}
	return out
}

func extractBlockedGenresFromJSON(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "{}" {
		return nil
	}
	var payload struct {
		BlockedGenres []string `json:"blocked_genres"`
	}
	if json.Unmarshal([]byte(s), &payload) != nil || len(payload.BlockedGenres) == 0 {
		return nil
	}
	var out []string
	for _, g := range payload.BlockedGenres {
		if trimmed := db.SanitizeText(strings.TrimSpace(g), 40); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// parseUserBlockedGenres extracts parental blocked_genres configured in user.PrefsJSON or user.CurfewJSON.
// Owner accounts never have genres blocked.
func parseUserBlockedGenres(user *auth.User) []string {
	if user == nil || user.Role == "owner" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	addAll := func(list []string) {
		for _, g := range list {
			for _, tok := range normalizeGenreTokens(g) {
				if tok != "" && !seen[tok] {
					seen[tok] = true
					out = append(out, tok)
				}
			}
		}
	}
	addAll(extractBlockedGenresFromJSON(user.PrefsJSON))
	addAll(extractBlockedGenresFromJSON(user.CurfewJSON))
	return out
}

// checkUserBlockedGenres reports whether any genre in titleGenres matches a parental blocked_genres
// entry on user.PrefsJSON or user.CurfewJSON, returning (true, matchedGenre) when blocked.
func checkUserBlockedGenres(user *auth.User, titleGenres []string) (blocked bool, matchedGenre string) {
	blockedTokens := parseUserBlockedGenres(user)
	if len(blockedTokens) == 0 || len(titleGenres) == 0 {
		return false, ""
	}
	blockedSet := make(map[string]bool, len(blockedTokens))
	for _, bt := range blockedTokens {
		blockedSet[bt] = true
	}
	for _, tg := range titleGenres {
		for _, tok := range normalizeGenreTokens(tg) {
			if blockedSet[tok] {
				display := strings.TrimSpace(tg)
				if display == "" {
					display = tok
				}
				return true, display
			}
		}
	}
	return false, ""
}

// checkTitleBlockedGenres refreshes user prefs/curfew from main.db when available, resolves cached TMDB
// genres for (mediaType, tmdbID) if titleGenres is empty, and evaluates checkUserBlockedGenres.
// To check several titles in one request, share a genreGate instead.
func (s *Server) checkTitleBlockedGenres(ctx context.Context, user *auth.User, mediaType string, tmdbID int64, titleGenres []string) (blocked bool, matchedGenre string, resolvedGenres []string) {
	return s.newGenreGate(ctx, user).check(ctx, mediaType, tmdbID, titleGenres)
}

// genreGate answers blocked-genre questions for one request. It reads the profile's blocked genres
// once and the cached title genres at most once, and only when an answer depends on them.
type genreGate struct {
	s      *Server
	user   *auth.User
	loaded bool
	genres map[string]map[string]bool
}

func (s *Server) newGenreGate(ctx context.Context, user *auth.User) *genreGate {
	g := &genreGate{s: s}
	if user == nil || user.Role == "owner" {
		return g
	}
	uCopy := *user
	if s != nil && s.db != nil && s.db.Main != nil && uCopy.ID > 0 {
		var dbCurfew, dbPrefs string
		if err := s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT curfew_json, prefs_json FROM users WHERE id = ?",
			uCopy.ID,
		).Scan(&dbCurfew, &dbPrefs); err == nil {
			uCopy.CurfewJSON = dbCurfew
			uCopy.PrefsJSON = dbPrefs
		}
	}
	if len(parseUserBlockedGenres(&uCopy)) > 0 {
		g.user = &uCopy
	}
	return g
}

func (g *genreGate) cachedGenres(ctx context.Context) map[string]map[string]bool {
	if !g.loaded {
		g.genres = g.s.loadAllCachedTMDBGenreTokens(ctx)
		g.loaded = true
	}
	return g.genres
}

func (g *genreGate) check(ctx context.Context, mediaType string, tmdbID int64, titleGenres []string) (blocked bool, matchedGenre string, resolvedGenres []string) {
	resolvedGenres = append([]string(nil), titleGenres...)
	if g.user == nil {
		return false, "", resolvedGenres
	}
	if len(resolvedGenres) == 0 && tmdbID > 0 {
		resolvedGenres = cachedTitleGenreNames(g.cachedGenres(ctx), mediaType, tmdbID)
	}
	blocked, matchedGenre = checkUserBlockedGenres(g.user, resolvedGenres)
	return blocked, matchedGenre, resolvedGenres
}

var tmdbGenreIDToName = map[int]string{
	28:    "Action",
	12:    "Adventure",
	16:    "Animation",
	35:    "Comedy",
	80:    "Crime",
	99:    "Documentary",
	18:    "Drama",
	10751: "Family",
	14:    "Fantasy",
	36:    "History",
	27:    "Horror",
	10402: "Music",
	9648:  "Mystery",
	10749: "Romance",
	878:   "Science Fiction",
	53:    "Thriller",
	10752: "War",
	37:    "Western",
	10759: "Action & Adventure",
	10762: "Kids",
	10765: "Sci-Fi & Fantasy",
	10768: "War & Politics",
}

func cachedTitleGenreNames(allByKey map[string]map[string]bool, mediaType string, tmdbID int64) []string {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	tokens := allByKey[fmt.Sprintf("%s:%d", mt, tmdbID)]
	if len(tokens) == 0 {
		return nil
	}
	names := make([]string, 0, len(tokens))
	for tok := range tokens {
		names = append(names, strings.ToUpper(tok[:1])+tok[1:])
	}
	sort.Strings(names)
	return names
}

func (s *Server) loadAllCachedTMDBGenreTokens(ctx context.Context) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	if s == nil || s.db == nil || s.db.Cache == nil {
		return out
	}
	rows, err := s.db.Cache.QueryContext(ctx,
		"SELECT cache_key, payload_json FROM tmdb_cache WHERE kind IN ('showcase', 'search', 'tv_detail') ORDER BY updated_at DESC LIMIT 400",
	)
	if err != nil {
		return out
	}
	defer rows.Close()

	addKeyGenre := func(k, raw string) {
		m := out[k]
		if m == nil {
			m = map[string]bool{}
			out[k] = m
		}
		for _, tok := range normalizeGenreTokens(raw) {
			if tok != "" {
				m[tok] = true
			}
		}
	}

	for rows.Next() {
		var cacheKey, raw string
		if rows.Scan(&cacheKey, &raw) != nil {
			continue
		}
		// Showcase cache payloads store genres as []string; TMDB raw payloads store []{id,name} or genre_ids.
		var generic map[string]any
		if json.Unmarshal([]byte(raw), &generic) != nil {
			continue
		}
		tid := int64(0)
		if v, ok := generic["tmdb_id"].(float64); ok && v > 0 {
			tid = int64(v)
		} else if v, ok := generic["id"].(float64); ok && v > 0 {
			tid = int64(v)
		}
		if tid <= 0 {
			continue
		}
		mt := "movie"
		if sMT, ok := generic["media_type"].(string); ok && strings.EqualFold(strings.TrimSpace(sMT), "tv") {
			mt = "tv"
		} else if strings.Contains(cacheKey, ":tv:") || strings.HasPrefix(cacheKey, "tv") {
			mt = "tv"
		}
		k := fmt.Sprintf("%s:%d", mt, tid)
		if gids, ok := generic["genre_ids"].([]any); ok {
			for _, elem := range gids {
				if num, ok := elem.(float64); ok {
					if name := tmdbGenreIDToName[int(num)]; name != "" {
						addKeyGenre(k, name)
					}
				}
			}
		}
		if glist, ok := generic["genres"].([]any); ok {
			for _, elem := range glist {
				switch gv := elem.(type) {
				case string:
					addKeyGenre(k, gv)
				case map[string]any:
					if nm, ok := gv["name"].(string); ok && nm != "" {
						addKeyGenre(k, nm)
					} else if num, ok := gv["id"].(float64); ok {
						if name := tmdbGenreIDToName[int(num)]; name != "" {
							addKeyGenre(k, name)
						}
					}
				}
			}
		}
	}
	return out
}

// ── Custom Cross-Show User Playlists & No-Code Smart Collection Presets ────

// SmartPlaylistFilter defines no-code smart collection criteria stored in user_playlists.smart_filter_json.
type SmartPlaylistFilter struct {
	Preset        string `json:"preset,omitempty"`
	MediaType     string `json:"media_type,omitempty"`
	Unwatched     bool   `json:"unwatched,omitempty"`
	Under100Min   bool   `json:"under_100_min,omitempty"`
	MaxMinutes    int    `json:"max_minutes,omitempty"`
	FourKHDR      bool   `json:"4k_hdr,omitempty"`
	Decade        int    `json:"decade,omitempty"`
	Genre         string `json:"genre,omitempty"`
	RecentlyAdded bool   `json:"recently_added,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

func (f SmartPlaylistFilter) isEmpty() bool {
	return f.Preset == "" &&
		(f.MediaType == "" || f.MediaType == "any") &&
		!f.Unwatched &&
		!f.Under100Min &&
		f.MaxMinutes <= 0 &&
		!f.FourKHDR &&
		f.Decade <= 0 &&
		f.Genre == "" &&
		!f.RecentlyAdded
}

func normalizeSmartFilter(in SmartPlaylistFilter) (SmartPlaylistFilter, error) {
	out := in
	out.Preset = db.SanitizeText(strings.ToLower(strings.TrimSpace(out.Preset)), 60)

	// Apply built-in preset defaults if caller passed only preset key.
	switch out.Preset {
	case "unwatched_under_100m":
		out.Unwatched = true
		out.Under100Min = true
	case "90s_classics":
		if out.Decade == 0 {
			out.Decade = 1990
		}
	case "4k_showcase":
		out.FourKHDR = true
	case "recently_added_movies":
		if out.MediaType == "" {
			out.MediaType = "movie"
		}
		out.RecentlyAdded = true
	}

	mt := strings.ToLower(strings.TrimSpace(out.MediaType))
	switch mt {
	case "", "any":
		out.MediaType = ""
	case "movie", "tv":
		out.MediaType = mt
	default:
		return SmartPlaylistFilter{}, errors.New("smart filter media_type must be any, movie, or tv")
	}

	if out.MaxMinutes < 0 || out.MaxMinutes > 1440 {
		return SmartPlaylistFilter{}, errors.New("smart filter max_minutes must be between 0 and 1440")
	}

	if out.Decade != 0 {
		if out.Decade >= 20 && out.Decade <= 90 && out.Decade%10 == 0 {
			out.Decade += 1900
		}
		if out.Decade < 1900 || out.Decade > 2090 || out.Decade%10 != 0 {
			return SmartPlaylistFilter{}, errors.New("smart filter decade must be a valid decade such as 1990 or 2020")
		}
	}

	if g := strings.TrimSpace(out.Genre); g != "" {
		toks := normalizeGenreTokens(g)
		if len(toks) > 0 {
			out.Genre = db.SanitizeText(toks[0], 40)
		} else {
			out.Genre = ""
		}
	}

	if out.Limit < 0 {
		out.Limit = 0
	} else if out.Limit > smartPlaylistMaxLimit {
		out.Limit = smartPlaylistMaxLimit
	}
	return out, nil
}

func parseIncomingSmartFilter(obj *SmartPlaylistFilter, rawJSON *string) (string, *SmartPlaylistFilter, error) {
	if obj != nil {
		norm, err := normalizeSmartFilter(*obj)
		if err != nil {
			return "", nil, err
		}
		if norm.isEmpty() {
			return "", nil, nil
		}
		b, err := json.Marshal(norm)
		if err != nil {
			return "", nil, errors.New("invalid smart_filter")
		}
		return string(b), &norm, nil
	}
	if rawJSON != nil {
		trimmed := strings.TrimSpace(*rawJSON)
		if trimmed == "" || trimmed == "{}" {
			return "", nil, nil
		}
		if len(trimmed) > 2048 {
			return "", nil, errors.New("smart_filter_json exceeds maximum length")
		}
		// Tolerate decade passed as string (e.g. "1990s" or "90s") as well as integer 1990.
		var rawMap map[string]any
		if err := json.Unmarshal([]byte(trimmed), &rawMap); err != nil {
			return "", nil, errors.New("smart_filter_json must be a valid JSON object")
		}
		if decStr, ok := rawMap["decade"].(string); ok {
			cleanDec := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(decStr)), "s")
			if cleanDec != "" {
				v, err := strconv.Atoi(cleanDec)
				if err != nil {
					return "", nil, errors.New("invalid decade in smart_filter_json")
				}
				rawMap["decade"] = v
			} else {
				delete(rawMap, "decade")
			}
			rewritten, _ := json.Marshal(rawMap)
			trimmed = string(rewritten)
		}
		var parsed SmartPlaylistFilter
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return "", nil, errors.New("invalid smart_filter_json fields")
		}
		norm, err := normalizeSmartFilter(parsed)
		if err != nil {
			return "", nil, err
		}
		if norm.isEmpty() {
			return "", nil, nil
		}
		b, err := json.Marshal(norm)
		if err != nil {
			return "", nil, errors.New("invalid smart_filter_json")
		}
		return string(b), &norm, nil
	}
	return "", nil, nil
}

func decodeStoredSmartFilter(raw string) *SmartPlaylistFilter {
	s := strings.TrimSpace(raw)
	if s == "" || s == "{}" {
		return nil
	}
	var f SmartPlaylistFilter
	if json.Unmarshal([]byte(s), &f) != nil {
		return nil
	}
	norm, err := normalizeSmartFilter(f)
	if err != nil || norm.isEmpty() {
		return nil
	}
	return &norm
}

// PlaylistResolvedItem represents one playable movie or episode inside a manual or smart playlist.
type PlaylistResolvedItem struct {
	ID            int64  `json:"id,omitempty"`
	Position      int    `json:"position"`
	MediaType     string `json:"media_type"`
	TitleID       int64  `json:"title_id,omitempty"`
	EpisodeID     int64  `json:"episode_id,omitempty"`
	RelPath       string `json:"rel_path"`
	RootID        string `json:"root_id"`
	Title         string `json:"title"`
	EpisodeTitle  string `json:"episode_title,omitempty"`
	SeasonNumber  int    `json:"season_number,omitempty"`
	EpisodeNumber int    `json:"episode_number,omitempty"`
	Year          int    `json:"year,omitempty"`
	PosterURL     string `json:"poster_url,omitempty"`
	Overview      string `json:"overview,omitempty"`
	DurationSec   int64  `json:"duration_sec,omitempty"`
	Quality       string `json:"quality,omitempty"`
	Completed     bool   `json:"completed"`
	AddedAt       string `json:"added_at,omitempty"`
}

// UserPlaylistSummary describes a playlist in GET /api/v1/playlists.
type UserPlaylistSummary struct {
	ID              int64                `json:"id"`
	UserID          int64                `json:"user_id"`
	Name            string               `json:"name"`
	Description     string               `json:"description"`
	IsSmart         bool                 `json:"is_smart"`
	SmartFilter     *SmartPlaylistFilter `json:"smart_filter,omitempty"`
	SmartFilterJSON string               `json:"smart_filter_json,omitempty"`
	ItemCount       int                  `json:"item_count"`
	CreatedAt       string               `json:"created_at"`
	UpdatedAt       string               `json:"updated_at"`
}

// UserPlaylistDetail describes a playlist with its resolved ordered items.
type UserPlaylistDetail struct {
	UserPlaylistSummary
	Items []PlaylistResolvedItem `json:"items"`
}

type playlistCatalogEntry struct {
	playableShuffleItem
	quality   string
	is4KHDR   bool
	addedAt   string
	addedTime time.Time
	genres    map[string]bool
}

var extraGenreKeywords = map[string][]string{
	"horror":      {"horror", "terrifying", "haunted", "slasher", "zombie", "demonic", "nightmare", "ghost", "vampire", "supernatural horror"},
	"thriller":    {"thriller", "suspense", "stalker", "psychological", "hostage", "conspiracy"},
	"crime":       {"crime", "detective", "murder", "heist", "cartel", "mafia", "gangster", "homicide", "police"},
	"animation":   {"animated", "animation", "anime", "cartoon"},
	"documentary": {"documentary", "docuseries", "true story"},
	"romance":     {"romance", "romantic", "love story"},
	"mystery":     {"mystery", "whodunit", "clue", "enigma"},
	"fantasy":     {"fantasy", "wizard", "dragon", "kingdom", "magical"},
}

func isFourKHDRText(blobs ...string) bool {
	for _, b := range blobs {
		if b != "" && fourKHDRTokenRe.MatchString(b) {
			return true
		}
	}
	return false
}

func parseFlexibleTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC()
		}
	}
	return time.Time{}
}

func (s *Server) loadPlaylistCatalog(r *http.Request, user *auth.User, gate *genreGate) []playlistCatalogEntry {
	ctx := r.Context()
	base := s.loadPlayableShuffleItems(r, user)
	if len(base) == 0 {
		return nil
	}

	blockedList := parseUserBlockedGenres(gate.user)
	blockedSet := make(map[string]bool, len(blockedList))
	for _, b := range blockedList {
		blockedSet[b] = true
	}

	type fileDBMeta struct {
		quality string
		addedAt string
	}
	slotByPath := map[string]fileDBMeta{}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT file_path, measured_quality, COALESCE(NULLIF(updated_at, ''), created_at) FROM slots WHERE file_path != ''",
	); err == nil {
		for rows.Next() {
			var fp, mq, ts string
			if rows.Scan(&fp, &mq, &ts) == nil {
				slotByPath[strings.ToLower(normalizeRelPath(fp))] = fileDBMeta{quality: mq, addedAt: ts}
			}
		}
		_ = rows.Close()
	}

	epByID := map[int64]fileDBMeta{}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, measured_quality, COALESCE(NULLIF(updated_at, ''), created_at) FROM episodes",
	); err == nil {
		for rows.Next() {
			var id int64
			var mq, ts string
			if rows.Scan(&id, &mq, &ts) == nil {
				epByID[id] = fileDBMeta{quality: mq, addedAt: ts}
			}
		}
		_ = rows.Close()
	}

	titleCreated := map[int64]string{}
	if rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT id, created_at FROM titles"); err == nil {
		for rows.Next() {
			var id int64
			var ts string
			if rows.Scan(&id, &ts) == nil {
				titleCreated[id] = ts
			}
		}
		_ = rows.Close()
	}

	cachedGenres := gate.cachedGenres(ctx)

	out := make([]playlistCatalogEntry, 0, len(base))
	for _, it := range base {
		genres := map[string]bool{}
		for m, ok := range it.moods {
			if ok {
				genres[m] = true
			}
		}
		if it.tmdbID > 0 {
			for g := range cachedGenres[fmt.Sprintf("%s:%d", it.mediaType, it.tmdbID)] {
				genres[g] = true
			}
		}
		blob := strings.ToLower(it.title + " " + it.overview + " " + it.episodeTitle)
		for g, words := range extraGenreKeywords {
			for _, w := range words {
				if containsKeyword(blob, w) {
					genres[g] = true
					break
				}
			}
		}

		if len(blockedSet) > 0 {
			isBlocked := false
			for g := range genres {
				if blockedSet[g] {
					isBlocked = true
					break
				}
			}
			if isBlocked {
				continue
			}
		}

		var meta fileDBMeta
		if it.episodeID > 0 {
			meta = epByID[it.episodeID]
		}
		if meta.addedAt == "" && meta.quality == "" {
			meta = slotByPath[strings.ToLower(normalizeRelPath(it.relPath))]
		}
		if meta.addedAt == "" && it.titleID > 0 {
			meta.addedAt = titleCreated[it.titleID]
		}
		addedTime := parseFlexibleTimestamp(meta.addedAt)

		is4K := isFourKHDRText(meta.quality, it.relPath)
		out = append(out, playlistCatalogEntry{
			playableShuffleItem: it,
			quality:             meta.quality,
			is4KHDR:             is4K,
			addedAt:             meta.addedAt,
			addedTime:           addedTime,
			genres:              genres,
		})
	}
	return out
}

func evaluateSmartFilter(catalog []playlistCatalogEntry, f SmartPlaylistFilter, now time.Time) []PlaylistResolvedItem {
	if len(catalog) == 0 {
		return []PlaylistResolvedItem{}
	}
	cutoffRecent := now.UTC().Add(-recentlyAddedWindowDays * 24 * time.Hour)
	maxSec := int64(0)
	if f.Under100Min {
		maxSec = 100 * 60
	}
	if f.MaxMinutes > 0 {
		customSec := int64(f.MaxMinutes) * 60
		if maxSec == 0 || customSec < maxSec {
			maxSec = customSec
		}
	}

	matched := make([]playlistCatalogEntry, 0, len(catalog))
	for _, entry := range catalog {
		if f.MediaType != "" && f.MediaType != "any" && entry.mediaType != f.MediaType {
			continue
		}
		if f.Unwatched && entry.completed {
			continue
		}
		if maxSec > 0 && (entry.durationSec <= 0 || entry.durationSec > maxSec) {
			continue
		}
		if f.FourKHDR && !entry.is4KHDR {
			continue
		}
		if f.Decade > 0 && (entry.year < f.Decade || entry.year > f.Decade+9) {
			continue
		}
		if f.Genre != "" && !entry.genres[f.Genre] {
			continue
		}
		if f.RecentlyAdded && !entry.addedTime.IsZero() && entry.addedTime.Before(cutoffRecent) {
			continue
		}
		matched = append(matched, entry)
	}

	if f.RecentlyAdded {
		sort.SliceStable(matched, func(i, j int) bool {
			if !matched[i].addedTime.Equal(matched[j].addedTime) {
				return matched[i].addedTime.After(matched[j].addedTime)
			}
			return matched[i].titleID > matched[j].titleID
		})
	} else {
		sort.SliceStable(matched, func(i, j int) bool {
			if matched[i].title != matched[j].title {
				return matched[i].title < matched[j].title
			}
			if matched[i].seasonNumber != matched[j].seasonNumber {
				return matched[i].seasonNumber < matched[j].seasonNumber
			}
			return matched[i].episodeNumber < matched[j].episodeNumber
		})
	}

	limit := f.Limit
	if limit <= 0 {
		limit = smartPlaylistDefaultLimit
	}
	if len(matched) > limit {
		matched = matched[:limit]
	}

	items := make([]PlaylistResolvedItem, len(matched))
	for i, m := range matched {
		items[i] = PlaylistResolvedItem{
			Position:      i,
			MediaType:     m.mediaType,
			TitleID:       m.titleID,
			EpisodeID:     m.episodeID,
			RelPath:       m.relPath,
			RootID:        m.rootID,
			Title:         m.title,
			EpisodeTitle:  m.episodeTitle,
			SeasonNumber:  m.seasonNumber,
			EpisodeNumber: m.episodeNumber,
			Year:          m.year,
			PosterURL:     m.posterURL,
			Overview:      m.overview,
			DurationSec:   m.durationSec,
			Quality:       m.quality,
			Completed:     m.completed,
			AddedAt:       m.addedAt,
		}
	}
	return items
}

func (s *Server) resolveManualPlaylistItems(ctx context.Context, user *auth.User, playlistID int64, catalog []playlistCatalogEntry, gate *genreGate) ([]PlaylistResolvedItem, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT id, position, media_type, title_id, episode_id, rel_path, root_id, added_at
		 FROM user_playlist_items
		 WHERE playlist_id = ?
		 ORDER BY position ASC, id ASC`,
		playlistID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawRow struct {
		id        int64
		position  int
		mediaType string
		titleID   int64
		episodeID int64
		relPath   string
		rootID    string
		addedAt   string
	}
	var rawRows []rawRow
	for rows.Next() {
		var rr rawRow
		if err := rows.Scan(&rr.id, &rr.position, &rr.mediaType, &rr.titleID, &rr.episodeID, &rr.relPath, &rr.rootID, &rr.addedAt); err != nil {
			return nil, err
		}
		rawRows = append(rawRows, rr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	byPath := make(map[string]playlistCatalogEntry, len(catalog))
	byEpisode := make(map[int64]playlistCatalogEntry)
	byTitleMovie := make(map[int64]playlistCatalogEntry)
	for _, c := range catalog {
		k := strings.ToLower(strings.TrimSpace(c.rootID) + "|" + normalizeRelPath(c.relPath))
		byPath[k] = c
		// Also index under empty root key so main-root items match whether root_id was stored empty or concrete.
		byPath["|"+strings.ToLower(normalizeRelPath(c.relPath))] = c
		if c.episodeID > 0 {
			byEpisode[c.episodeID] = c
		}
		if c.mediaType == "movie" && c.titleID > 0 {
			if _, exists := byTitleMovie[c.titleID]; !exists {
				byTitleMovie[c.titleID] = c
			}
		}
	}

	allowedTitles := s.visibleTitleIDs(ctx, user)
	items := make([]PlaylistResolvedItem, 0, len(rawRows))
	for _, rr := range rawRows {
		cleanRel := normalizeRelPath(rr.relPath)
		var matched *playlistCatalogEntry
		if cleanRel != "" {
			if hit, ok := byPath[strings.ToLower(strings.TrimSpace(rr.rootID)+"|"+cleanRel)]; ok {
				hCopy := hit
				matched = &hCopy
			} else if hit, ok := byPath["|"+strings.ToLower(cleanRel)]; ok {
				hCopy := hit
				matched = &hCopy
			}
		}
		if matched == nil && rr.episodeID > 0 {
			if hit, ok := byEpisode[rr.episodeID]; ok {
				hCopy := hit
				matched = &hCopy
			}
		}
		if matched == nil && rr.titleID > 0 && rr.mediaType != "tv" {
			if hit, ok := byTitleMovie[rr.titleID]; ok {
				hCopy := hit
				matched = &hCopy
			}
		}

		if matched != nil {
			if allowedTitles != nil && (matched.titleID <= 0 || !allowedTitles[matched.titleID]) {
				continue
			}
			items = append(items, PlaylistResolvedItem{
				ID:            rr.id,
				Position:      len(items),
				MediaType:     matched.mediaType,
				TitleID:       matched.titleID,
				EpisodeID:     matched.episodeID,
				RelPath:       matched.relPath,
				RootID:        matched.rootID,
				Title:         matched.title,
				EpisodeTitle:  matched.episodeTitle,
				SeasonNumber:  matched.seasonNumber,
				EpisodeNumber: matched.episodeNumber,
				Year:          matched.year,
				PosterURL:     matched.posterURL,
				Overview:      matched.overview,
				DurationSec:   matched.durationSec,
				Quality:       matched.quality,
				Completed:     matched.completed,
				AddedAt:       rr.addedAt,
			})
			continue
		}

		// Fallback when library files are not currently mounted or title metadata exists in main.db.
		effTitleID := rr.titleID
		var titleName, posterURL, overview, mediaTypeDB string
		var year, seasonNum, epNum int
		var epTitle, dbPath, dbRoot string
		var tmdbID int64

		if rr.episodeID > 0 {
			_ = s.db.ReadMain().QueryRowContext(ctx,
				`SELECT e.title_id, e.season_number, e.episode_number, e.name, e.file_path, COALESCE(e.root_id, ''),
				        t.title, t.year, t.poster_url, COALESCE(NULLIF(e.overview, ''), t.overview), COALESCE(t.tmdb_id, 0)
				 FROM episodes e
				 INNER JOIN titles t ON t.id = e.title_id
				 WHERE e.id = ?`,
				rr.episodeID,
			).Scan(&effTitleID, &seasonNum, &epNum, &epTitle, &dbPath, &dbRoot, &titleName, &year, &posterURL, &overview, &tmdbID)
			mediaTypeDB = "tv"
		} else if effTitleID > 0 {
			_ = s.db.ReadMain().QueryRowContext(ctx,
				`SELECT lower(trim(media_type)), title, year, poster_url, overview, COALESCE(tmdb_id, 0)
				 FROM titles WHERE id = ?`,
				effTitleID,
			).Scan(&mediaTypeDB, &titleName, &year, &posterURL, &overview, &tmdbID)
			if mediaTypeDB != "tv" {
				_ = s.db.ReadMain().QueryRowContext(ctx,
					`SELECT file_path, COALESCE(root_id, '') FROM slots
					 WHERE title_id = ? AND file_path != ''
					 ORDER BY (file_path = ?) DESC, id ASC LIMIT 1`,
					effTitleID, cleanRel,
				).Scan(&dbPath, &dbRoot)
			}
		}

		if allowedTitles != nil {
			if effTitleID <= 0 || !allowedTitles[effTitleID] {
				continue
			}
		}
		// The stored path goes stale when the file is replaced or converted; the library knows the current one.
		rootID := rr.rootID
		if current := normalizeRelPath(dbPath); current != "" && current != cleanRel {
			cleanRel, rootID = current, dbRoot
		}
		if user.Role == "kid" && cleanRel != "" && !s.kidCanAccessFileIn(ctx, user, library.RootID(rootID), cleanRel) && (effTitleID <= 0 || allowedTitles == nil || !allowedTitles[effTitleID]) {
			continue
		}
		if mt := strings.TrimSpace(mediaTypeDB); mt == "" {
			mediaTypeDB = rr.mediaType
		}
		if blocked, _, _ := gate.check(ctx, mediaTypeDB, tmdbID, nil); blocked {
			continue
		}
		if titleName == "" && cleanRel != "" {
			base := filepath.Base(cleanRel)
			titleName = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if titleName == "" && effTitleID <= 0 && cleanRel == "" {
			continue
		}
		items = append(items, PlaylistResolvedItem{
			ID:            rr.id,
			Position:      len(items),
			MediaType:     mediaTypeDB,
			TitleID:       effTitleID,
			EpisodeID:     rr.episodeID,
			RelPath:       cleanRel,
			RootID:        rootID,
			Title:         titleName,
			EpisodeTitle:  epTitle,
			SeasonNumber:  seasonNum,
			EpisodeNumber: epNum,
			Year:          year,
			PosterURL:     metadata.SafePosterURL(posterURL),
			Overview:      overview,
			AddedAt:       rr.addedAt,
		})
	}
	return items, nil
}

func (s *Server) loadUserPlaylistDetail(r *http.Request, user *auth.User, playlistID int64, catalog []playlistCatalogEntry, gate *genreGate) (UserPlaylistDetail, bool, error) {
	ctx := r.Context()
	var sum UserPlaylistSummary
	var rawSmart string
	err := s.db.ReadMain().QueryRowContext(ctx,
		`SELECT id, user_id, name, description, smart_filter_json, created_at, updated_at
		 FROM user_playlists
		 WHERE id = ? AND user_id = ?`,
		playlistID, user.ID,
	).Scan(&sum.ID, &sum.UserID, &sum.Name, &sum.Description, &rawSmart, &sum.CreatedAt, &sum.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPlaylistDetail{}, false, nil
	}
	if err != nil {
		return UserPlaylistDetail{}, false, err
	}

	var items []PlaylistResolvedItem
	if sf := decodeStoredSmartFilter(rawSmart); sf != nil {
		sum.IsSmart = true
		sum.SmartFilter = sf
		sum.SmartFilterJSON = rawSmart
		items = evaluateSmartFilter(catalog, *sf, time.Now().UTC())
	} else {
		items, err = s.resolveManualPlaylistItems(ctx, user, sum.ID, catalog, gate)
		if err != nil {
			return UserPlaylistDetail{}, false, err
		}
	}
	if items == nil {
		items = []PlaylistResolvedItem{}
	}
	sum.ItemCount = len(items)
	return UserPlaylistDetail{
		UserPlaylistSummary: sum,
		Items:               items,
	}, true, nil
}

func (s *Server) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT id, user_id, name, description, smart_filter_json, created_at, updated_at
		 FROM user_playlists
		 WHERE user_id = ?
		 ORDER BY updated_at DESC, id DESC`,
		user.ID,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load playlists")
		return
	}
	var summaries []UserPlaylistSummary
	var rawFilters []string
	for rows.Next() {
		var sum UserPlaylistSummary
		var rawSmart string
		if err := rows.Scan(&sum.ID, &sum.UserID, &sum.Name, &sum.Description, &rawSmart, &sum.CreatedAt, &sum.UpdatedAt); err != nil {
			_ = rows.Close()
			writeError(w, http.StatusInternalServerError, "failed to scan playlists")
			return
		}
		summaries = append(summaries, sum)
		rawFilters = append(rawFilters, rawSmart)
	}
	_ = rows.Close()

	if len(summaries) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"playlists": []UserPlaylistSummary{}})
		return
	}

	gate := s.newGenreGate(r.Context(), user)
	catalog := s.loadPlaylistCatalog(r, user, gate)
	now := time.Now().UTC()
	for i := range summaries {
		if sf := decodeStoredSmartFilter(rawFilters[i]); sf != nil {
			summaries[i].IsSmart = true
			summaries[i].SmartFilter = sf
			summaries[i].SmartFilterJSON = rawFilters[i]
			summaries[i].ItemCount = len(evaluateSmartFilter(catalog, *sf, now))
		} else {
			items, ierr := s.resolveManualPlaylistItems(ctx, user, summaries[i].ID, catalog, gate)
			if ierr == nil {
				summaries[i].ItemCount = len(items)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlists": summaries})
}

func (s *Server) handleCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPlaylistPayloadBytes)
	var body struct {
		Name            string               `json:"name"`
		Description     string               `json:"description"`
		SmartFilter     *SmartPlaylistFilter `json:"smart_filter"`
		SmartFilterJSON *string              `json:"smart_filter_json"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	name := db.SanitizeText(strings.TrimSpace(body.Name), 120)
	if name == "" {
		writeError(w, http.StatusBadRequest, "playlist name is required")
		return
	}
	desc := db.SanitizeText(strings.TrimSpace(body.Description), 500)
	smartJSON, _, err := parseIncomingSmartFilter(body.SmartFilter, body.SmartFilterJSON)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var newID int64
	var limitReached bool
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var existing int
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COUNT(*) FROM user_playlists WHERE user_id = ?",
			user.ID,
		).Scan(&existing); err != nil {
			return err
		}
		if existing >= maxPlaylistsPerUser {
			limitReached = true
			return nil
		}
		return tx.QueryRowContext(r.Context(),
			`INSERT INTO user_playlists (user_id, name, description, smart_filter_json, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
			user.ID, name, desc, smartJSON, now, now,
		).Scan(&newID)
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create playlist")
		return
	}
	if limitReached {
		writeError(w, http.StatusConflict, fmt.Sprintf("playlist limit reached (maximum %d playlists per account)", maxPlaylistsPerUser))
		return
	}

	gate := s.newGenreGate(r.Context(), user)
	catalog := s.loadPlaylistCatalog(r, user, gate)
	detail, found, err := s.loadUserPlaylistDetail(r, user, newID, catalog, gate)
	if err != nil || !found {
		writeError(w, http.StatusInternalServerError, "failed to load created playlist")
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleGetPlaylist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	playlistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || playlistID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	gate := s.newGenreGate(r.Context(), user)
	catalog := s.loadPlaylistCatalog(r, user, gate)
	detail, found, err := s.loadUserPlaylistDetail(r, user, playlistID, catalog, gate)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load playlist")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "playlist not found")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handlePatchPlaylist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	playlistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || playlistID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPlaylistPayloadBytes)
	var body struct {
		Name            *string              `json:"name"`
		Description     *string              `json:"description"`
		SmartFilter     *SmartPlaylistFilter `json:"smart_filter"`
		SmartFilterJSON *string              `json:"smart_filter_json"`
		ItemIDs         []int64              `json:"item_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	var nextSmartJSON string
	hasSmartPatch := body.SmartFilter != nil || body.SmartFilterJSON != nil
	if hasSmartPatch {
		parsed, _, serr := parseIncomingSmartFilter(body.SmartFilter, body.SmartFilterJSON)
		if serr != nil {
			writeError(w, http.StatusBadRequest, serr.Error())
			return
		}
		nextSmartJSON = parsed
	}
	if body.Name != nil && db.SanitizeText(strings.TrimSpace(*body.Name), 120) == "" {
		writeError(w, http.StatusBadRequest, "playlist name cannot be empty")
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	notFound := false
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var curName, curDesc, curSmart string
		err := tx.QueryRowContext(r.Context(),
			"SELECT name, description, smart_filter_json FROM user_playlists WHERE id = ? AND user_id = ?",
			playlistID, user.ID,
		).Scan(&curName, &curDesc, &curSmart)
		if errors.Is(err, sql.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		if body.Name != nil {
			curName = db.SanitizeText(strings.TrimSpace(*body.Name), 120)
		}
		if body.Description != nil {
			curDesc = db.SanitizeText(strings.TrimSpace(*body.Description), 500)
		}
		if hasSmartPatch {
			curSmart = nextSmartJSON
		}
		if _, err := tx.ExecContext(r.Context(),
			"UPDATE user_playlists SET name = ?, description = ?, smart_filter_json = ?, updated_at = ? WHERE id = ? AND user_id = ?",
			curName, curDesc, curSmart, now, playlistID, user.ID,
		); err != nil {
			return err
		}
		if len(body.ItemIDs) > 0 {
			for pos, itemID := range body.ItemIDs {
				if itemID <= 0 {
					continue
				}
				if _, err := tx.ExecContext(r.Context(),
					"UPDATE user_playlist_items SET position = ? WHERE id = ? AND playlist_id = ?",
					pos, itemID, playlistID,
				); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update playlist")
		return
	}
	if notFound {
		writeError(w, http.StatusNotFound, "playlist not found")
		return
	}

	gate := s.newGenreGate(r.Context(), user)
	catalog := s.loadPlaylistCatalog(r, user, gate)
	detail, found, err := s.loadUserPlaylistDetail(r, user, playlistID, catalog, gate)
	if err != nil || !found {
		writeError(w, http.StatusInternalServerError, "failed to load updated playlist")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	playlistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || playlistID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	var affected int64
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(),
			"DELETE FROM user_playlists WHERE id = ? AND user_id = ?",
			playlistID, user.ID,
		)
		if err != nil {
			return err
		}
		affected, _ = res.RowsAffected()
		return nil
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete playlist")
		return
	}
	if affected == 0 {
		writeError(w, http.StatusNotFound, "playlist not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": playlistID})
}

type addPlaylistItemInput struct {
	MediaType string `json:"media_type"`
	TitleID   int64  `json:"title_id"`
	EpisodeID int64  `json:"episode_id"`
	RelPath   string `json:"rel_path"`
	RootID    string `json:"root_id"`
	Position  *int   `json:"position"`
}

func (s *Server) validateAndEnrichPlaylistItemInput(ctx context.Context, user *auth.User, gate *genreGate, in addPlaylistItemInput) (addPlaylistItemInput, int, error) {
	cleanRel := normalizeRelPath(in.RelPath)
	if strings.Contains(cleanRel, "..") || strings.ContainsRune(cleanRel, '\x00') || player.IsTrashPath(cleanRel) {
		return addPlaylistItemInput{}, http.StatusBadRequest, errors.New("invalid media path")
	}
	if len(cleanRel) > maxPlaylistItemPathBytes {
		return addPlaylistItemInput{}, http.StatusBadRequest, errors.New("media path is too long")
	}
	rootID := db.SanitizeText(strings.TrimSpace(in.RootID), 64)
	mt := strings.ToLower(strings.TrimSpace(in.MediaType))
	if mt != "" && mt != "movie" && mt != "tv" {
		return addPlaylistItemInput{}, http.StatusBadRequest, errors.New("media_type must be movie or tv")
	}

	titleID := in.TitleID
	episodeID := in.EpisodeID
	var tmdbID int64

	if episodeID > 0 {
		var epTitleID int64
		var epPath string
		err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT title_id, file_path FROM episodes WHERE id = ?",
			episodeID,
		).Scan(&epTitleID, &epPath)
		if errors.Is(err, sql.ErrNoRows) {
			return addPlaylistItemInput{}, http.StatusNotFound, errors.New("episode not found")
		}
		if err != nil {
			return addPlaylistItemInput{}, http.StatusInternalServerError, errors.New("failed to look up episode")
		}
		if titleID > 0 && titleID != epTitleID {
			return addPlaylistItemInput{}, http.StatusBadRequest, errors.New("episode does not belong to specified title_id")
		}
		titleID = epTitleID
		mt = "tv"
		if cleanRel == "" && epPath != "" {
			cleanRel = normalizeRelPath(epPath)
		}
	}

	if titleID <= 0 && cleanRel != "" {
		// Attempt to match cataloged episode or movie slot from rel_path.
		_ = s.db.ReadMain().QueryRowContext(ctx,
			"SELECT id, title_id FROM episodes WHERE file_path = ? LIMIT 1",
			cleanRel,
		).Scan(&episodeID, &titleID)
		if titleID > 0 {
			mt = "tv"
		} else {
			_ = s.db.ReadMain().QueryRowContext(ctx,
				"SELECT title_id FROM slots WHERE file_path = ? LIMIT 1",
				cleanRel,
			).Scan(&titleID)
			if titleID > 0 && mt == "" {
				mt = "movie"
			}
		}
	}

	if titleID > 0 && episodeID <= 0 && cleanRel != "" && mt != "movie" {
		// Remember which episode a file belongs to, so the item survives the file being replaced.
		_ = s.db.ReadMain().QueryRowContext(ctx,
			`SELECT id FROM episodes
			 WHERE title_id = ? AND file_path = ? AND (? = '' OR root_id IS NULL OR root_id = ?)
			 ORDER BY season_number ASC, episode_number ASC LIMIT 1`,
			titleID, cleanRel, rootID, rootID,
		).Scan(&episodeID)
	}

	if titleID > 0 {
		var dbMT string
		err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT lower(trim(media_type)), COALESCE(tmdb_id, 0) FROM titles WHERE id = ?",
			titleID,
		).Scan(&dbMT, &tmdbID)
		if errors.Is(err, sql.ErrNoRows) {
			return addPlaylistItemInput{}, http.StatusNotFound, errors.New("title not found")
		}
		if err != nil {
			return addPlaylistItemInput{}, http.StatusInternalServerError, errors.New("failed to look up title")
		}
		if dbMT == "tv" || dbMT == "movie" {
			mt = dbMT
		}
		if cleanRel == "" && mt == "movie" {
			var slotPath string
			_ = s.db.ReadMain().QueryRowContext(ctx,
				"SELECT file_path FROM slots WHERE title_id = ? AND file_path != '' ORDER BY id ASC LIMIT 1",
				titleID,
			).Scan(&slotPath)
			if slotPath != "" {
				cleanRel = normalizeRelPath(slotPath)
			}
		}
	}

	if titleID <= 0 && episodeID <= 0 && cleanRel == "" {
		return addPlaylistItemInput{}, http.StatusBadRequest, errors.New("playlist item requires title_id, episode_id, or rel_path")
	}
	if mt == "" {
		mt = "movie"
	}

	// Enforce kid allowlist & file confinement.
	if allowed := s.visibleTitleIDs(ctx, user); allowed != nil {
		if titleID > 0 {
			if !allowed[titleID] {
				return addPlaylistItemInput{}, http.StatusForbidden, errors.New("this title is not on your approved allowlist")
			}
		} else if !s.kidCanAccessFileIn(ctx, user, library.RootID(rootID), cleanRel) {
			return addPlaylistItemInput{}, http.StatusForbidden, errors.New("this file is not on your approved allowlist")
		}
	}
	if cleanRel != "" && user.Role == "kid" && !s.kidCanAccessFileIn(ctx, user, library.RootID(rootID), cleanRel) {
		return addPlaylistItemInput{}, http.StatusForbidden, errors.New("this file is not on your approved allowlist")
	}

	if blocked, genreName, _ := gate.check(ctx, mt, tmdbID, nil); blocked {
		return addPlaylistItemInput{}, http.StatusForbidden, fmt.Errorf("genre %q is restricted on this profile", genreName)
	}

	return addPlaylistItemInput{
		MediaType: mt,
		TitleID:   titleID,
		EpisodeID: episodeID,
		RelPath:   cleanRel,
		RootID:    rootID,
		Position:  in.Position,
	}, http.StatusOK, nil
}

func (s *Server) handleAddPlaylistItem(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	playlistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || playlistID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPlaylistPayloadBytes)
	var body struct {
		addPlaylistItemInput
		Items []addPlaylistItemInput `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	inputs := body.Items
	if len(inputs) == 0 {
		inputs = []addPlaylistItemInput{body.addPlaylistItemInput}
	}
	if len(inputs) > maxItemsPerPlaylist {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("cannot add more than %d items at once", maxItemsPerPlaylist))
		return
	}

	// Checking items costs several lookups each, so settle whose playlist this is first.
	var owned int
	err = s.db.ReadMain().QueryRowContext(r.Context(),
		"SELECT 1 FROM user_playlists WHERE id = ? AND user_id = ?", playlistID, user.ID,
	).Scan(&owned)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "playlist not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load playlist")
		return
	}

	gate := s.newGenreGate(r.Context(), user)
	validated := make([]addPlaylistItemInput, 0, len(inputs))
	for _, rawIn := range inputs {
		v, status, verr := s.validateAndEnrichPlaylistItemInput(r.Context(), user, gate, rawIn)
		if verr != nil {
			writeError(w, status, verr.Error())
			return
		}
		validated = append(validated, v)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var notFound, isSmart, capExceeded bool
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var rawSmart string
		err := tx.QueryRowContext(r.Context(),
			"SELECT smart_filter_json FROM user_playlists WHERE id = ? AND user_id = ?",
			playlistID, user.ID,
		).Scan(&rawSmart)
		if errors.Is(err, sql.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		if decodeStoredSmartFilter(rawSmart) != nil {
			isSmart = true
			return nil
		}

		var count int
		var maxPos int
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COUNT(*), COALESCE(MAX(position), -1) FROM user_playlist_items WHERE playlist_id = ?",
			playlistID,
		).Scan(&count, &maxPos); err != nil {
			return err
		}
		if count+len(validated) > maxItemsPerPlaylist {
			capExceeded = true
			return nil
		}

		nextPos := maxPos + 1
		for _, it := range validated {
			pos := nextPos
			if it.Position != nil && *it.Position >= 0 {
				pos = *it.Position
			} else {
				nextPos++
			}
			if _, err := tx.ExecContext(r.Context(),
				`INSERT INTO user_playlist_items (playlist_id, position, media_type, title_id, episode_id, rel_path, root_id, added_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				playlistID, pos, it.MediaType, it.TitleID, it.EpisodeID, it.RelPath, it.RootID, now,
			); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(r.Context(),
			"UPDATE user_playlists SET updated_at = ? WHERE id = ? AND user_id = ?",
			now, playlistID, user.ID,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to add playlist item")
		return
	}

	if notFound {
		writeError(w, http.StatusNotFound, "playlist not found")
		return
	}
	if isSmart {
		writeError(w, http.StatusBadRequest, "cannot manually add items to a smart filter playlist")
		return
	}
	if capExceeded {
		writeError(w, http.StatusConflict, fmt.Sprintf("playlist item limit reached (maximum %d items per playlist)", maxItemsPerPlaylist))
		return
	}

	catalog := s.loadPlaylistCatalog(r, user, gate)
	detail, found, err := s.loadUserPlaylistDetail(r, user, playlistID, catalog, gate)
	if err != nil || !found {
		writeError(w, http.StatusInternalServerError, "failed to load updated playlist")
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleRemovePlaylistItem(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	playlistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || playlistID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	itemID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("itemId")), 10, 64)
	if err != nil || itemID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid playlist item id")
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var playlistMissing, itemMissing bool
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var ownerCheck int
		if err := tx.QueryRowContext(r.Context(),
			"SELECT 1 FROM user_playlists WHERE id = ? AND user_id = ?",
			playlistID, user.ID,
		).Scan(&ownerCheck); errors.Is(err, sql.ErrNoRows) {
			playlistMissing = true
			return nil
		} else if err != nil {
			return err
		}

		res, err := tx.ExecContext(r.Context(),
			"DELETE FROM user_playlist_items WHERE id = ? AND playlist_id = ?",
			itemID, playlistID,
		)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			itemMissing = true
			return nil
		}
		_, err = tx.ExecContext(r.Context(),
			"UPDATE user_playlists SET updated_at = ? WHERE id = ? AND user_id = ?",
			now, playlistID, user.ID,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove playlist item")
		return
	}

	if playlistMissing || itemMissing {
		writeError(w, http.StatusNotFound, "playlist item not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": itemID, "playlist_id": playlistID})
}

// ── In-Player .srt / .ass / .vtt Subtitle Upload (Zero-FS-Write) ───────────

// UploadedSubtitleMeta represents a stored WebVTT track uploaded for a specific video file.
type UploadedSubtitleMeta struct {
	ID           int64  `json:"id"`
	UserID       int64  `json:"user_id"`
	RootID       string `json:"root_id"`
	MediaRelPath string `json:"media_rel_path"`
	Lang         string `json:"lang"`
	Label        string `json:"label"`
	URL          string `json:"url"`
	CreatedAt    string `json:"created_at"`
}

func parseASSTimestampToVTT(raw string) (string, bool) {
	m := assTimeRe.FindStringSubmatch(raw)
	if len(m) != 5 {
		return "", false
	}
	hh, _ := strconv.Atoi(m[1])
	mm, _ := strconv.Atoi(m[2])
	ss, _ := strconv.Atoi(m[3])
	frac := m[4]
	if len(frac) > 3 {
		frac = frac[:3]
	}
	for len(frac) < 3 {
		frac += "0" // ASS centiseconds "12" -> "120" ms
	}
	ms, _ := strconv.Atoi(frac)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", hh, mm, ss, ms), true
}

// convertASSToCueTextIfNeeded detects SSA/ASS subtitle scripts ([Events] + Dialogue: lines)
// and converts them into standard cue timing blocks before subtext.RenderVTT strips tags & styles.
func convertASSToCueTextIfNeeded(decoded string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(decoded, "\r\n", "\n"), "\r", "\n")
	low := strings.ToLower(norm)
	if !strings.Contains(low, "dialogue:") || (!strings.Contains(low, "[events]") && !strings.Contains(low, "[script info]")) {
		return norm
	}

	startIdx := 1
	endIdx := 2
	textIdx := 9
	fieldCount := 10
	inEvents := false

	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(norm))
	sc.Buffer(make([]byte, 0, 64*1024), len(norm)+1)
	cueNum := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inEvents = strings.EqualFold(line, "[Events]")
			continue
		}
		if !inEvents && !strings.HasPrefix(strings.ToLower(line), "dialogue:") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "format:") {
			cols := strings.Split(strings.TrimSpace(line[len("format:"):]), ",")
			if len(cols) >= 3 {
				sIdx, eIdx, tIdx := -1, -1, -1
				for i, col := range cols {
					switch strings.ToLower(strings.TrimSpace(col)) {
					case "start":
						sIdx = i
					case "end":
						eIdx = i
					case "text":
						tIdx = i
					}
				}
				if sIdx >= 0 && eIdx >= 0 && tIdx >= 0 {
					startIdx, endIdx, textIdx = sIdx, eIdx, tIdx
					fieldCount = len(cols)
				}
			}
			continue
		}
		if !strings.HasPrefix(strings.ToLower(line), "dialogue:") {
			continue
		}
		rest := strings.TrimSpace(line[len("dialogue:"):])
		parts := strings.SplitN(rest, ",", fieldCount)
		if len(parts) <= textIdx || len(parts) <= startIdx || len(parts) <= endIdx {
			continue
		}
		startVTT, ok1 := parseASSTimestampToVTT(parts[startIdx])
		endVTT, ok2 := parseASSTimestampToVTT(parts[endIdx])
		if !ok1 || !ok2 {
			continue
		}
		txt := parts[textIdx]
		txt = strings.ReplaceAll(txt, `\N`, "\n")
		txt = strings.ReplaceAll(txt, `\n`, "\n")
		txt = strings.ReplaceAll(txt, `\h`, " ")
		txt = strings.TrimSpace(txt)
		if txt == "" {
			continue
		}
		cueNum++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", cueNum, startVTT, endVTT, txt)
	}
	if cueNum == 0 {
		return norm
	}
	return b.String()
}

func sanitizeAndNormalizeUploadedSubtitle(rawBytes []byte) (string, error) {
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		return "", errors.New("subtitle file is empty")
	}
	decoded := subtext.DecodeSubtitleText(rawBytes)
	decoded = strings.ReplaceAll(decoded, "\x00", "")
	decoded = convertASSToCueTextIfNeeded(decoded)
	// Strip raw <script> tags as defense-in-depth alongside RenderVTT and nosniff headers.
	// Removing one tag or an override block can join the pieces of another, so repeat a few times
	// and refuse a file that still is not clean.
	unclean := func(in string) bool {
		return scriptTagStripRe.MatchString(in) || subtitleOverrideRe.MatchString(in)
	}
	vtt := subtext.RenderVTT(scriptTagStripRe.ReplaceAllString(decoded, ""), 0)
	for pass := 0; pass < maxSubtitleCleanupPasses && unclean(vtt); pass++ {
		vtt = subtext.RenderVTT(scriptTagStripRe.ReplaceAllString(vtt, ""), 0)
	}
	if unclean(vtt) {
		return "", errors.New("subtitle file contains unsupported markup")
	}
	if !strings.Contains(vtt, "-->") {
		return "", errors.New("no valid subtitle timing cues found in file")
	}
	return vtt, nil
}

func (s *Server) resolveSubtitleMediaTarget(r *http.Request, rawRootID, rawRelPath string) (mediaDir string, scope library.RootID, cleanRel string, status int, err error) {
	cleanRel = normalizeRelPath(rawRelPath)
	if cleanRel == "" || strings.Contains(cleanRel, "..") || strings.ContainsRune(cleanRel, '\x00') || player.IsTrashPath(cleanRel) {
		return "", "", "", http.StatusBadRequest, errors.New("valid video path is required")
	}
	if !player.IsVideoExt(filepath.Ext(cleanRel)) || player.IsWorkFile(filepath.Base(cleanRel)) {
		return "", "", "", http.StatusBadRequest, errors.New("unsupported video file")
	}

	reqClone := r
	if strings.TrimSpace(rawRootID) != "" && r.URL.Query().Get("root_id") == "" {
		uCopy := *r.URL
		q := uCopy.Query()
		q.Set("root_id", strings.TrimSpace(rawRootID))
		uCopy.RawQuery = q.Encode()
		rCopy := *r
		rCopy.URL = &uCopy
		reqClone = &rCopy
	}
	mediaDir, scope, status, err = s.playerRoot(reqClone, cleanRel)
	if err != nil {
		return "", "", "", status, err
	}
	return mediaDir, scope, cleanRel, http.StatusOK, nil
}

func normalizeSubtitleLang(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return "en"
	}
	if !subtitleLangRe.MatchString(clean) {
		return "en"
	}
	return clean
}

var subtitleLangLabels = map[string]string{
	"en": "English",
	"es": "Spanish",
	"fr": "French",
	"de": "German",
	"pt": "Portuguese",
	"it": "Italian",
	"nl": "Dutch",
	"ja": "Japanese",
	"ko": "Korean",
	"zh": "Chinese",
}

func (s *Server) handleUploadSubtitle(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSubtitleUploadBodyBytes)

	var (
		rawRootID  string
		rawRelPath string
		rawLang    string
		rawLabel   string
		filename   string
		rawBytes   []byte
	)

	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/") {
		if err := r.ParseMultipartForm(maxSubtitleUploadBodyBytes); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "subtitle upload exceeds 1 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid multipart upload")
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		rawRootID = r.FormValue("root_id")
		rawRelPath = r.FormValue("rel_path")
		if rawRelPath == "" {
			rawRelPath = r.FormValue("path")
		}
		if rawRelPath == "" {
			rawRelPath = r.FormValue("media_rel_path")
		}
		rawLang = r.FormValue("lang")
		rawLabel = r.FormValue("label")

		f, hdr, ferr := r.FormFile("file")
		if ferr != nil {
			writeError(w, http.StatusBadRequest, "subtitle file field is required")
			return
		}
		defer f.Close()
		if hdr != nil {
			filename = hdr.Filename
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxSubtitleUploadBodyBytes+1))
		if rerr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(rerr, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "subtitle upload exceeds 1 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "failed to read uploaded subtitle")
			return
		}
		if len(data) > maxSubtitleUploadBodyBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "subtitle upload exceeds 1 MiB limit")
			return
		}
		rawBytes = data
	} else {
		var body struct {
			RootID       string `json:"root_id"`
			RelPath      string `json:"rel_path"`
			Path         string `json:"path"`
			MediaRelPath string `json:"media_rel_path"`
			Filename     string `json:"filename"`
			Lang         string `json:"lang"`
			Label        string `json:"label"`
			Content      string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "subtitle upload exceeds 1 MiB limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		rawRootID = body.RootID
		rawRelPath = body.RelPath
		if rawRelPath == "" {
			rawRelPath = body.Path
		}
		if rawRelPath == "" {
			rawRelPath = body.MediaRelPath
		}
		filename = body.Filename
		rawLang = body.Lang
		rawLabel = body.Label
		rawBytes = []byte(body.Content)
	}

	if strings.TrimSpace(filename) != "" {
		ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
		switch ext {
		case ".srt", ".vtt", ".ass", ".ssa":
		default:
			writeError(w, http.StatusBadRequest, "only .srt, .vtt, and .ass subtitle files are supported")
			return
		}
	}

	mediaDir, scope, cleanRel, status, err := s.resolveSubtitleMediaTarget(r, rawRootID, rawRelPath)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, cleanRel) {
		writeError(w, http.StatusForbidden, "subtitle upload not allowed for this profile")
		return
	}

	fullVideo, err := player.SafeResolve(mediaDir, cleanRel)
	if err != nil {
		writeError(w, http.StatusForbidden, "media path not allowed")
		return
	}
	if fi, serr := os.Stat(fullVideo); serr != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	vtt, err := sanitizeAndNormalizeUploadedSubtitle(rawBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(vtt) > maxSubtitleVTTStoredBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "normalized WebVTT subtitle exceeds 512 KiB limit")
		return
	}

	lang := normalizeSubtitleLang(rawLang)
	label := db.SanitizeText(strings.TrimSpace(rawLabel), 80)
	if label == "" {
		if baseLang, _, _ := strings.Cut(lang, "-"); subtitleLangLabels[baseLang] != "" {
			label = subtitleLangLabels[baseLang] + " (Uploaded)"
		} else {
			label = strings.ToUpper(lang) + " (Uploaded)"
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	canonicalRoot := string(scope)
	var newID int64
	var capReached bool
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COUNT(*) FROM user_uploaded_subtitles WHERE user_id = ?",
			user.ID,
		).Scan(&count); err != nil {
			return err
		}
		if count >= maxUploadedSubtitlesPerUser {
			capReached = true
			return nil
		}
		return tx.QueryRowContext(r.Context(),
			`INSERT INTO user_uploaded_subtitles (user_id, root_id, media_rel_path, lang, label, vtt_content, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			user.ID, canonicalRoot, cleanRel, lang, label, vtt, now,
		).Scan(&newID)
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to store uploaded subtitle")
		return
	}
	if capReached {
		writeError(w, http.StatusConflict, fmt.Sprintf("subtitle upload limit reached (maximum %d stored subtitles per account)", maxUploadedSubtitlesPerUser))
		return
	}

	writeJSON(w, http.StatusCreated, UploadedSubtitleMeta{
		ID:           newID,
		UserID:       user.ID,
		RootID:       canonicalRoot,
		MediaRelPath: cleanRel,
		Lang:         lang,
		Label:        label,
		URL:          fmt.Sprintf("/api/v1/player/subtitles/uploaded/%d.vtt", newID),
		CreatedAt:    now,
	})
}

func (s *Server) handleListUploadedSubtitles(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	rawRel := q.Get("path")
	if rawRel == "" {
		rawRel = q.Get("rel_path")
	}
	_, scope, cleanRel, status, err := s.resolveSubtitleMediaTarget(r, q.Get("root_id"), rawRel)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, scope, cleanRel) {
		writeError(w, http.StatusForbidden, "subtitles not allowed for this profile")
		return
	}

	canonicalRoot := string(scope)
	rows, err := s.db.ReadMain().QueryContext(r.Context(),
		`SELECT id, user_id, root_id, media_rel_path, lang, label, created_at
		 FROM user_uploaded_subtitles
		 WHERE root_id = ? AND media_rel_path = ? AND (? = 'owner' OR user_id = ?)
		 ORDER BY id DESC`,
		canonicalRoot, cleanRel, user.Role, user.ID,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list uploaded subtitles")
		return
	}
	defer rows.Close()

	list := []UploadedSubtitleMeta{}
	for rows.Next() {
		var it UploadedSubtitleMeta
		if rows.Scan(&it.ID, &it.UserID, &it.RootID, &it.MediaRelPath, &it.Lang, &it.Label, &it.CreatedAt) == nil {
			it.URL = fmt.Sprintf("/api/v1/player/subtitles/uploaded/%d.vtt", it.ID)
			list = append(list, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"subtitles": list})
}

func parseUploadedSubtitlePathID(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimSuffix(trimmed, ".vtt")
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid subtitle id")
	}
	return id, nil
}

func (s *Server) handleServeUploadedSubtitleVTT(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	subID, err := parseUploadedSubtitlePathID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid subtitle id")
		return
	}

	var ownerUserID int64
	var rootID, mediaRelPath, vttContent string
	err = s.db.ReadMain().QueryRowContext(r.Context(),
		`SELECT user_id, root_id, media_rel_path, vtt_content
		 FROM user_uploaded_subtitles
		 WHERE id = ?`,
		subID,
	).Scan(&ownerUserID, &rootID, &mediaRelPath, &vttContent)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "subtitle not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load subtitle")
		return
	}
	if user.Role != "owner" && ownerUserID != user.ID {
		writeError(w, http.StatusNotFound, "subtitle not found")
		return
	}
	if !s.kidCanAccessFileIn(r.Context(), user, library.RootID(rootID), mediaRelPath) {
		writeError(w, http.StatusForbidden, "subtitle not allowed for this profile")
		return
	}

	out := vttContent
	if offsetMs, oerr := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("offset_ms")), 10, 64); oerr == nil && offsetMs != 0 {
		out = subtext.RenderVTT(vttContent, offsetMs)
	}

	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write([]byte(out))
}

func (s *Server) handleDeleteUploadedSubtitle(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	subID, err := parseUploadedSubtitlePathID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid subtitle id")
		return
	}

	var affected int64
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var res sql.Result
		var derr error
		if user.Role == "owner" {
			res, derr = tx.ExecContext(r.Context(), "DELETE FROM user_uploaded_subtitles WHERE id = ?", subID)
		} else {
			res, derr = tx.ExecContext(r.Context(), "DELETE FROM user_uploaded_subtitles WHERE id = ? AND user_id = ?", subID, user.ID)
		}
		if derr != nil {
			return derr
		}
		affected, _ = res.RowsAffected()
		return nil
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete subtitle")
		return
	}
	if affected == 0 {
		writeError(w, http.StatusNotFound, "subtitle not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": subID})
}

// ── Privacy-Clean Trailer Lookup ───────────────────────────────────────────

// TrailerLookupResponse holds privacy-enhanced YouTube trailer details without loading external embeds automatically.
type TrailerLookupResponse struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Site     string `json:"site"`
	Type     string `json:"type,omitempty"`
	Official bool   `json:"official"`
	EmbedURL string `json:"embed_url"`
	WatchURL string `json:"watch_url"`
}

func buildSafeTrailerResponse(key, name, videoType string, official bool) (TrailerLookupResponse, bool) {
	cleanKey := strings.TrimSpace(key)
	if !youtubeKeyRe.MatchString(cleanKey) {
		return TrailerLookupResponse{}, false
	}
	cleanName := db.SanitizeText(strings.TrimSpace(name), 160)
	if cleanName == "" {
		cleanName = "Official Trailer"
	}
	return TrailerLookupResponse{
		Key:      cleanKey,
		Name:     cleanName,
		Site:     "YouTube",
		Type:     db.SanitizeText(strings.TrimSpace(videoType), 40),
		Official: official,
		EmbedURL: "https://www.youtube-nocookie.com/embed/" + cleanKey,
		WatchURL: "https://www.youtube.com/watch?v=" + cleanKey,
	}, true
}

func extractTrailerMediaType(r *http.Request) string {
	if mt := strings.ToLower(strings.TrimSpace(r.PathValue("mediaType"))); mt != "" {
		return mt
	}
	p := strings.ToLower(r.URL.Path)
	switch {
	case strings.Contains(p, "/discover/movie/"):
		return "movie"
	case strings.Contains(p, "/discover/tv/"):
		return "tv"
	default:
		return ""
	}
}

func (s *Server) effectiveTrailerTMDBKey(ctx context.Context) string {
	if s != nil && s.db != nil && s.db.Main != nil {
		var raw string
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'metadata' AND key = 'tmdb_api_key'",
		).Scan(&raw); err == nil {
			var k string
			_ = json.Unmarshal([]byte(raw), &k)
			k = strings.TrimSpace(s.db.MustDecryptSecret("metadata.tmdb_api_key", k))
			if k != "" {
				return k
			}
		}
	}
	return fallbackTMDBReadKey
}

func (s *Server) readCachedTrailer(ctx context.Context, keys ...string) (TrailerLookupResponse, bool) {
	if s == nil || s.db == nil || s.db.Cache == nil {
		return TrailerLookupResponse{}, false
	}
	nowUnix := time.Now().UTC().Unix()
	for _, k := range keys {
		if k == "" {
			continue
		}
		var raw string
		if err := s.db.Cache.QueryRowContext(ctx,
			"SELECT payload_json FROM tmdb_cache WHERE cache_key = ? AND kind = 'trailer' AND expires_at > ?",
			k, nowUnix,
		).Scan(&raw); err != nil {
			continue
		}
		// Accept either a cached TrailerLookupResponse or a cached raw TMDB /videos results object.
		var direct TrailerLookupResponse
		if json.Unmarshal([]byte(raw), &direct) == nil && direct.Key != "" {
			if safe, ok := buildSafeTrailerResponse(direct.Key, direct.Name, direct.Type, direct.Official); ok {
				return safe, true
			}
		}
		if picked, ok := pickBestTMDBYouTubeTrailer([]byte(raw)); ok {
			return picked, true
		}
	}
	return TrailerLookupResponse{}, false
}

func (s *Server) writeCachedTrailer(ctx context.Context, cacheKey string, val TrailerLookupResponse) {
	if s == nil || s.db == nil || s.db.Cache == nil || cacheKey == "" {
		return
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return
	}
	nowUnix := time.Now().UTC().Unix()
	expUnix := nowUnix + int64((24 * time.Hour).Seconds())
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.db.WriteCache(writeCtx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(writeCtx,
			`INSERT INTO tmdb_cache (cache_key, kind, payload_json, expires_at, updated_at)
			 VALUES (?, 'trailer', ?, ?, ?)
			 ON CONFLICT(cache_key) DO UPDATE SET
			   kind = excluded.kind,
			   payload_json = excluded.payload_json,
			   expires_at = excluded.expires_at,
			   updated_at = excluded.updated_at`,
			cacheKey, string(raw), expUnix, nowUnix,
		)
		return err
	})
}

func pickBestTMDBYouTubeTrailer(rawJSON []byte) (TrailerLookupResponse, bool) {
	var payload struct {
		Results []struct {
			Key      string `json:"key"`
			Name     string `json:"name"`
			Site     string `json:"site"`
			Type     string `json:"type"`
			Official bool   `json:"official"`
			Size     int    `json:"size"`
		} `json:"results"`
	}
	if json.Unmarshal(rawJSON, &payload) != nil || len(payload.Results) == 0 {
		return TrailerLookupResponse{}, false
	}

	bestScore := -1
	var best TrailerLookupResponse
	for _, v := range payload.Results {
		if !strings.EqualFold(strings.TrimSpace(v.Site), "YouTube") {
			continue
		}
		candidate, ok := buildSafeTrailerResponse(v.Key, v.Name, v.Type, v.Official)
		if !ok {
			continue
		}
		score := 0
		switch strings.ToLower(strings.TrimSpace(v.Type)) {
		case "trailer":
			score += 100
		case "teaser":
			score += 60
		case "clip":
			score += 25
		case "featurette":
			score += 15
		default:
			score += 5
		}
		if v.Official {
			score += 40
		}
		if v.Size >= 1080 {
			score += 10
		}
		if score > bestScore {
			bestScore = score
			best = candidate
		}
	}
	if bestScore < 0 {
		return TrailerLookupResponse{}, false
	}
	return best, true
}

func (s *Server) handleDiscoverTrailer(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	mt := extractTrailerMediaType(r)
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "mediaType must be movie or tv")
		return
	}
	tmdbID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("tmdbId")), 10, 64)
	if err != nil || tmdbID <= 0 || tmdbID > 100_000_000 {
		writeError(w, http.StatusBadRequest, "invalid tmdb id")
		return
	}
	if user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("%s:%d", mt, tmdbID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	if blocked, _, _ := s.checkTitleBlockedGenres(r.Context(), user, mt, tmdbID, nil); blocked {
		writeError(w, http.StatusForbidden, "this title is restricted on this profile")
		return
	}

	locale := metadata.TMDBLocale(r.URL.Query().Get("lang"))
	cacheKey := fmt.Sprintf("trailer:%s:%d:%s", mt, tmdbID, locale)
	shortKey := fmt.Sprintf("trailer:%s:%d", mt, tmdbID)
	if cached, hit := s.readCachedTrailer(r.Context(), cacheKey, shortKey); hit {
		writeJSON(w, http.StatusOK, cached)
		return
	}

	apiKey := s.effectiveTrailerTMDBKey(r.Context())
	if apiKey == "" {
		writeError(w, http.StatusServiceUnavailable, "metadata service unavailable")
		return
	}

	qctx, cancel := context.WithTimeout(r.Context(), 5500*time.Millisecond)
	defer cancel()

	fetchVideos := func(langCode string) ([]byte, int, error) {
		endpoint := fmt.Sprintf("%s/%s/%d/videos?api_key=%s&language=%s",
			strings.TrimRight(trailerTMDBAPIBase, "/"),
			mt,
			tmdbID,
			url.QueryEscape(apiKey),
			url.QueryEscape(langCode),
		)
		if s.movies != nil && strings.Contains(trailerTMDBAPIBase, "api.themoviedb.org") {
			_ = s.movies.RecordOutboundHost(qctx, "api.themoviedb.org", "TMDB trailer lookup")
		}
		req, rerr := http.NewRequestWithContext(qctx, http.MethodGet, endpoint, nil)
		if rerr != nil {
			return nil, 0, errors.New("TMDB trailer request failed")
		}
		resp, derr := trailerHTTPClient.Do(req)
		if derr != nil {
			// Never echo raw net/url errors that could include query parameters.
			return nil, 0, errors.New("TMDB is unreachable")
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return raw, resp.StatusCode, nil
	}

	rawBody, status, ferr := fetchVideos(locale)
	if ferr != nil {
		writeError(w, http.StatusBadGateway, ferr.Error())
		return
	}
	if status == http.StatusNotFound {
		writeError(w, http.StatusNotFound, "title not found")
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		writeError(w, http.StatusBadGateway, "TMDB rejected the configured API key")
		return
	}
	if status == http.StatusTooManyRequests {
		writeError(w, http.StatusTooManyRequests, "TMDB rate limit exceeded")
		return
	}
	if status < 200 || status >= 300 {
		writeError(w, http.StatusBadGateway, "TMDB trailer lookup failed")
		return
	}

	picked, found := pickBestTMDBYouTubeTrailer(rawBody)
	// Fallback to en-US when a non-English locale has no localized trailer entry on TMDB.
	if !found && locale != "en-US" {
		if enRaw, enStatus, enErr := fetchVideos("en-US"); enErr == nil && enStatus == http.StatusOK {
			picked, found = pickBestTMDBYouTubeTrailer(enRaw)
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "no official YouTube trailer available for this title")
		return
	}

	s.writeCachedTrailer(r.Context(), cacheKey, picked)
	writeJSON(w, http.StatusOK, picked)
}
