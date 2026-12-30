package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type CreditPerson struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Role       string `json:"role"`       // character name or job (Director, Creator)
	Department string `json:"department"` // acting | directing | creator
	ProfileURL string `json:"profile_url,omitempty"`
}

type TitleCreditsResult struct {
	Directors []CreditPerson `json:"directors"`
	Cast      []CreditPerson `json:"cast"`
}

type PersonFilmographyResult struct {
	ID           int64            `json:"id"`
	Name         string           `json:"name"`
	Department   string           `json:"department"`
	Biography    string           `json:"biography,omitempty"`
	Birthday     string           `json:"birthday,omitempty"`
	PlaceOfBirth string           `json:"place_of_birth,omitempty"`
	ProfileURL   string           `json:"profile_url,omitempty"`
	Credits      []MovieSearchHit `json:"credits"`
}

func (c *Client) getJSONCache(ctx context.Context, key, kind string, dst any) bool {
	if c.db == nil || c.db.Cache == nil {
		return false
	}
	var raw string
	err := c.db.Cache.QueryRowContext(ctx,
		"SELECT payload_json FROM tmdb_cache WHERE cache_key = ? AND kind = ? AND expires_at > ?",
		key, kind, time.Now().UTC().Unix(),
	).Scan(&raw)
	if err != nil {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

func (c *Client) putJSONCache(ctx context.Context, key, kind string, val any, ttl time.Duration) {
	now := time.Now().UTC()
	c.persistCacheJSON(ctx, key, kind, val, now, now.Add(ttl))
}

func (c *Client) fetchTMDBObject(ctx context.Context, pathWithQuery, purpose string, dst any) error {
	apiKey := c.effectiveKey(ctx)
	if apiKey == "" {
		return ErrTMDBUnavailable
	}
	if err := c.rateLimit(ctx); err != nil {
		return err
	}
	sep := "?"
	if strings.Contains(pathWithQuery, "?") {
		sep = "&"
	}
	lang := languageFromContext(ctx)
	fullURL := fmt.Sprintf("%s%s%sapi_key=%s&language=%s", tmdbAPIBase, pathWithQuery, sep, url.QueryEscape(apiKey), url.QueryEscape(lang))
	if c.ledger != nil {
		_ = c.ledger.RecordOutboundHost(ctx, "api.themoviedb.org", purpose)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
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

// TitleCredits fetches top cast and directors/creators for a movie or TV series, cached 24h in cache.db.
func (c *Client) TitleCredits(ctx context.Context, mediaType string, tmdbID int64) (TitleCreditsResult, error) {
	if tmdbID <= 0 {
		return TitleCreditsResult{}, errors.New("invalid tmdb_id")
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	lang := languageFromContext(ctx)
	cacheKey := fmt.Sprintf("credits:%s:%d:%s", mt, tmdbID, lang)
	var cached TitleCreditsResult
	if c.getJSONCache(ctx, cacheKey, "credits", &cached) {
		return cached, nil
	}

	var payload struct {
		Cast []struct {
			ID          int64   `json:"id"`
			Name        string  `json:"name"`
			Character   string  `json:"character"`
			ProfilePath string  `json:"profile_path"`
			Order       int     `json:"order"`
			Popularity  float64 `json:"popularity"`
		} `json:"cast"`
		Crew []struct {
			ID          int64  `json:"id"`
			Name        string `json:"name"`
			Job         string `json:"job"`
			Department  string `json:"department"`
			ProfilePath string `json:"profile_path"`
		} `json:"crew"`
	}
	endpoint := fmt.Sprintf("/%s/%d/credits", mt, tmdbID)
	if err := c.fetchTMDBObject(ctx, endpoint, "TMDB title credits", &payload); err != nil {
		return TitleCreditsResult{}, err
	}

	res := TitleCreditsResult{
		Directors: []CreditPerson{},
		Cast:      []CreditPerson{},
	}
	seenDir := map[int64]bool{}
	for _, cr := range payload.Crew {
		job := strings.TrimSpace(cr.Job)
		if cr.ID <= 0 || cr.Name == "" || seenDir[cr.ID] {
			continue
		}
		if strings.EqualFold(job, "Director") || strings.EqualFold(job, "Series Director") || strings.EqualFold(job, "Executive Producer") && mt == "tv" && len(res.Directors) < 2 {
			seenDir[cr.ID] = true
			res.Directors = append(res.Directors, CreditPerson{
				ID:         cr.ID,
				Name:       cr.Name,
				Role:       job,
				Department: "directing",
				ProfileURL: tmdbImageURL("w185", cr.ProfilePath),
			})
			if len(res.Directors) >= 4 {
				break
			}
		}
	}
	sort.SliceStable(payload.Cast, func(i, j int) bool { return payload.Cast[i].Order < payload.Cast[j].Order })
	seenCast := map[int64]bool{}
	for _, ca := range payload.Cast {
		if ca.ID <= 0 || ca.Name == "" || seenCast[ca.ID] {
			continue
		}
		seenCast[ca.ID] = true
		res.Cast = append(res.Cast, CreditPerson{
			ID:         ca.ID,
			Name:       ca.Name,
			Role:       strings.TrimSpace(ca.Character),
			Department: "acting",
			ProfileURL: tmdbImageURL("w185", ca.ProfilePath),
		})
		if len(res.Cast) >= 12 {
			break
		}
	}

	c.putJSONCache(ctx, cacheKey, "credits", res, 24*time.Hour)
	return res, nil
}

// PersonFilmography fetches a person's bio and combined movie/TV filmography, cached 24h in cache.db.
func (c *Client) PersonFilmography(ctx context.Context, personID int64) (PersonFilmographyResult, error) {
	if personID <= 0 {
		return PersonFilmographyResult{}, errors.New("invalid person_id")
	}
	lang := languageFromContext(ctx)
	cacheKey := fmt.Sprintf("person:%d:%s", personID, lang)
	var cached PersonFilmographyResult
	if c.getJSONCache(ctx, cacheKey, "person", &cached) {
		return cached, nil
	}

	var raw struct {
		ID                 int64  `json:"id"`
		Name               string `json:"name"`
		KnownForDepartment string `json:"known_for_department"`
		Biography          string `json:"biography"`
		Birthday           string `json:"birthday"`
		PlaceOfBirth       string `json:"place_of_birth"`
		ProfilePath        string `json:"profile_path"`
		CombinedCredits    struct {
			Cast []struct {
				ID           int64   `json:"id"`
				MediaType    string  `json:"media_type"`
				Title        string  `json:"title"`
				Name         string  `json:"name"`
				Overview     string  `json:"overview"`
				PosterPath   string  `json:"poster_path"`
				BackdropPath string  `json:"backdrop_path"`
				ReleaseDate  string  `json:"release_date"`
				FirstAirDate string  `json:"first_air_date"`
				VoteAverage  float64 `json:"vote_average"`
				Popularity   float64 `json:"popularity"`
				Character    string  `json:"character"`
			} `json:"cast"`
			Crew []struct {
				ID           int64   `json:"id"`
				MediaType    string  `json:"media_type"`
				Title        string  `json:"title"`
				Name         string  `json:"name"`
				Overview     string  `json:"overview"`
				PosterPath   string  `json:"poster_path"`
				BackdropPath string  `json:"backdrop_path"`
				ReleaseDate  string  `json:"release_date"`
				FirstAirDate string  `json:"first_air_date"`
				VoteAverage  float64 `json:"vote_average"`
				Popularity   float64 `json:"popularity"`
				Job          string  `json:"job"`
			} `json:"crew"`
		} `json:"combined_credits"`
	}
	endpoint := fmt.Sprintf("/person/%d?append_to_response=combined_credits", personID)
	if err := c.fetchTMDBObject(ctx, endpoint, "TMDB person filmography", &raw); err != nil {
		return PersonFilmographyResult{}, err
	}

	type scoredHit struct {
		hit MovieSearchHit
		pop float64
	}
	seen := map[string]bool{}
	items := make([]scoredHit, 0, 32)
	addHit := func(id int64, mt, title, overview, poster, backdrop, dateStr, role string, rating, pop float64) {
		if id <= 0 || title == "" || (mt != "movie" && mt != "tv") {
			return
		}
		k := fmt.Sprintf("%s:%d", mt, id)
		if seen[k] {
			return
		}
		seen[k] = true
		yr := 0
		if len(dateStr) >= 4 {
			yr, _ = strconv.Atoi(dateStr[:4])
		}
		items = append(items, scoredHit{
			hit: MovieSearchHit{
				TMDBID:      id,
				MediaType:   mt,
				Title:       title,
				Year:        yr,
				Overview:    overview,
				PosterURL:   tmdbImageURL("w342", poster),
				BackdropURL: tmdbImageURL("w780", backdrop),
				Rating:      rating,
				Reason:      strings.TrimSpace(role),
			},
			pop: pop,
		})
	}
	for _, x := range raw.CombinedCredits.Crew {
		if strings.EqualFold(x.Job, "Director") || strings.EqualFold(x.Job, "Creator") || strings.EqualFold(x.Job, "Writer") {
			t := x.Title
			d := x.ReleaseDate
			if x.MediaType == "tv" {
				t = x.Name
				d = x.FirstAirDate
			}
			addHit(x.ID, x.MediaType, t, x.Overview, x.PosterPath, x.BackdropPath, d, x.Job, x.VoteAverage, x.Popularity)
		}
	}
	for _, x := range raw.CombinedCredits.Cast {
		t := x.Title
		d := x.ReleaseDate
		if x.MediaType == "tv" {
			t = x.Name
			d = x.FirstAirDate
		}
		addHit(x.ID, x.MediaType, t, x.Overview, x.PosterPath, x.BackdropPath, d, x.Character, x.VoteAverage, x.Popularity)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].hit.PosterURL != "" && items[j].hit.PosterURL == "" {
			return true
		}
		if items[i].hit.PosterURL == "" && items[j].hit.PosterURL != "" {
			return false
		}
		return items[i].pop > items[j].pop
	})
	credits := make([]MovieSearchHit, 0, min(len(items), 36))
	for i := 0; i < len(items) && i < 36; i++ {
		credits = append(credits, items[i].hit)
	}

	bio := strings.TrimSpace(raw.Biography)
	if runes := []rune(bio); len(runes) > 700 {
		bio = string(runes[:700]) + "…"
	}
	out := PersonFilmographyResult{
		ID:           raw.ID,
		Name:         raw.Name,
		Department:   raw.KnownForDepartment,
		Biography:    bio,
		Birthday:     raw.Birthday,
		PlaceOfBirth: raw.PlaceOfBirth,
		ProfileURL:   tmdbImageURL("w185", raw.ProfilePath),
		Credits:      credits,
	}
	c.putJSONCache(ctx, cacheKey, "person", out, 24*time.Hour)
	return out, nil
}
