package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/metadata"
)

const smartHuntSettingsNS = "smarthunt"

var validSmartHuntCategories = []string{
	"trending",
	"popular",
	"top_rated",
	"hidden_gems",
	"newest",
	"for_you",
}

var validSmartHuntGenres = []string{
	"action", "comedy", "drama", "scifi", "thriller", "horror",
	"animation", "documentary", "crime", "fantasy", "mystery", "family", "romance",
}

var smartHuntCategoryLabels = map[string]string{
	"trending":    "Trending This Week",
	"popular":     "Popular Pick",
	"top_rated":   "Critically Acclaimed",
	"hidden_gems": "Hidden Gem",
	"newest":      "Fresh Release",
	"for_you":     "For You",
}

var smartHuntGenreLabels = map[string]string{
	"action": "Action", "comedy": "Comedy", "drama": "Drama", "scifi": "Sci-Fi",
	"thriller": "Thriller", "horror": "Horror", "animation": "Animation",
	"documentary": "Documentary", "crime": "Crime", "fantasy": "Fantasy",
	"mystery": "Mystery", "family": "Family", "romance": "Romance",
}

type smartHuntOption struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

var validSmartHuntCountries = []smartHuntOption{
	{Code: "US", Label: "United States"},
	{Code: "GB", Label: "United Kingdom"},
	{Code: "CA", Label: "Canada"},
	{Code: "AU", Label: "Australia"},
	{Code: "JP", Label: "Japan"},
	{Code: "KR", Label: "South Korea"},
	{Code: "FR", Label: "France"},
	{Code: "DE", Label: "Germany"},
	{Code: "ES", Label: "Spain"},
	{Code: "IT", Label: "Italy"},
	{Code: "IN", Label: "India"},
	{Code: "MX", Label: "Mexico"},
	{Code: "BR", Label: "Brazil"},
	{Code: "SE", Label: "Sweden"},
	{Code: "NO", Label: "Norway"},
	{Code: "DK", Label: "Denmark"},
	{Code: "NL", Label: "Netherlands"},
	{Code: "IE", Label: "Ireland"},
	{Code: "NZ", Label: "New Zealand"},
	{Code: "HK", Label: "Hong Kong"},
	{Code: "TW", Label: "Taiwan"},
}

var validSmartHuntLanguages = []smartHuntOption{
	{Code: "en", Label: "English"},
	{Code: "ja", Label: "Japanese"},
	{Code: "ko", Label: "Korean"},
	{Code: "es", Label: "Spanish"},
	{Code: "fr", Label: "French"},
	{Code: "de", Label: "German"},
	{Code: "it", Label: "Italian"},
	{Code: "pt", Label: "Portuguese"},
	{Code: "hi", Label: "Hindi"},
	{Code: "sv", Label: "Swedish"},
	{Code: "no", Label: "Norwegian"},
	{Code: "da", Label: "Danish"},
	{Code: "nl", Label: "Dutch"},
	{Code: "zh", Label: "Chinese"},
}

// SmartHuntPrefs configures dynamic Smart Hunt discovery per user.
type SmartHuntPrefs struct {
	Categories    []string `json:"categories"`      // trending | popular | top_rated | hidden_gems | newest | for_you
	Genres        []string `json:"genres"`          // optional subset of validSmartHuntGenres (empty = all genres)
	ExcludeGenres []string `json:"exclude_genres"`  // optional genres to exclude
	Countries     []string `json:"countries"`       // optional ISO-3166-1 origin countries (empty = global)
	Languages     []string `json:"languages"`       // optional ISO-639-1 original languages (empty = any)
	ItemCount     int      `json:"item_count"`      // 12..48 titles returned per Smart Hunt feed
	RandomDepth   string   `json:"random_depth"`    // off | light | deep | wild
	MediaBalance  string   `json:"media_balance"`   // auto | balanced | movies_first | tv_first
	MinRating     float64  `json:"min_rating"`      // 0..9
	MinVotes      int      `json:"min_votes"`       // 0..10000
	Era           string   `json:"era"`             // "" | 2020s | 2010s | 2000s | 1990s | classics
	MinYear       int      `json:"min_year"`        // 0 or 1950..2035 (overrides Era when set)
	MaxYear       int      `json:"max_year"`        // 0 or 1950..2035 (overrides Era when set)
	Randomize     bool     `json:"randomize"`       // random page picks + Fisher-Yates shuffle
	HideInLibrary bool     `json:"hide_in_library"` // exclude titles already in Vibarr Library
	HideRequested bool     `json:"hide_requested"`  // exclude titles already requested/hunted
}

