package metadata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

const (
	defaultTMDBReadKey = "9265b0bd0cd1962f7f3225989fcd7192"
	tmdbAPIBase        = "https://api.themoviedb.org/3"
	maxTMDBBodyBytes   = 2 << 20 // 2 MiB hard response cap
)

var tmdbImagePathRe = regexp.MustCompile(`^/[A-Za-z0-9._-]+$`)

func tmdbImageURL(size, relPath string) string {
	if len(relPath) == 0 || len(relPath) > 256 || strings.Contains(relPath, "..") || !tmdbImagePathRe.MatchString(relPath) {
		return ""
	}
	return "https://image.tmdb.org/t/p/" + size + relPath
}

type langCtxKey struct{}

var allowedLocales = map[string]string{
	"en":      "en-US",
	"en-us":   "en-US",
	"es":      "es-ES",
	"es-es":   "es-ES",
	"fr":      "fr-FR",
	"fr-fr":   "fr-FR",
	"de":      "de-DE",
	"de-de":   "de-DE",
	"pt":      "pt-BR",
	"pt-br":   "pt-BR",
	"pt-pt":   "pt-PT",
	"it":      "it-IT",
	"it-it":   "it-IT",
	"nl":      "nl-NL",
	"nl-nl":   "nl-NL",
	"ja":      "ja-JP",
	"ja-jp":   "ja-JP",
	"zh":      "zh-CN",
	"zh-cn":   "zh-CN",
	"zh-hans": "zh-CN",
	"zh-tw":   "zh-TW",
	"zh-hk":   "zh-TW",
	"zh-hant": "zh-TW",
	"ru":      "ru-RU",
	"ru-ru":   "ru-RU",
	"pl":      "pl-PL",
	"pl-pl":   "pl-PL",
	"ko":      "ko-KR",
	"ko-kr":   "ko-KR",
	"tr":      "tr-TR",
	"tr-tr":   "tr-TR",
	"sv":      "sv-SE",
	"sv-se":   "sv-SE",
	"cs":      "cs-CZ",
	"cs-cz":   "cs-CZ",
	"uk":      "uk-UA",
	"uk-ua":   "uk-UA",
	"hu":      "hu-HU",
	"hu-hu":   "hu-HU",
}

// TMDBLocale maps a Vibarr UI language code to a validated TMDB locale string (defaulting to en-US).
func TMDBLocale(raw string) string {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "_", "-")
	if loc, ok := allowedLocales[key]; ok {
		return loc
	}
	return "en-US"
}

// WithLanguage attaches a validated TMDB locale to ctx so discovery/search calls return localized titles & synopses.
func WithLanguage(ctx context.Context, raw string) context.Context {
	return context.WithValue(ctx, langCtxKey{}, TMDBLocale(raw))
}

func languageFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(langCtxKey{}).(string); ok && v != "" {
		return v
	}
	return "en-US"
}

var (
	ErrTMDBUnavailable = errors.New("TMDB is unreachable")
	ErrTMDBAuth        = errors.New("TMDB rejected the API key")
	ErrTMDBNotFound    = errors.New("TMDB title not found")
	ErrTMDBRateLimited = errors.New("TMDB rate limit exceeded")
	// ErrSearchTooLong is returned, without contacting TMDB, for search text no title could match.
	ErrSearchTooLong = errors.New("search text is too long")
)

// maxSearchQueryRunes is far above the longest real title and well below what TMDB accepts in a URL.
const maxSearchQueryRunes = 200

// SafePosterURL validates a poster URL, allowing only canonical TMDB CDN image paths.
func SafePosterURL(raw string) string {
	return db.SafePosterURL(raw)
}

func classifyTMDBError(err error, status int) error {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ErrTMDBUnavailable
		}
		// Never wrap *url.Error or raw net errors that could contain api_key query params.
		return ErrTMDBUnavailable
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrTMDBAuth
	case http.StatusNotFound:
		return ErrTMDBNotFound
	case http.StatusTooManyRequests:
		return ErrTMDBRateLimited
	default:
		if status < 200 || status >= 300 {
			return fmt.Errorf("%w (HTTP %d)", ErrTMDBUnavailable, status)
		}
		return nil
	}
}

func decodeCappedJSON(r io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r, maxTMDBBodyBytes+1))
	if err != nil {
		return ErrTMDBUnavailable
	}
	if len(raw) > maxTMDBBodyBytes {
		return ErrTMDBUnavailable
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return ErrTMDBUnavailable
	}
	return nil
}

type MovieSearchHit struct {
	TMDBID        int64   `json:"tmdb_id"`
	MediaType     string  `json:"media_type"` // "movie" | "tv"
	Title         string  `json:"title"`
	Year          int     `json:"year"`
	Rating        float64 `json:"rating"`
	Overview      string  `json:"overview"`
	PosterURL     string  `json:"poster_url"`
	BackdropURL   string  `json:"backdrop_url"`
	BecauseTitle  string  `json:"because_title,omitempty"`
	BecauseTMDBID int64   `json:"because_tmdb_id,omitempty"`
	Reason        string  `json:"reason,omitempty"`
	RequestStatus string  `json:"request_status,omitempty"`
	TitleID       int64   `json:"title_id,omitempty"`
	Playable      bool    `json:"playable,omitempty"`
}

