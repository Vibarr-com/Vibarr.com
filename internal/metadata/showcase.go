package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/db"
)

// TitleShowcaseInfo holds rich Plex-style presentation metadata for a movie or TV series.
type TitleShowcaseInfo struct {
	TMDBID      int64    `json:"tmdb_id"`
	MediaType   string   `json:"media_type"`
	Title       string   `json:"title"`
	Year        int      `json:"year"`
	Tagline     string   `json:"tagline,omitempty"`
	Overview    string   `json:"overview,omitempty"`
	PosterURL   string   `json:"poster_url,omitempty"`
	BackdropURL string   `json:"backdrop_url,omitempty"`
	Rating      float64  `json:"rating,omitempty"`
	RuntimeMin  int      `json:"runtime_min,omitempty"`
	Status      string   `json:"status,omitempty"`
	Network     string   `json:"network,omitempty"`
	Genres      []string `json:"genres,omitempty"`
}

// TitleShowcase fetches rich presentation details (backdrop, tagline, genres, rating, runtime,
// status, network) from TMDB and caches the result for 24h in cache.db.
func (c *Client) TitleShowcase(ctx context.Context, mediaType string, tmdbID int64) (TitleShowcaseInfo, error) {
	if tmdbID <= 0 || tmdbID > maxTMDBID {
		return TitleShowcaseInfo{}, errors.New("invalid tmdb_id")
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	lang := languageFromContext(ctx)
	cacheKey := fmt.Sprintf("showcase:%s:%d:%s", mt, tmdbID, lang)
	var cached TitleShowcaseInfo
	if c.getJSONCache(ctx, cacheKey, "showcase", &cached) {
		return cached, nil
	}

	var raw struct {
		ID             int64   `json:"id"`
		Title          string  `json:"title"`
		Name           string  `json:"name"`
		Tagline        string  `json:"tagline"`
		Overview       string  `json:"overview"`
		PosterPath     string  `json:"poster_path"`
		BackdropPath   string  `json:"backdrop_path"`
		VoteAverage    float64 `json:"vote_average"`
		ReleaseDate    string  `json:"release_date"`
		FirstAirDate   string  `json:"first_air_date"`
		Runtime        int     `json:"runtime"`
		EpisodeRunTime []int   `json:"episode_run_time"`
		Status         string  `json:"status"`
		Genres         []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Networks []struct {
			Name string `json:"name"`
		} `json:"networks"`
		ProductionCompanies []struct {
			Name string `json:"name"`
		} `json:"production_companies"`
	}
	path := fmt.Sprintf("/%s/%d", mt, tmdbID)
	if err := c.fetchTMDBObject(ctx, path, "TMDB title showcase", &raw); err != nil {
		return TitleShowcaseInfo{}, err
	}

	title := strings.TrimSpace(raw.Title)
	dateStr := strings.TrimSpace(raw.ReleaseDate)
	if mt == "tv" || title == "" {
		if strings.TrimSpace(raw.Name) != "" {
			title = strings.TrimSpace(raw.Name)
		}
		if strings.TrimSpace(raw.FirstAirDate) != "" {
			dateStr = strings.TrimSpace(raw.FirstAirDate)
		}
	}
	yr := 0
	if len(dateStr) >= 4 {
		yr, _ = strconv.Atoi(dateStr[:4])
	}
	rt := raw.Runtime
	if rt <= 0 && len(raw.EpisodeRunTime) > 0 && raw.EpisodeRunTime[0] > 0 {
		rt = raw.EpisodeRunTime[0]
	}
	genres := make([]string, 0, len(raw.Genres))
	for _, g := range raw.Genres {
		if n := db.SanitizeText(g.Name, 60); n != "" {
			genres = append(genres, n)
		}
	}
	network := ""
	if len(raw.Networks) > 0 {
		network = db.SanitizeText(raw.Networks[0].Name, 80)
	} else if len(raw.ProductionCompanies) > 0 {
		network = db.SanitizeText(raw.ProductionCompanies[0].Name, 80)
	}
	out := TitleShowcaseInfo{
		TMDBID:      raw.ID,
		MediaType:   mt,
		Title:       db.SanitizeText(title, 200),
		Year:        yr,
		Tagline:     db.SanitizeText(raw.Tagline, 240),
		Overview:    db.SanitizeText(raw.Overview, 2000),
		PosterURL:   tmdbImageURL("w500", raw.PosterPath),
		BackdropURL: tmdbImageURL("w1280", raw.BackdropPath),
		Rating:      math.Round(raw.VoteAverage*10) / 10,
		RuntimeMin:  rt,
		Status:      db.SanitizeText(raw.Status, 60),
		Network:     network,
		Genres:      genres,
	}
	c.putJSONCache(ctx, cacheKey, "showcase", out, 24*time.Hour)
	return out, nil
}

// ThemePreview describes an official 30-second soundtrack/theme audio preview clip.
type ThemePreview struct {
	Available      bool   `json:"available"`
	TrackName      string `json:"track_name,omitempty"`
	ArtistName     string `json:"artist_name,omitempty"`
	CollectionName string `json:"collection_name,omitempty"`
	PreviewURL     string `json:"preview_url,omitempty"`
}

// IsAllowedThemePreviewHost validates that a remote theme preview URL belongs to Apple's official
// iTunes/Music static preview CDNs (never arbitrary hosts or private IPs).
func IsAllowedThemePreviewHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	return host == "audio-ssl.itunes.apple.com" ||
		strings.HasSuffix(host, ".mzstatic.com") ||
		strings.HasSuffix(host, ".itunes.apple.com")
}

