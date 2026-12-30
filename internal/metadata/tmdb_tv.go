package metadata

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	maxTMDBID     = 1_000_000_000
	maxSeasonNum  = 200
	tvCacheTTL    = 6 * time.Hour
	tvNegCacheTTL = 2 * time.Minute
)

// isValidTMDBSeasonNumber allows standard seasons (0..200) plus 4-digit year-numbered seasons (1900..2199)
// used by long-running news, documentary, anthology, and sports series on TMDB (e.g. Season 2024).
func isValidTMDBSeasonNumber(season int) bool {
	return (season >= 0 && season <= maxSeasonNum) || (season >= 1900 && season <= 2199)
}

type TVSeasonStub struct {
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	Name         string `json:"name"`
	AirDate      string `json:"air_date"`
}

type TVDetails struct {
	TMDBID       int64          `json:"tmdb_id"`
	Name         string         `json:"name"`
	Overview     string         `json:"overview"`
	PosterURL    string         `json:"poster_url"`
	FirstAirDate string         `json:"first_air_date"`
	Year         int            `json:"year"`
	Seasons      []TVSeasonStub `json:"seasons"`
}

type TVEpisode struct {
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Name          string `json:"name"`
	AirDate       string `json:"air_date"`
	Overview      string `json:"overview"`
	StillURL      string `json:"still_url,omitempty"`
	Runtime       int    `json:"runtime,omitempty"`
}

type TVSeason struct {
	SeasonNumber int         `json:"season_number"`
	Name         string      `json:"name"`
	Episodes     []TVEpisode `json:"episodes"`
}

type tvDetailCacheEntry struct {
	val       *TVDetails
	err       error
	expiresAt time.Time
}

type tvSeasonCacheEntry struct {
	val       *TVSeason
	err       error
	expiresAt time.Time
}

func (c *Client) getJSON(ctx context.Context, pathWithQuery, purpose string, dst any) error {
	if err := c.rateLimit(ctx); err != nil {
		if errors.Is(err, ErrRateLimited) {
			return errors.Join(ErrTMDBUnavailable, ErrRateLimited)
		}
		return ErrTMDBUnavailable
	}
	apiKey := c.effectiveKey(ctx)
	if c.ledger != nil {
		_ = c.ledger.RecordOutboundHost(ctx, "api.themoviedb.org", purpose)
	}
	sep := "?"
	if strings.Contains(pathWithQuery, "?") {
		sep = "&"
	}
	endpoint := tmdbAPIBase + pathWithQuery + sep + "api_key=" + url.QueryEscape(apiKey) + "&language=en-US"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ErrTMDBUnavailable
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return classifyTMDBError(err, 0)
	}
	defer resp.Body.Close()
	if cerr := classifyTMDBError(nil, resp.StatusCode); cerr != nil {
		return cerr
	}
	return decodeCappedJSON(resp.Body, dst)
}