// MaxDiscoverPage caps discovery pagination to keep TMDB calls and cache size bounded.
const MaxDiscoverPage = 50

// ClampDiscoverPage bounds a requested discovery page into [1, MaxDiscoverPage].
func ClampDiscoverPage(page int) int {
	if page < 1 {
		return 1
	}
	if page > MaxDiscoverPage {
		return MaxDiscoverPage
	}
	return page
}

// DiscoverFilter holds optional user discovery preferences (all validated against strict allowlists).
type DiscoverFilter struct {
	Page          int
	Sort          string   // "" | popular | top_rated | newest | hidden_gems
	Genre         string   // "" | action | comedy | drama | scifi | thriller | horror | animation | documentary | crime | fantasy | mystery | family | romance
	ExcludeGenres []string // optional genres to omit via without_genres
	Countries     []string // optional ISO-3166-1 origin countries via with_origin_country
	Languages     []string // optional ISO-639-1 original languages via with_original_language
	MinRating     float64  // 0..9
	MinVotes      int      // 0..10000
	Era           string   // "" | 2020s | 2010s | 2000s | 1990s | classics
	MinYear       int      // optional explicit start year (1950..2035)
	MaxYear       int      // optional explicit end year (1950..2035)
}

var (
	movieGenreIDs = map[string]string{
		"action": "28", "comedy": "35", "drama": "18", "scifi": "878",
		"thriller": "53", "horror": "27", "animation": "16", "documentary": "99",
		"crime": "80", "fantasy": "14", "mystery": "9648", "family": "10751", "romance": "10749",
	}
	tvGenreIDs = map[string]string{
		"action": "10759", "comedy": "35", "drama": "18", "scifi": "10765",
		"thriller": "9648", "horror": "9648", "animation": "16", "documentary": "99",
		"crime": "80", "fantasy": "10765", "mystery": "9648", "family": "10751", "romance": "10749",
	}
	validDiscoverCountries = map[string]bool{
		"US": true, "GB": true, "CA": true, "AU": true, "JP": true, "KR": true,
		"FR": true, "DE": true, "ES": true, "IT": true, "IN": true, "MX": true,
		"BR": true, "SE": true, "NO": true, "DK": true, "NL": true, "IE": true,
		"NZ": true, "HK": true, "TW": true,
	}
	validDiscoverLanguages = map[string]bool{
		"en": true, "ja": true, "ko": true, "es": true, "fr": true, "de": true,
		"it": true, "pt": true, "hi": true, "sv": true, "no": true, "da": true,
		"nl": true, "zh": true,
	}
)

func normalizeDiscoverFilter(f DiscoverFilter) DiscoverFilter {
	f.Page = ClampDiscoverPage(f.Page)
	switch strings.ToLower(strings.TrimSpace(f.Sort)) {
	case "top_rated", "newest", "hidden_gems":
		f.Sort = strings.ToLower(strings.TrimSpace(f.Sort))
	default:
		f.Sort = "popular"
	}
	g := strings.ToLower(strings.TrimSpace(f.Genre))
	if _, ok := movieGenreIDs[g]; ok {
		f.Genre = g
	} else {
		f.Genre = ""
	}

	if len(f.ExcludeGenres) > 0 {
		seen := map[string]bool{}
		out := make([]string, 0, len(f.ExcludeGenres))
		for _, raw := range f.ExcludeGenres {
			eg := strings.ToLower(strings.TrimSpace(raw))
			if eg == "" || eg == f.Genre || seen[eg] {
				continue
			}
			if _, ok := movieGenreIDs[eg]; ok {
				seen[eg] = true
				out = append(out, eg)
			}
		}
		sort.Strings(out)
		f.ExcludeGenres = out
	} else {
		f.ExcludeGenres = nil
	}

	if len(f.Countries) > 0 {
		seen := map[string]bool{}
		out := make([]string, 0, len(f.Countries))
		for _, raw := range f.Countries {
			cc := strings.ToUpper(strings.TrimSpace(raw))
			if validDiscoverCountries[cc] && !seen[cc] {
				seen[cc] = true
				out = append(out, cc)
			}
		}
		sort.Strings(out)
		f.Countries = out
	} else {
		f.Countries = nil
	}

	if len(f.Languages) > 0 {
		seen := map[string]bool{}
		out := make([]string, 0, len(f.Languages))
		for _, raw := range f.Languages {
			lc := strings.ToLower(strings.TrimSpace(raw))
			if validDiscoverLanguages[lc] && !seen[lc] {
				seen[lc] = true
				out = append(out, lc)
			}
		}
		sort.Strings(out)
		f.Languages = out
	} else {
		f.Languages = nil
	}

	if f.MinRating < 0 {
		f.MinRating = 0
	} else if f.MinRating > 9 {
		f.MinRating = 9
	}
	if f.MinVotes < 0 {
		f.MinVotes = 0
	} else if f.MinVotes > 10000 {
		f.MinVotes = 10000
	}
	switch strings.ToLower(strings.TrimSpace(f.Era)) {
	case "2020s", "2010s", "2000s", "1990s", "classics":
		f.Era = strings.ToLower(strings.TrimSpace(f.Era))
	default:
		f.Era = ""
	}
	if f.MinYear != 0 {
		if f.MinYear < 1950 {
			f.MinYear = 1950
		} else if f.MinYear > 2035 {
			f.MinYear = 2035
		}
	}
	if f.MaxYear != 0 {
		if f.MaxYear < 1950 {
			f.MaxYear = 1950
		} else if f.MaxYear > 2035 {
			f.MaxYear = 2035
		}
	}
	if f.MinYear > 0 && f.MaxYear > 0 && f.MinYear > f.MaxYear {
		f.MinYear, f.MaxYear = f.MaxYear, f.MinYear
	}
	return f
}