func defaultSmartHuntPrefs() SmartHuntPrefs {
	return SmartHuntPrefs{
		Categories:    append([]string(nil), validSmartHuntCategories...),
		Genres:        []string{},
		ExcludeGenres: []string{},
		Countries:     []string{},
		Languages:     []string{},
		ItemCount:     24,
		RandomDepth:   "deep",
		MediaBalance:  "auto",
		MinRating:     0,
		MinVotes:      50,
		Era:           "",
		MinYear:       0,
		MaxYear:       0,
		Randomize:     true,
		HideInLibrary: true,
		HideRequested: true,
	}
}

func normalizeSmartHuntPrefs(p SmartHuntPrefs) SmartHuntPrefs {
	validCat := map[string]bool{}
	for _, c := range validSmartHuntCategories {
		validCat[c] = true
	}
	seenCat := map[string]bool{}
	cats := make([]string, 0, len(p.Categories))
	for _, raw := range p.Categories {
		c := strings.ToLower(strings.TrimSpace(raw))
		if validCat[c] && !seenCat[c] {
			seenCat[c] = true
			cats = append(cats, c)
		}
	}
	if len(cats) == 0 {
		cats = append([]string(nil), validSmartHuntCategories...)
	}
	p.Categories = cats

	validGen := map[string]bool{}
	for _, g := range validSmartHuntGenres {
		validGen[g] = true
	}
	seenGen := map[string]bool{}
	gens := make([]string, 0, len(p.Genres))
	for _, raw := range p.Genres {
		g := strings.ToLower(strings.TrimSpace(raw))
		if validGen[g] && !seenGen[g] {
			seenGen[g] = true
			gens = append(gens, g)
		}
	}
	p.Genres = gens

	seenExGen := map[string]bool{}
	exGens := make([]string, 0, len(p.ExcludeGenres))
	for _, raw := range p.ExcludeGenres {
		g := strings.ToLower(strings.TrimSpace(raw))
		if validGen[g] && !seenGen[g] && !seenExGen[g] {
			seenExGen[g] = true
			exGens = append(exGens, g)
		}
	}
	p.ExcludeGenres = exGens

	validCountry := map[string]bool{}
	for _, c := range validSmartHuntCountries {
		validCountry[c.Code] = true
	}
	seenCountry := map[string]bool{}
	countries := make([]string, 0, len(p.Countries))
	for _, raw := range p.Countries {
		cc := strings.ToUpper(strings.TrimSpace(raw))
		if validCountry[cc] && !seenCountry[cc] {
			seenCountry[cc] = true
			countries = append(countries, cc)
		}
	}
	p.Countries = countries

	validLang := map[string]bool{}
	for _, l := range validSmartHuntLanguages {
		validLang[l.Code] = true
	}
	seenLang := map[string]bool{}
	langs := make([]string, 0, len(p.Languages))
	for _, raw := range p.Languages {
		lc := strings.ToLower(strings.TrimSpace(raw))
		if validLang[lc] && !seenLang[lc] {
			seenLang[lc] = true
			langs = append(langs, lc)
		}
	}
	p.Languages = langs

	if p.ItemCount <= 0 {
		p.ItemCount = 24
	} else if p.ItemCount < 12 {
		p.ItemCount = 12
	} else if p.ItemCount > 48 {
		p.ItemCount = 48
	}

	switch strings.ToLower(strings.TrimSpace(p.RandomDepth)) {
	case "off", "light", "deep", "wild":
		p.RandomDepth = strings.ToLower(strings.TrimSpace(p.RandomDepth))
	default:
		if p.Randomize {
			p.RandomDepth = "deep"
		} else {
			p.RandomDepth = "off"
		}
	}
	if p.RandomDepth == "off" {
		p.Randomize = false
	} else {
		p.Randomize = true
	}

	switch strings.ToLower(strings.TrimSpace(p.MediaBalance)) {
	case "balanced", "movies_first", "tv_first":
		p.MediaBalance = strings.ToLower(strings.TrimSpace(p.MediaBalance))
	default:
		p.MediaBalance = "auto"
	}

	if p.MinRating < 0 {
		p.MinRating = 0
	} else if p.MinRating > 9 {
		p.MinRating = 9
	}
	if p.MinVotes < 0 {
		p.MinVotes = 0
	} else if p.MinVotes > 10000 {
		p.MinVotes = 10000
	}
	switch strings.ToLower(strings.TrimSpace(p.Era)) {
	case "2020s", "2010s", "2000s", "1990s", "classics":
		p.Era = strings.ToLower(strings.TrimSpace(p.Era))
	default:
		p.Era = ""
	}
	if p.MinYear != 0 {
		if p.MinYear < 1950 {
			p.MinYear = 1950
		} else if p.MinYear > 2035 {
			p.MinYear = 2035
		}
	}
	if p.MaxYear != 0 {
		if p.MaxYear < 1950 {
			p.MaxYear = 1950
		} else if p.MaxYear > 2035 {
			p.MaxYear = 2035
		}
	}
	if p.MinYear > 0 && p.MaxYear > 0 && p.MinYear > p.MaxYear {
		p.MinYear, p.MaxYear = p.MaxYear, p.MinYear
	}
	return p
}