func (c *Client) TVDetails(ctx context.Context, tmdbID int64) (*TVDetails, error) {
	if tmdbID <= 0 || tmdbID > maxTMDBID {
		return nil, ErrTMDBNotFound
	}
	if val, err, ok := c.getTVDetailCache(ctx, tmdbID); ok {
		return val, err
	}

	var raw struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Overview     string `json:"overview"`
		PosterPath   string `json:"poster_path"`
		FirstAirDate string `json:"first_air_date"`
		Seasons      []struct {
			SeasonNumber int    `json:"season_number"`
			EpisodeCount int    `json:"episode_count"`
			Name         string `json:"name"`
			AirDate      string `json:"air_date"`
		} `json:"seasons"`
	}
	path := "/tv/" + strconv.FormatInt(tmdbID, 10)
	if err := c.getJSON(ctx, path, "TMDB tv sync", &raw); err != nil {
		if errors.Is(err, ErrTMDBUnavailable) && !errors.Is(err, ErrRateLimited) && ctx.Err() == nil {
			c.mu.Lock()
			c.pruneTVDetailCacheLocked()
			c.tvDetailCache[tmdbID] = tvDetailCacheEntry{err: err, expiresAt: time.Now().Add(tvNegCacheTTL)}
			c.mu.Unlock()
		}
		return nil, err
	}

	firstAir := strings.TrimSpace(raw.FirstAirDate)
	if !db.ValidAirDate(firstAir) {
		firstAir = ""
	}
	yr := 0
	if len(firstAir) >= 4 {
		yr, _ = strconv.Atoi(firstAir[:4])
	}
	poster := ""
	if raw.PosterPath != "" {
		poster = SafePosterURL("https://image.tmdb.org/t/p/w342" + raw.PosterPath)
	}
	seasons := make([]TVSeasonStub, 0, len(raw.Seasons))
	for _, st := range raw.Seasons {
		if !isValidTMDBSeasonNumber(st.SeasonNumber) {
			continue
		}
		ad := strings.TrimSpace(st.AirDate)
		if !db.ValidAirDate(ad) {
			ad = ""
		}
		seasons = append(seasons, TVSeasonStub{
			SeasonNumber: st.SeasonNumber,
			EpisodeCount: st.EpisodeCount,
			Name:         db.SanitizeText(st.Name, 200),
			AirDate:      ad,
		})
	}
	out := &TVDetails{
		TMDBID:       tmdbID,
		Name:         db.SanitizeText(raw.Name, 200),
		Overview:     db.SanitizeText(raw.Overview, 2000),
		PosterURL:    poster,
		FirstAirDate: firstAir,
		Year:         yr,
		Seasons:      seasons,
	}
	if raw.ID > 0 {
		out.TMDBID = raw.ID
	}

	c.putTVDetailCache(ctx, tmdbID, out, tvCacheTTL)

	cp := *out
	cp.Seasons = append([]TVSeasonStub(nil), out.Seasons...)
	return &cp, nil
}

func (c *Client) TVSeason(ctx context.Context, tmdbID int64, season int) (*TVSeason, error) {
	if tmdbID <= 0 || tmdbID > maxTMDBID || !isValidTMDBSeasonNumber(season) {
		return nil, ErrTMDBNotFound
	}
	key := strconv.FormatInt(tmdbID, 10) + ":" + strconv.Itoa(season)
	if val, err, ok := c.getTVSeasonCache(ctx, key); ok {
		return val, err
	}

	var raw struct {
		SeasonNumber int    `json:"season_number"`
		Name         string `json:"name"`
		Episodes     []struct {
			SeasonNumber  int    `json:"season_number"`
			EpisodeNumber int    `json:"episode_number"`
			Name          string `json:"name"`
			AirDate       string `json:"air_date"`
			Overview      string `json:"overview"`
			StillPath     string `json:"still_path"`
			Runtime       int    `json:"runtime"`
		} `json:"episodes"`
	}
	path := "/tv/" + strconv.FormatInt(tmdbID, 10) + "/season/" + strconv.Itoa(season)
	if err := c.getJSON(ctx, path, "TMDB tv sync", &raw); err != nil {
		if errors.Is(err, ErrTMDBUnavailable) && !errors.Is(err, ErrRateLimited) && ctx.Err() == nil {
			c.mu.Lock()
			c.pruneTVSeasonCacheLocked()
			c.tvSeasonCache[key] = tvSeasonCacheEntry{err: err, expiresAt: time.Now().Add(tvNegCacheTTL)}
			c.mu.Unlock()
		}
		return nil, err
	}

	eps := make([]TVEpisode, 0, len(raw.Episodes))
	for _, e := range raw.Episodes {
		if e.EpisodeNumber <= 0 {
			continue
		}
		seNum := e.SeasonNumber
		if seNum == 0 && season > 0 {
			seNum = season
		}
		ad := strings.TrimSpace(e.AirDate)
		if !db.ValidAirDate(ad) {
			ad = ""
		}
		eps = append(eps, TVEpisode{
			SeasonNumber:  seNum,
			EpisodeNumber: e.EpisodeNumber,
			Name:          db.SanitizeText(e.Name, 200),
			AirDate:       ad,
			Overview:      db.SanitizeText(e.Overview, 2000),
			StillURL:      tmdbImageURL("w300", e.StillPath),
			Runtime:       e.Runtime,
		})
	}
	out := &TVSeason{
		SeasonNumber: season,
		Name:         db.SanitizeText(raw.Name, 200),
		Episodes:     eps,
	}

	c.putTVSeasonCache(ctx, key, out, tvCacheTTL)

	cp := *out
	cp.Episodes = append([]TVEpisode(nil), out.Episodes...)
	return &cp, nil
}