func (f DiscoverFilter) isDefaultPopular() bool {
	return f.Sort == "popular" &&
		f.Genre == "" &&
		len(f.ExcludeGenres) == 0 &&
		len(f.Countries) == 0 &&
		len(f.Languages) == 0 &&
		f.MinRating == 0 &&
		f.MinVotes == 0 &&
		f.Era == "" &&
		f.MinYear == 0 &&
		f.MaxYear == 0
}

func (f DiscoverFilter) cacheSignature() string {
	return fmt.Sprintf(
		"%s:%s:%s:%s:%s:%.1f:%d:%s:%d-%d:p%d",
		f.Sort,
		f.Genre,
		strings.Join(f.ExcludeGenres, ","),
		strings.Join(f.Countries, ","),
		strings.Join(f.Languages, ","),
		f.MinRating,
		f.MinVotes,
		f.Era,
		f.MinYear,
		f.MaxYear,
		f.Page,
	)
}

func buildTMDBDiscoverPath(mediaType string, f DiscoverFilter, now time.Time) string {
	q := url.Values{}
	q.Set("page", strconv.Itoa(f.Page))
	dateField := "primary_release_date"
	genreMap := movieGenreIDs
	if mediaType == "tv" {
		dateField = "first_air_date"
		genreMap = tvGenreIDs
	} else if len(f.Countries) == 0 {
		q.Set("region", "US")
	} else if len(f.Countries) == 1 {
		q.Set("region", f.Countries[0])
	}
	today := now.UTC().Format("2006-01-02")
	switch f.Sort {
	case "top_rated":
		q.Set("sort_by", "vote_average.desc")
		q.Set("vote_count.gte", "250")
	case "newest":
		q.Set("sort_by", dateField+".desc")
		q.Set(dateField+".lte", today)
		q.Set("vote_count.gte", "25")
	case "hidden_gems":
		q.Set("sort_by", "vote_average.desc")
		q.Set("vote_count.gte", "50")
		q.Set("vote_count.lte", "1500")
		if f.MinRating < 7.0 {
			q.Set("vote_average.gte", "7.0")
		}
	default:
		q.Set("sort_by", "popularity.desc")
		q.Set("vote_count.gte", "20")
	}
	if f.MinVotes > 0 {
		q.Set("vote_count.gte", strconv.Itoa(f.MinVotes))
		if f.Sort == "hidden_gems" && f.MinVotes >= 1500 {
			q.Del("vote_count.lte")
		}
	}
	incID := ""
	if f.Genre != "" {
		if gid, ok := genreMap[f.Genre]; ok {
			incID = gid
			q.Set("with_genres", gid)
		}
	}
	if len(f.ExcludeGenres) > 0 {
		seenID := map[string]bool{}
		exIDs := make([]string, 0, len(f.ExcludeGenres))
		for _, eg := range f.ExcludeGenres {
			gid, ok := genreMap[eg]
			if !ok || gid == incID || seenID[gid] {
				continue
			}
			seenID[gid] = true
			exIDs = append(exIDs, gid)
		}
		if len(exIDs) > 0 {
			q.Set("without_genres", strings.Join(exIDs, ","))
		}
	}
	if len(f.Countries) > 0 {
		q.Set("with_origin_country", strings.Join(f.Countries, "|"))
	}
	if len(f.Languages) > 0 {
		q.Set("with_original_language", f.Languages[0])
	}
	if f.MinRating > 0 {
		q.Set("vote_average.gte", fmt.Sprintf("%.1f", f.MinRating))
	}
	if f.MinYear > 0 || f.MaxYear > 0 {
		if f.MinYear > 0 {
			q.Set(dateField+".gte", fmt.Sprintf("%04d-01-01", f.MinYear))
		}
		if f.MaxYear > 0 {
			maxDate := fmt.Sprintf("%04d-12-31", f.MaxYear)
			if f.Sort == "newest" && maxDate > today {
				maxDate = today
			}
			q.Set(dateField+".lte", maxDate)
		}
	} else {
		switch f.Era {
		case "2020s":
			q.Set(dateField+".gte", "2020-01-01")
			q.Set(dateField+".lte", today)
		case "2010s":
			q.Set(dateField+".gte", "2010-01-01")
			q.Set(dateField+".lte", "2019-12-31")
		case "2000s":
			q.Set(dateField+".gte", "2000-01-01")
			q.Set(dateField+".lte", "2009-12-31")
		case "1990s":
			q.Set(dateField+".gte", "1990-01-01")
			q.Set(dateField+".lte", "1999-12-31")
		case "classics":
			q.Set(dateField+".lte", "1989-12-31")
		}
	}
	return fmt.Sprintf("/discover/%s?%s", mediaType, q.Encode())
}