func smartHuntPrefsKey(user *auth.User) string {
	if user != nil && user.ID > 0 {
		return fmt.Sprintf("user:%d", user.ID)
	}
	return "default"
}

func (s *Server) loadSmartHuntPrefs(ctx context.Context, user *auth.User) SmartHuntPrefs {
	p := defaultSmartHuntPrefs()
	if s.db == nil || s.db.Main == nil {
		return p
	}
	keys := []string{smartHuntPrefsKey(user)}
	if keys[0] != "default" {
		keys = append(keys, "default")
	}
	for _, k := range keys {
		var raw string
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			smartHuntSettingsNS, k,
		).Scan(&raw); err == nil {
			saved := defaultSmartHuntPrefs()
			if json.Unmarshal([]byte(raw), &saved) == nil {
				return normalizeSmartHuntPrefs(saved)
			}
		}
	}
	return p
}

func (s *Server) saveSmartHuntPrefs(ctx context.Context, user *auth.User, p SmartHuntPrefs) (SmartHuntPrefs, error) {
	p = normalizeSmartHuntPrefs(p)
	b, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	key := smartHuntPrefsKey(user)
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
		`, smartHuntSettingsNS, key, string(b), now)
		return err
	})
	return p, err
}

// requestedTMDBKeys returns all TMDB media_type:id pairs that have already been requested
// (pending, approved, or fulfilled — excluding denied requests).
func (s *Server) requestedTMDBKeys(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	if s.db == nil || s.db.Main == nil {
		return out
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT media_type, tmdb_id FROM requests WHERE status != 'denied' AND tmdb_id IS NOT NULL AND tmdb_id > 0",
	)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var mt string
		var tid int64
		if rows.Scan(&mt, &tid) == nil {
			out[fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(mt)), tid)] = true
		}
	}
	return out
}

func (s *Server) handleGetSmartHuntSettings(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	prefs := s.loadSmartHuntPrefs(r.Context(), user)
	writeJSON(w, http.StatusOK, map[string]any{
		"prefs":      prefs,
		"categories": validSmartHuntCategories,
		"genres":     validSmartHuntGenres,
		"countries":  validSmartHuntCountries,
		"languages":  validSmartHuntLanguages,
	})
}

func (s *Server) handlePutSmartHuntSettings(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	cur := s.loadSmartHuntPrefs(r.Context(), user)
	prevDepth := cur.RandomDepth
	prevRand := cur.Randomize
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cur); err != nil {
		writeError(w, http.StatusBadRequest, "invalid Smart Hunt settings")
		return
	}
	// Preserve legacy callers that toggle only `randomize` without sending `random_depth`.
	if cur.RandomDepth == prevDepth && cur.Randomize != prevRand {
		if cur.Randomize {
			cur.RandomDepth = "deep"
		} else {
			cur.RandomDepth = "off"
		}
	}
	saved, err := s.saveSmartHuntPrefs(r.Context(), user, cur)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save Smart Hunt settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prefs": saved})
}

func hasCategory(cats []string, target string) bool {
	for _, c := range cats {
		if c == target {
			return true
		}
	}
	return false
}

func smartHuntBucketReason(cat, genre string) string {
	lbl := smartHuntCategoryLabels[cat]
	if lbl == "" {
		lbl = "Smart Hunt"
	}
	if genre != "" {
		if gl := smartHuntGenreLabels[genre]; gl != "" {
			return gl + " · " + lbl
		}
	}
	return lbl
}

func (s *Server) handleDiscoverSmartHunt(w http.ResponseWriter, r *http.Request) {
	if s.kidAllowlistPage(w, r, "", 1, false) {
		return
	}
	scope := s.currentMediaScope(r.Context())
	if scope == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []metadata.MovieSearchHit{}, "variant": 0})
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	prefs := s.loadSmartHuntPrefs(r.Context(), user)

	variant := 0
	explicitVariant := false
	if rawV := strings.TrimSpace(r.URL.Query().Get("variant")); rawV != "" {
		if n, err := strconv.Atoi(rawV); err == nil && n >= 0 {
			variant = n
			explicitVariant = true
		}
	}
	forceShuffle := r.URL.Query().Get("shuffle") == "1" || strings.EqualFold(r.URL.Query().Get("shuffle"), "true")
	randomize := prefs.Randomize || forceShuffle
	hideOwned := prefs.HideInLibrary || r.URL.Query().Get("hide_owned") == "1" || strings.EqualFold(r.URL.Query().Get("hide_owned"), "true")
	hideRequested := prefs.HideRequested

	owned := s.ownedTMDBKeysForUser(r.Context(), user)
	requested := s.requestedTMDBKeys(r.Context())

	// Build a shuffled/rotated list of non-for_you discovery categories so Smart Hunt varies dynamically.
	discoverCats := make([]string, 0, len(prefs.Categories))
	for _, c := range prefs.Categories {
		if c != "for_you" {
			discoverCats = append(discoverCats, c)
		}
	}
	if randomize && len(discoverCats) > 1 {
		rand.Shuffle(len(discoverCats), func(i, j int) { discoverCats[i], discoverCats[j] = discoverCats[j], discoverCats[i] })
	}

	pickPage := func(maxPage int) int {
		if maxPage <= 1 {
			return 1
		}
		if randomize {
			return 1 + rand.IntN(maxPage)
		}
		if explicitVariant {
			return 1 + (variant % maxPage)
		}
		return 1
	}

	pickGenre := func(idx int) string {
		if len(prefs.Genres) == 0 {
			return ""
		}
		if randomize {
			return prefs.Genres[rand.IntN(len(prefs.Genres))]
		}
		return prefs.Genres[idx%len(prefs.Genres)]
	}

	pickLanguages := func(idx int) []string {
		if len(prefs.Languages) == 0 {
			return nil
		}
		if randomize {
			return []string{prefs.Languages[rand.IntN(len(prefs.Languages))]}
		}
		return []string{prefs.Languages[idx%len(prefs.Languages)]}
	}

	depthMaxPage := func(sortKey string) int {
		switch prefs.RandomDepth {
		case "off":
			return 1
		case "light":
			return 3
		case "wild":
			if sortKey == "newest" {
				return 8
			}
			return 15
		default: // "deep"
			if sortKey == "hidden_gems" || sortKey == "top_rated" {
				return 9
			}
			return 7
		}
	}

	interleaveMedia := func(movies, tv []metadata.MovieSearchHit) []metadata.MovieSearchHit {
		out := make([]metadata.MovieSearchHit, 0, len(movies)+len(tv))
		mi, ti := 0, 0
		for mi < len(movies) || ti < len(tv) {
			switch prefs.MediaBalance {
			case "movies_first":
				for k := 0; k < 2 && mi < len(movies); k++ {
					out = append(out, movies[mi])
					mi++
				}
				if ti < len(tv) {
					out = append(out, tv[ti])
					ti++
				}
			case "tv_first":
				for k := 0; k < 2 && ti < len(tv); k++ {
					out = append(out, tv[ti])
					ti++
				}
				if mi < len(movies) {
					out = append(out, movies[mi])
					mi++
				}
			default:
				if mi < len(movies) {
					out = append(out, movies[mi])
					mi++
				}
				if ti < len(tv) {
					out = append(out, tv[ti])
					ti++
				}
			}
		}
		return out
	}

	var buckets [][]metadata.MovieSearchHit
	var firstErr error
	hasStrictFilters := len(prefs.Genres) > 0 ||
		len(prefs.ExcludeGenres) > 0 ||
		len(prefs.Countries) > 0 ||
		len(prefs.Languages) > 0 ||
		prefs.MinRating > 0 ||
		prefs.MinVotes > 50 ||
		prefs.Era != "" ||
		prefs.MinYear > 0 ||
		prefs.MaxYear > 0

	// 1. Pull watch-history "Because you watched..." picks when "for_you" is enabled.
	if hasCategory(prefs.Categories, "for_you") && user != nil && !hasStrictFilters {
		seeds := s.watchSeedsForUser(r.Context(), user.ID, 6)
		if len(seeds) > 0 {
			if randomize && len(seeds) > 1 {
				rand.Shuffle(len(seeds), func(i, j int) { seeds[i], seeds[j] = seeds[j], seeds[i] })
			}
			recCtx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
			usedSeeds := 0
			for _, sd := range seeds {
				if recCtx.Err() != nil || usedSeeds >= 2 {
					break
				}
				if !matchesMediaScope(scope, sd.MediaType) {
					continue
				}
				usedSeeds++
				hits, err := s.meta.RecommendationsFor(recCtx, sd.MediaType, sd.TMDBID)
				if err != nil || len(hits) == 0 {
					continue
				}
				if randomize && len(hits) > 1 {
					rand.Shuffle(len(hits), func(i, j int) { hits[i], hits[j] = hits[j], hits[i] })
				}
				reason := "Because you watched a similar title"
				if sd.Title != "" {
					reason = "Because you watched " + sd.Title
				}
				list := make([]metadata.MovieSearchHit, 0, 6)
				for _, h := range hits {
					if !matchesMediaScope(scope, h.MediaType) {
						continue
					}
					k := fmt.Sprintf("%s:%d", h.MediaType, h.TMDBID)
					if (hideOwned && owned[k]) || (hideRequested && requested[k]) || (h.MediaType == sd.MediaType && h.TMDBID == sd.TMDBID) {
						continue
					}
					h.BecauseTitle = sd.Title
					h.BecauseTMDBID = sd.TMDBID
					h.Reason = reason
					list = append(list, h)
					if len(list) >= 6 {
						break
					}
				}
				if len(list) > 0 {
					buckets = append(buckets, list)
				}
			}
			cancel()
		}
	}

	// 2. Pull up to 3–4 varied category buckets from TMDB (respecting media_scope, countries, languages, genres, rating, votes, year/era, randomization).
	targetCount := prefs.ItemCount
	if targetCount < 12 {
		targetCount = 24
	}
	maxBuckets := 3
	if targetCount >= 32 {
		maxBuckets = 4
	}
	if len(discoverCats) < maxBuckets {
		maxBuckets = len(discoverCats)
	}
	fetchCtx, cancelFetch := context.WithTimeout(r.Context(), 5000*time.Millisecond)
	defer cancelFetch()

	for i := 0; i < maxBuckets && fetchCtx.Err() == nil; i++ {
		cat := discoverCats[i]
		g := pickGenre(i)
		langs := pickLanguages(i)
		reason := smartHuntBucketReason(cat, g)
		var catHits []metadata.MovieSearchHit

		if cat == "trending" && !hasStrictFilters {
			maxP := depthMaxPage("trending")
			if maxP > 5 {
				maxP = 5
			}
			page := pickPage(maxP)
			hits, _, err := s.meta.TrendingThisWeekPage(fetchCtx, page)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			catHits = filterByMediaScope(scope, hits)
		} else {
			sortKey := cat
			if sortKey == "trending" {
				sortKey = "popular"
			}
			maxP := depthMaxPage(sortKey)
			f := metadata.DiscoverFilter{
				Page:          pickPage(maxP),
				Sort:          sortKey,
				Genre:         g,
				ExcludeGenres: prefs.ExcludeGenres,
				Countries:     prefs.Countries,
				Languages:     langs,
				MinRating:     prefs.MinRating,
				MinVotes:      prefs.MinVotes,
				Era:           prefs.Era,
				MinYear:       prefs.MinYear,
				MaxYear:       prefs.MaxYear,
			}
			var movieHits, tvHits []metadata.MovieSearchHit
			if scope == "both" || scope == "movies" {
				if mh, _, err := s.meta.DiscoverMoviesPage(fetchCtx, f); err == nil {
					movieHits = mh
				} else if firstErr == nil {
					firstErr = err
				}
			}
			if scope == "both" || scope == "tv" {
				if th, _, err := s.meta.DiscoverTVPage(fetchCtx, f); err == nil {
					tvHits = th
				} else if firstErr == nil {
					firstErr = err
				}
			}
			catHits = interleaveMedia(movieHits, tvHits)
		}

		for j := range catHits {
			if catHits[j].Reason == "" {
				catHits[j].Reason = reason
			}
		}
		if randomize && len(catHits) > 1 {
			rand.Shuffle(len(catHits), func(a, b int) { catHits[a], catHits[b] = catHits[b], catHits[a] })
		}
		if len(catHits) > 0 {
			buckets = append(buckets, catHits)
		}
	}

	// Fallback to classic SmartHuntVariant only when no strict filters are narrowing the catalog.
	if len(buckets) == 0 && !hasStrictFilters {
		v := variant
		if randomize {
			v = rand.IntN(5)
		}
		base, baseErr := s.meta.SmartHuntVariant(r.Context(), v)
		if baseErr != nil && firstErr == nil {
			firstErr = baseErr
		}
		if len(base) > 0 {
			buckets = append(buckets, filterByMediaScope(scope, base))
		}
	}

	if len(buckets) == 0 && firstErr != nil {
		writeError(w, http.StatusBadGateway, firstErr.Error())
		return
	}

	// Round-robin interleave across buckets, deduplicating and excluding owned/requested titles.
	seen := map[string]bool{}
	collectCap := targetCount + 12
	merged := make([]metadata.MovieSearchHit, 0, collectCap)
	excludedOwned := 0
	excludedRequested := 0

	push := func(h metadata.MovieSearchHit) {
		if !matchesMediaScope(scope, h.MediaType) {
			return
		}
		if prefs.MinRating > 0 && h.Rating > 0 && h.Rating < prefs.MinRating {
			return
		}
		if prefs.MinYear > 0 && h.Year > 0 && h.Year < prefs.MinYear {
			return
		}
		if prefs.MaxYear > 0 && h.Year > 0 && h.Year > prefs.MaxYear {
			return
		}
		k := fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(h.MediaType)), h.TMDBID)
		if seen[k] {
			return
		}
		seen[k] = true
		if hideRequested && requested[k] {
			excludedRequested++
			return
		}
		if hideOwned && owned[k] {
			excludedOwned++
			return
		}
		merged = append(merged, h)
	}

	maxDepth := 0
	for _, b := range buckets {
		if len(b) > maxDepth {
			maxDepth = len(b)
		}
	}
	for round := 0; round < maxDepth && len(merged) < collectCap; round++ {
		for _, b := range buckets {
			if round < len(b) {
				push(b[round])
			}
		}
	}

	out := s.filterBlacklisted(r, merged)
	if len(out) > targetCount {
		out = out[:targetCount]
	}
	s.decorateHitsWithLibraryStatus(r.Context(), user, out)
	writeJSON(w, http.StatusOK, map[string]any{
		"items":              out,
		"variant":            variant,
		"prefs":              prefs,
		"excluded_owned":     excludedOwned,
		"excluded_requested": excludedRequested,
	})
}