// FindTVByTVDB resolves a TVDB ID to a TMDB TV ID via /3/find/{tvdb_id}?external_source=tvdb_id.
func (c *Client) FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error) {
	if tvdbID <= 0 || tvdbID > maxTMDBID {
		return 0, ErrTMDBNotFound
	}
	var raw struct {
		TVResults []struct {
			ID int64 `json:"id"`
		} `json:"tv_results"`
	}
	path := "/find/" + strconv.FormatInt(tvdbID, 10) + "?external_source=tvdb_id"
	if err := c.getJSON(ctx, path, "TMDB tvdb find", &raw); err != nil {
		return 0, err
	}
	if len(raw.TVResults) == 0 || raw.TVResults[0].ID <= 0 {
		return 0, ErrTMDBNotFound
	}
	return raw.TVResults[0].ID, nil
}

// ResolveTVID searches TMDB TV by title and returns a confident match (case-folded title equality + year within 1 when year>0).
func (c *Client) ResolveTVID(ctx context.Context, title string, year int) (int64, error) {
	q := strings.TrimSpace(title)
	if q == "" {
		return 0, ErrTMDBNotFound
	}
	var raw struct {
		Results []struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			OriginalName string `json:"original_name"`
			FirstAirDate string `json:"first_air_date"`
		} `json:"results"`
	}
	path := "/search/tv?query=" + url.QueryEscape(q) + "&page=1&include_adult=false"
	if err := c.getJSON(ctx, path, "TMDB tv search", &raw); err != nil {
		return 0, err
	}
	want := strings.ToLower(q)
	for _, r := range raw.Results {
		if r.ID <= 0 {
			continue
		}
		nameMatch := strings.ToLower(strings.TrimSpace(r.Name)) == want ||
			strings.ToLower(strings.TrimSpace(r.OriginalName)) == want
		if !nameMatch {
			continue
		}
		if year > 0 {
			hitYr := 0
			if len(r.FirstAirDate) >= 4 {
				hitYr, _ = strconv.Atoi(r.FirstAirDate[:4])
			}
			diff := hitYr - year
			if diff < 0 {
				diff = -diff
			}
			if hitYr == 0 || diff > 1 {
				continue
			}
		}
		return r.ID, nil
	}
	return 0, ErrTMDBNotFound
}

// ResolveMovieID searches TMDB Movies by title and returns a confident match (case-folded title equality + year within 1 when year>0).
func (c *Client) ResolveMovieID(ctx context.Context, title string, year int) (int64, error) {
	q := strings.TrimSpace(title)
	if q == "" {
		return 0, ErrTMDBNotFound
	}
	var raw struct {
		Results []struct {
			ID            int64  `json:"id"`
			Title         string `json:"title"`
			OriginalTitle string `json:"original_title"`
			ReleaseDate   string `json:"release_date"`
		} `json:"results"`
	}
	path := "/search/movie?query=" + url.QueryEscape(q) + "&page=1&include_adult=false"
	if err := c.getJSON(ctx, path, "TMDB movie search", &raw); err != nil {
		return 0, err
	}
	want := strings.ToLower(q)
	for _, r := range raw.Results {
		if r.ID <= 0 {
			continue
		}
		nameMatch := strings.ToLower(strings.TrimSpace(r.Title)) == want ||
			strings.ToLower(strings.TrimSpace(r.OriginalTitle)) == want
		if !nameMatch {
			continue
		}
		if year > 0 {
			hitYr := 0
			if len(r.ReleaseDate) >= 4 {
				hitYr, _ = strconv.Atoi(r.ReleaseDate[:4])
			}
			diff := hitYr - year
			if diff < 0 {
				diff = -diff
			}
			if hitYr == 0 || diff > 1 {
				continue
			}
		}
		return r.ID, nil
	}
	return 0, ErrTMDBNotFound
}