type cacheEntry struct {
	hits      []MovieSearchHit
	hasMore   bool
	expiresAt time.Time
}

type backdropCache struct {
	images    []string
	expiresAt time.Time
}

// Client provides cached, rate-limited TMDB lookups logged to Vibarr's Network Ledger.
type Client struct {
	db            *db.Manager
	ledger        *movies.Service
	http          *http.Client
	mu            sync.Mutex
	cacheGen      uint64
	cache         map[string]cacheEntry
	tvDetailCache map[int64]tvDetailCacheEntry
	tvSeasonCache map[string]tvSeasonCacheEntry
	backdrops     backdropCache
	backdropMu    sync.Mutex // one backdrop refresh at a time; concurrent callers share its result
	lastCall      time.Time
}

func NewClient(dbm *db.Manager, ledger *movies.Service) *Client {
	return &Client{
		db:     dbm,
		ledger: ledger,
		http: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		cache:         make(map[string]cacheEntry),
		tvDetailCache: make(map[int64]tvDetailCacheEntry),
		tvSeasonCache: make(map[string]tvSeasonCacheEntry),
	}
}

func (c *Client) SetTMDBKey(ctx context.Context, apiKey string) error {
	saved := false
	if err := c.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var err error
		saved, err = c.SaveTMDBKeyTx(ctx, tx, apiKey)
		return err
	}); err != nil {
		return err
	}
	if saved {
		c.ResetCaches(ctx)
	}
	return nil
}

// SaveTMDBKeyTx stores apiKey inside tx so it commits together with the caller's other writes.
// An empty key or the redacted placeholder writes nothing and reports false. Call ResetCaches
// once the transaction has committed.
func (c *Client) SaveTMDBKeyTx(ctx context.Context, tx *sql.Tx, apiKey string) (bool, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" || strings.Trim(apiKey, "•*") == "" {
		return false, nil // never overwrite stored key with redacted placeholder
	}
	raw, _ := json.Marshal(c.db.EncryptSecret("metadata.tmdb_api_key", apiKey))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := tx.ExecContext(
		ctx,
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('metadata', 'tmdb_api_key', ?, ?) "+
			"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
		string(raw), now,
	)
	return err == nil, err
}

// ResetCaches drops cached responses, including negative-cached auth or offline failures, so a
// new key takes effect immediately.
func (c *Client) ResetCaches(ctx context.Context) {
	c.clearPersistentCache(ctx)
	c.mu.Lock()
	c.cacheGen++
	clear(c.cache)
	clear(c.tvDetailCache)
	clear(c.tvSeasonCache)
	c.backdrops = backdropCache{}
	c.mu.Unlock()
}

func (c *Client) HasTMDBKey(ctx context.Context) bool {
	k, _ := c.getCustomTMDBKey(ctx)
	return k != ""
}

func (c *Client) getCustomTMDBKey(ctx context.Context) (string, error) {
	if c.db == nil || c.db.Main == nil {
		return "", nil
	}
	var raw string
	err := c.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'metadata' AND key = 'tmdb_api_key'",
	).Scan(&raw)
	if err != nil {
		return "", err
	}
	var key string
	_ = json.Unmarshal([]byte(raw), &key)
	key = c.db.MustDecryptSecret("metadata.tmdb_api_key", key)
	return strings.TrimSpace(key), nil
}

func (c *Client) effectiveKey(ctx context.Context) string {
	if k, err := c.getCustomTMDBKey(ctx); err == nil && k != "" {
		return k
	}
	return defaultTMDBReadKey
}

var ErrRateLimited = errors.New("metadata rate limit saturated; retry shortly")

func (c *Client) rateLimit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const maxRateLimitWait = 3 * time.Second
	c.mu.Lock()
	prev := c.lastCall
	now := time.Now()
	slot := prev.Add(200 * time.Millisecond)
	if now.After(slot) {
		slot = now
	}
	wait := slot.Sub(now)
	if wait > maxRateLimitWait {
		c.mu.Unlock()
		return ErrRateLimited
	}
	c.lastCall = slot
	c.mu.Unlock()

	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			c.mu.Lock()
			if c.lastCall.Equal(slot) {
				c.lastCall = prev
			}
			c.mu.Unlock()
			return ctx.Err()
		}
	}
	return nil
}