func themeWords(s string) []string {
	stop := map[string]bool{
		"the": true, "a": true, "an": true, "of": true, "and": true, "to": true,
		"in": true, "on": true, "for": true, "series": true, "animated": true,
		"tv": true, "show": true, "movie": true, "season": true,
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			w := cur.String()
			if len(w) >= 2 && !stop[w] {
				out = append(out, w)
			}
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// LookupThemePreview queries Apple's public iTunes Search API for an official 30-second theme or
// main title soundtrack preview matching title. Strictly scored to avoid false positives; cached in cache.db.
func (c *Client) LookupThemePreview(ctx context.Context, title string, mediaType string) ThemePreview {
	clean := strings.TrimSpace(title)
	if clean == "" {
		return ThemePreview{}
	}
	// Strip ": the animated series" style subtitle when scoring base title words.
	baseTitle := clean
	if idx := strings.Index(clean, ":"); idx > 1 {
		baseTitle = strings.TrimSpace(clean[:idx])
	}
	words := themeWords(baseTitle)
	if len(words) == 0 {
		words = themeWords(clean)
	}
	if len(words) == 0 {
		return ThemePreview{}
	}

	cacheKey := fmt.Sprintf("theme:%s:%s", strings.ToLower(strings.TrimSpace(mediaType)), strings.ToLower(baseTitle))
	var cached ThemePreview
	if c.getJSONCache(ctx, cacheKey, "theme_preview", &cached) {
		return cached
	}

	queries := []string{
		baseTitle + " main title theme",
		baseTitle + " original soundtrack",
	}
	if baseTitle != clean {
		queries = append([]string{clean + " theme"}, queries...)
	}

	type itunesItem struct {
		TrackName      string `json:"trackName"`
		ArtistName     string `json:"artistName"`
		CollectionName string `json:"collectionName"`
		PreviewURL     string `json:"previewUrl"`
	}

	best := ThemePreview{}
	bestScore := 0
	hadSuccess := false
	allCompleted := true

	qctx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer cancel()

	for _, q := range queries {
		if qctx.Err() != nil {
			allCompleted = false
			break
		}
		endpoint := "https://itunes.apple.com/search?media=music&entity=song&limit=8&term=" + url.QueryEscape(q)
		if c.ledger != nil {
			_ = c.ledger.RecordOutboundHost(qctx, "itunes.apple.com", "Show theme preview lookup")
		}
		req, err := http.NewRequestWithContext(qctx, http.MethodGet, endpoint, nil)
		if err != nil {
			allCompleted = false
			continue
		}
		resp, err := c.http.Do(req)
		if err != nil || resp == nil {
			allCompleted = false
			continue
		}
		var payload struct {
			Results []itunesItem `json:"results"`
		}
		if resp.StatusCode == http.StatusOK {
			if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 512<<10)).Decode(&payload) == nil {
				hadSuccess = true
			} else {
				allCompleted = false
			}
		} else {
			allCompleted = false
		}
		_ = resp.Body.Close()

		for _, it := range payload.Results {
			if !IsAllowedThemePreviewHost(it.PreviewURL) {
				continue
			}
			haystack := strings.ToLower(it.TrackName + " " + it.CollectionName)
			matchedWords := 0
			for _, w := range words {
				if strings.Contains(haystack, w) {
					matchedWords++
				}
			}
			// Require ALL words for short titles (<=2 words) or at least 75% for longer titles.
			minReq := len(words)
			if len(words) >= 3 {
				minReq = (len(words)*3 + 3) / 4
			}
			if matchedWords < minReq {
				continue
			}

			sc := matchedWords * 15
			lowTrack := strings.ToLower(it.TrackName)
			lowAlbum := strings.ToLower(it.CollectionName)
			if strings.Contains(lowTrack, "main title") || strings.Contains(lowTrack, "opening") {
				sc += 45
			}
			if strings.Contains(lowTrack, "theme") {
				sc += 35
			}
			if strings.Contains(lowAlbum, "soundtrack") || strings.Contains(lowAlbum, "original series") || strings.Contains(lowAlbum, "original motion picture") || strings.Contains(lowAlbum, "tv series") || strings.Contains(lowAlbum, "score") {
				sc += 30
			}
			if strings.Contains(lowTrack, "lullaby") || strings.Contains(lowAlbum, "lullab") || strings.Contains(lowTrack, "karaoke") || strings.Contains(lowTrack, "ringtone") || strings.Contains(lowTrack, "8-bit") || strings.Contains(lowTrack, "music box") || strings.Contains(lowTrack, "piano version") {
				sc -= 60
			}
			if sc > bestScore {
				bestScore = sc
				best = ThemePreview{
					Available:      true,
					TrackName:      db.SanitizeText(it.TrackName, 160),
					ArtistName:     db.SanitizeText(it.ArtistName, 120),
					CollectionName: db.SanitizeText(it.CollectionName, 160),
					PreviewURL:     strings.TrimSpace(it.PreviewURL),
				}
			}
		}
		// Short-circuit if we already have a strong official theme/soundtrack match.
		if bestScore >= 75 {
			break
		}
	}

	// Require at least a clear title + soundtrack/theme signal so unrelated songs never play.
	if bestScore < 45 {
		best = ThemePreview{Available: false}
		// Never persist a 24h miss when any upstream query failed, timed out, or was canceled.
		if hadSuccess && allCompleted && ctx.Err() == nil && qctx.Err() == nil {
			c.putJSONCache(ctx, cacheKey, "theme_preview", best, 24*time.Hour)
		}
		return best
	}
	c.putJSONCache(ctx, cacheKey, "theme_preview", best, 7*24*time.Hour)
	return best
}