func (c *Client) fetchTMDBList(ctx context.Context, pathWithQuery, purpose, forcedType string, requirePoster bool) ([]MovieSearchHit, error) {
	hits, _, err := c.fetchTMDBListPage(ctx, pathWithQuery, purpose, forcedType, requirePoster)
	return hits, err
}

func (c *Client) fetchTMDBListPage(ctx context.Context, pathWithQuery, purpose, forcedType string, requirePoster bool) ([]MovieSearchHit, int, error) {
	if err := c.rateLimit(ctx); err != nil {
		return nil, 0, err
	}
	apiKey := c.effectiveKey(ctx)
	if c.ledger != nil {
		_ = c.ledger.RecordOutboundHost(ctx, "api.themoviedb.org", purpose)
	}
	sep := "?"
	if strings.Contains(pathWithQuery, "?") {
		sep = "&"
	}
	lang := languageFromContext(ctx)
	endpoint := fmt.Sprintf("%s%s%sapi_key=%s&language=%s&include_adult=false",
		tmdbAPIBase, pathWithQuery, sep, url.QueryEscape(apiKey), url.QueryEscape(lang))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, ErrTMDBUnavailable
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, classifyTMDBError(err, 0)
	}
	defer resp.Body.Close()
	if cerr := classifyTMDBError(nil, resp.StatusCode); cerr != nil {
		return nil, 0, cerr
	}

	var payload struct {
		TotalPages int `json:"total_pages"`
		Results    []struct {
			ID           int64   `json:"id"`
			MediaType    string  `json:"media_type"`
			Title        string  `json:"title"`
			Name         string  `json:"name"`
			ReleaseDate  string  `json:"release_date"`
			FirstAirDate string  `json:"first_air_date"`
			VoteAverage  float64 `json:"vote_average"`
			Overview     string  `json:"overview"`
			PosterPath   string  `json:"poster_path"`
			BackdropPath string  `json:"backdrop_path"`
		} `json:"results"`
	}
	if err := decodeCappedJSON(resp.Body, &payload); err != nil {
		return nil, 0, err
	}

	hits := make([]MovieSearchHit, 0, len(payload.Results))
	for _, r := range payload.Results {
		mtype := forcedType
		if mtype == "" {
			mtype = r.MediaType
		}
		if mtype != "movie" && mtype != "tv" {
			continue
		}
		title := r.Title
		dateStr := r.ReleaseDate
		if title == "" {
			title = r.Name
		}
		if dateStr == "" {
			dateStr = r.FirstAirDate
		}
		poster := tmdbImageURL("w342", r.PosterPath)
		if title == "" || (requirePoster && poster == "") {
			continue
		}
		yr := 0
		if len(dateStr) >= 4 {
			yr, _ = strconv.Atoi(dateStr[:4])
		}
		backdrop := tmdbImageURL("w1280", r.BackdropPath)
		hits = append(hits, MovieSearchHit{
			TMDBID:      r.ID,
			MediaType:   mtype,
			Title:       title,
			Year:        yr,
			Rating:      float64(int(r.VoteAverage*10+0.5)) / 10,
			Overview:    r.Overview,
			PosterURL:   poster,
			BackdropURL: backdrop,
		})
	}
	return hits, payload.TotalPages, nil
}

// TrendingBackdrops returns cached w1280 cinematic backdrops for Setup & Login screens.
func (c *Client) TrendingBackdrops(ctx context.Context) []string {
	// This list is served to anonymous visitors of the setup/login screen, so a burst of them must
	// not each start a refresh (every upstream call also takes a slot in the shared rate limiter).
	c.backdropMu.Lock()
	defer c.backdropMu.Unlock()
	c.mu.Lock()
	if time.Now().Before(c.backdrops.expiresAt) {
		out := append([]string(nil), c.backdrops.images...)
		c.mu.Unlock()
		return out
	}
	c.mu.Unlock()
	// The result is shared, so a visitor who disconnects must not abort the refresh for everyone.
	ctx = context.WithoutCancel(ctx)

	seen := map[string]bool{}
	var urls []string
	addFrom := func(hits []MovieSearchHit) {
		for _, h := range hits {
			if h.BackdropURL != "" && !seen[h.BackdropURL] {
				seen[h.BackdropURL] = true
				urls = append(urls, h.BackdropURL)
			}
		}
	}
	if m, err := c.fetchTMDBList(ctx, "/trending/movie/week?page=1", "TMDB setup backdrops", "movie", true); err == nil {
		addFrom(m)
	}
	if tv, err := c.fetchTMDBList(ctx, "/trending/tv/week?page=1", "TMDB setup backdrops", "tv", true); err == nil {
		addFrom(tv)
	}
	if len(urls) > 40 {
		urls = urls[:40]
	}

	// A failed or empty refresh is remembered briefly instead of being retried on every request.
	ttl := 60 * time.Minute
	if len(urls) == 0 {
		ttl = time.Minute
	}
	c.mu.Lock()
	c.backdrops = backdropCache{images: urls, expiresAt: time.Now().Add(ttl)}
	c.mu.Unlock()
	return urls
}

// SmartHunt blends trending movies, trending TV, and popular hits into one curated carousel.
func (c *Client) SmartHunt(ctx context.Context) ([]MovieSearchHit, error) {
	return c.SmartHuntVariant(ctx, 0)
}

// SmartHuntVariant blends trending, popular, and top-rated picks rotated by variant (0..4) for user variety.
func (c *Client) SmartHuntVariant(ctx context.Context, variant int) ([]MovieSearchHit, error) {
	if variant < 0 {
		variant = 0
	}
	variant = variant % 5
	lang := languageFromContext(ctx)
	cacheKey := fmt.Sprintf("%s:__smart_hunt__:v%d", lang, variant)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}

	page := variant + 1
	moviesList, err1 := c.fetchTMDBList(ctx, fmt.Sprintf("/trending/movie/week?page=%d", page), "TMDB Smart Hunt", "movie", true)
	tvList, err2 := c.fetchTMDBList(ctx, fmt.Sprintf("/trending/tv/week?page=%d", page), "TMDB Smart Hunt", "tv", true)
	extraPath := fmt.Sprintf("/movie/popular?page=%d&region=US", page)
	if variant%2 == 1 {
		extraPath = fmt.Sprintf("/movie/top_rated?page=%d&region=US", page)
	}
	popMovies, err3 := c.fetchTMDBList(ctx, extraPath, "TMDB Smart Hunt", "movie", true)

	seen := map[string]bool{}
	blended := make([]MovieSearchHit, 0, 28)
	push := func(h MovieSearchHit) {
		key := fmt.Sprintf("%s:%d", h.MediaType, h.TMDBID)
		if !seen[key] {
			seen[key] = true
			blended = append(blended, h)
		}
	}
	maxLen := len(moviesList)
	if len(tvList) > maxLen {
		maxLen = len(tvList)
	}
	for i := 0; i < maxLen && len(blended) < 24; i++ {
		if i < len(moviesList) {
			push(moviesList[i])
		}
		if i < len(tvList) {
			push(tvList[i])
		}
	}
	for _, h := range popMovies {
		if len(blended) >= 28 {
			break
		}
		push(h)
	}

	// Never cache an empty carousel for 20 minutes when TMDB was temporarily unreachable.
	if len(blended) == 0 {
		for _, err := range []error{err1, err2, err3} {
			if err != nil {
				return nil, err
			}
		}
		return blended, nil
	}

	c.putSearchCache(ctx, cacheKey, blended, false, 20*time.Minute)
	return blended, nil
}

// TrendingThisWeekPage returns one cached page of trending movies & TV shows.
func (c *Client) TrendingThisWeekPage(ctx context.Context, page int) ([]MovieSearchHit, bool, error) {
	page = ClampDiscoverPage(page)
	cacheKey := fmt.Sprintf("%s:__trending__:p%d", languageFromContext(ctx), page)
	if hits, hasMore, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, hasMore, nil
	}

	hits, totalPages, err := c.fetchTMDBListPage(ctx, fmt.Sprintf("/trending/all/week?page=%d", page), "TMDB Trending This Week", "", true)
	if err != nil {
		return nil, false, err
	}
	hasMore := page < MaxDiscoverPage && ((totalPages > 0 && page < totalPages) || (totalPages == 0 && len(hits) > 0))
	c.putSearchCache(ctx, cacheKey, hits, hasMore, 20*time.Minute)
	return hits, hasMore, nil
}

// PopularMovies returns page 1 of popular movies for Requests -> Movies discovery grid.
func (c *Client) PopularMovies(ctx context.Context) ([]MovieSearchHit, error) {
	hits, _, err := c.PopularMoviesPage(ctx, 1)
	return hits, err
}

// PopularMoviesPage returns one cached page of popular movies.
func (c *Client) PopularMoviesPage(ctx context.Context, page int) ([]MovieSearchHit, bool, error) {
	return c.DiscoverMoviesPage(ctx, DiscoverFilter{Page: page, Sort: "popular"})
}

// DiscoverMoviesPage returns one cached page of movies filtered and sorted by user preferences.
func (c *Client) DiscoverMoviesPage(ctx context.Context, filter DiscoverFilter) ([]MovieSearchHit, bool, error) {
	f := normalizeDiscoverFilter(filter)
	cacheKey := fmt.Sprintf("%s:__disc_movies__:%s", languageFromContext(ctx), f.cacheSignature())
	if hits, hasMore, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, hasMore, nil
	}

	path := fmt.Sprintf("/movie/popular?page=%d&region=US", f.Page)
	if !f.isDefaultPopular() {
		path = buildTMDBDiscoverPath("movie", f, time.Now())
	}
	hits, totalPages, err := c.fetchTMDBListPage(ctx, path, "TMDB Discover Movies", "movie", true)
	if err != nil {
		return nil, false, err
	}
	hasMore := f.Page < MaxDiscoverPage && ((totalPages > 0 && f.Page < totalPages) || (totalPages == 0 && len(hits) > 0))
	c.putSearchCache(ctx, cacheKey, hits, hasMore, 20*time.Minute)
	return hits, hasMore, nil
}

// PopularTVPage returns one cached page of popular TV series.
func (c *Client) PopularTVPage(ctx context.Context, page int) ([]MovieSearchHit, bool, error) {
	return c.DiscoverTVPage(ctx, DiscoverFilter{Page: page, Sort: "popular"})
}

// DiscoverTVPage returns one cached page of TV series filtered and sorted by user preferences.
func (c *Client) DiscoverTVPage(ctx context.Context, filter DiscoverFilter) ([]MovieSearchHit, bool, error) {
	f := normalizeDiscoverFilter(filter)
	cacheKey := fmt.Sprintf("%s:__disc_tv__:%s", languageFromContext(ctx), f.cacheSignature())
	if hits, hasMore, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, hasMore, nil
	}

	path := fmt.Sprintf("/tv/popular?page=%d", f.Page)
	if !f.isDefaultPopular() {
		path = buildTMDBDiscoverPath("tv", f, time.Now())
	}
	hits, totalPages, err := c.fetchTMDBListPage(ctx, path, "TMDB Discover TV", "tv", true)
	if err != nil {
		return nil, false, err
	}
	hasMore := f.Page < MaxDiscoverPage && ((totalPages > 0 && f.Page < totalPages) || (totalPages == 0 && len(hits) > 0))
	c.putSearchCache(ctx, cacheKey, hits, hasMore, 20*time.Minute)
	return hits, hasMore, nil
}

// SearchMulti searches both movies and TV shows live from Home or Discover.
func (c *Client) SearchMulti(ctx context.Context, query string) ([]MovieSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []MovieSearchHit{}, nil
	}
	if utf8.RuneCountInString(query) > maxSearchQueryRunes {
		return nil, ErrSearchTooLong
	}
	cacheKey := languageFromContext(ctx) + ":multi:" + strings.ToLower(query)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}

	hits, err := c.fetchTMDBList(ctx, "/search/multi?query="+url.QueryEscape(query), "TMDB multi search", "", false)
	if err != nil {
		return nil, err
	}
	if len(hits) > 16 {
		hits = hits[:16]
	}
	c.putSearchCache(ctx, cacheKey, hits, false, 10*time.Minute)
	return hits, nil
}

func (c *Client) SearchMovies(ctx context.Context, query string) ([]MovieSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []MovieSearchHit{}, nil
	}
	if utf8.RuneCountInString(query) > maxSearchQueryRunes {
		return nil, ErrSearchTooLong
	}
	cacheKey := languageFromContext(ctx) + ":movie:" + strings.ToLower(query)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}

	hits, err := c.fetchTMDBList(ctx, "/search/movie?query="+url.QueryEscape(query), "TMDB movie search", "movie", false)
	if err != nil {
		return nil, err
	}
	if len(hits) > 12 {
		hits = hits[:12]
	}
	c.putSearchCache(ctx, cacheKey, hits, false, 15*time.Minute)
	return hits, nil
}

// SearchMovieYear searches TMDB movies optionally filtered by release year.
func (c *Client) SearchMovieYear(ctx context.Context, query string, year int) ([]MovieSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []MovieSearchHit{}, nil
	}
	if utf8.RuneCountInString(query) > maxSearchQueryRunes {
		return nil, ErrSearchTooLong
	}
	cacheKey := fmt.Sprintf("%s:movie_year:%s:%d", languageFromContext(ctx), strings.ToLower(query), year)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}

	path := "/search/movie?query=" + url.QueryEscape(query)
	if year >= 1900 && year <= 2099 {
		path += "&year=" + strconv.Itoa(year)
	}
	hits, err := c.fetchTMDBList(ctx, path, "TMDB scanner movie match", "movie", false)
	if err != nil {
		return nil, err
	}
	if len(hits) > 8 {
		hits = hits[:8]
	}
	c.putSearchCache(ctx, cacheKey, hits, false, 30*time.Minute)
	return hits, nil
}

// SearchTV searches TMDB TV series optionally filtered by first-air year.
func (c *Client) SearchTV(ctx context.Context, query string, year int) ([]MovieSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []MovieSearchHit{}, nil
	}
	if utf8.RuneCountInString(query) > maxSearchQueryRunes {
		return nil, ErrSearchTooLong
	}
	cacheKey := fmt.Sprintf("%s:tv:%s:%d", languageFromContext(ctx), strings.ToLower(query), year)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}

	path := "/search/tv?query=" + url.QueryEscape(query)
	if year >= 1900 && year <= 2099 {
		path += "&first_air_date_year=" + strconv.Itoa(year)
	}
	hits, err := c.fetchTMDBList(ctx, path, "TMDB scanner tv match", "tv", false)
	if err != nil {
		return nil, err
	}
	if len(hits) > 8 {
		hits = hits[:8]
	}
	c.putSearchCache(ctx, cacheKey, hits, false, 30*time.Minute)
	return hits, nil
}

// LookupByID fetches a single TMDB movie or TV record by exact numeric ID.
func (c *Client) LookupByID(ctx context.Context, mediaType string, tmdbID int64) (*MovieSearchHit, error) {
	if (mediaType != "movie" && mediaType != "tv") || tmdbID <= 0 {
		return nil, fmt.Errorf("invalid media_type or tmdb_id")
	}
	cacheKey := fmt.Sprintf("id:%s:%d", mediaType, tmdbID)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		if len(hits) > 0 {
			h := hits[0]
			return &h, nil
		}
		return nil, nil
	}

	if err := c.rateLimit(ctx); err != nil {
		return nil, err
	}
	apiKey := c.effectiveKey(ctx)
	if c.ledger != nil {
		_ = c.ledger.RecordOutboundHost(ctx, "api.themoviedb.org", "TMDB ID lookup")
	}
	endpoint := fmt.Sprintf("%s/%s/%d?api_key=%s&language=en-US",
		tmdbAPIBase, mediaType, tmdbID, url.QueryEscape(apiKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ErrTMDBUnavailable
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, classifyTMDBError(err, 0)
	}
	defer resp.Body.Close()
	if cerr := classifyTMDBError(nil, resp.StatusCode); cerr != nil {
		return nil, cerr
	}
	var r struct {
		ID           int64   `json:"id"`
		Title        string  `json:"title"`
		Name         string  `json:"name"`
		ReleaseDate  string  `json:"release_date"`
		FirstAirDate string  `json:"first_air_date"`
		VoteAverage  float64 `json:"vote_average"`
		Overview     string  `json:"overview"`
		PosterPath   string  `json:"poster_path"`
		BackdropPath string  `json:"backdrop_path"`
	}
	if err := decodeCappedJSON(resp.Body, &r); err != nil {
		return nil, err
	}
	title := r.Title
	dateStr := r.ReleaseDate
	if title == "" {
		title = r.Name
	}
	if dateStr == "" {
		dateStr = r.FirstAirDate
	}
	yr := 0
	if len(dateStr) >= 4 {
		yr, _ = strconv.Atoi(dateStr[:4])
	}
	poster := tmdbImageURL("w342", r.PosterPath)
	backdrop := tmdbImageURL("w1280", r.BackdropPath)
	hit := MovieSearchHit{
		TMDBID:      r.ID,
		MediaType:   mediaType,
		Title:       title,
		Year:        yr,
		Rating:      float64(int(r.VoteAverage*10+0.5)) / 10,
		Overview:    r.Overview,
		PosterURL:   poster,
		BackdropURL: backdrop,
	}
	c.putSearchCache(ctx, cacheKey, []MovieSearchHit{hit}, false, 6*time.Hour)
	return &hit, nil
}

// RecommendationsFor returns TMDB /{type}/{id}/recommendations cached per seed (6h positive, 10m negative on error).
func (c *Client) RecommendationsFor(ctx context.Context, mediaType string, tmdbID int64) ([]MovieSearchHit, error) {
	if (mediaType != "movie" && mediaType != "tv") || tmdbID <= 0 {
		return nil, fmt.Errorf("invalid recommendation seed")
	}
	cacheKey := fmt.Sprintf("%s:rec:%s:%d", languageFromContext(ctx), mediaType, tmdbID)
	if hits, _, ok := c.getSearchCache(ctx, cacheKey); ok {
		return hits, nil
	}
	c.mu.Lock()
	gen := c.cacheGen
	c.mu.Unlock()

	path := fmt.Sprintf("/%s/%d/recommendations?page=1", mediaType, tmdbID)
	hits, err := c.fetchTMDBList(ctx, path, "TMDB watch recommendations", mediaType, true)
	if err != nil {
		// Negative-cache upstream failures for 10 min so offline TMDB doesn't stall Home loads,
		// but never poison the cache on caller cancel, rate limits, auth failures, or after ResetCaches.
		if ctx.Err() == nil && !errors.Is(err, ErrRateLimited) && !errors.Is(err, ErrTMDBRateLimited) && !errors.Is(err, ErrTMDBAuth) {
			c.mu.Lock()
			if c.cacheGen == gen {
				c.pruneSearchCacheLocked()
				c.cache[cacheKey] = cacheEntry{hits: []MovieSearchHit{}, expiresAt: time.Now().Add(10 * time.Minute)}
			}
			c.mu.Unlock()
		}
		return nil, err
	}
	if len(hits) > 10 {
		hits = hits[:10]
	}
	c.putSearchCache(ctx, cacheKey, hits, false, 6*time.Hour)
	return hits, nil
}
