package metadata

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	// MaxCollectionParts caps the number of movies returned for one TMDB franchise collection.
	MaxCollectionParts = 100
	collectionCacheTTL = 12 * time.Hour
)

// CollectionPart represents a single movie entry in a TMDB franchise collection.
type CollectionPart struct {
	TMDBID        int64   `json:"tmdb_id"`
	MediaType     string  `json:"media_type"`
	Title         string  `json:"title"`
	Year          int     `json:"year"`
	ReleaseDate   string  `json:"release_date,omitempty"`
	Rating        float64 `json:"rating"`
	Overview      string  `json:"overview"`
	PosterURL     string  `json:"poster_url"`
	BackdropURL   string  `json:"backdrop_url,omitempty"`
	TitleID       int64   `json:"title_id,omitempty"`
	Playable      bool    `json:"playable,omitempty"`
	InLibrary     bool    `json:"in_library"`
	RequestStatus string  `json:"request_status,omitempty"`
}

// CollectionDetails holds a TMDB franchise collection and up to MaxCollectionParts movies.
type CollectionDetails struct {
	ID          int64            `json:"id"`
	Name        string           `json:"name"`
	Overview    string           `json:"overview,omitempty"`
	PosterURL   string           `json:"poster_url,omitempty"`
	BackdropURL string           `json:"backdrop_url,omitempty"`
	TotalParts  int              `json:"total_parts"`
	Truncated   bool             `json:"truncated,omitempty"`
	Parts       []CollectionPart `json:"parts"`
}

// TMDBReleaseDateEntry represents one release date entry under a country in TMDB's release_dates payload.
type TMDBReleaseDateEntry struct {
	ReleaseDate string `json:"release_date"`
	Type        int    `json:"type"` // 4 = Digital, 5 = Physical
}

// TMDBReleaseCountry groups TMDB release dates for a single ISO-3166-1 country code.
type TMDBReleaseCountry struct {
	ISO3166_1    string                 `json:"iso_3166_1"`
	ReleaseDates []TMDBReleaseDateEntry `json:"release_dates"`
}

// TMDBBelongsToCollection represents TMDB's belongs_to_collection object on a movie detail response.
type TMDBBelongsToCollection struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	PosterPath   string `json:"poster_path"`
	BackdropPath string `json:"backdrop_path"`
}

// MovieReleaseMeta holds franchise collection membership and home digital/physical release date metadata.
type MovieReleaseMeta struct {
	CollectionID       int64  `json:"collection_id,omitempty"`
	CollectionName     string `json:"collection_name,omitempty"`
	DigitalReleaseDate string `json:"digital_release_date,omitempty"`
}

func regionFromLocale(locale string) string {
	if _, reg, ok := strings.Cut(strings.TrimSpace(locale), "-"); ok && len(reg) == 2 {
		return strings.ToUpper(reg)
	}
	return "US"
}

func earliestHomeReleaseInRegion(countries []TMDBReleaseCountry, region string) string {
	want := strings.ToUpper(strings.TrimSpace(region))
	if want == "" {
		return ""
	}
	earliest := ""
	for _, c := range countries {
		if !strings.EqualFold(strings.TrimSpace(c.ISO3166_1), want) {
			continue
		}
		for _, rd := range c.ReleaseDates {
			if rd.Type != 4 && rd.Type != 5 {
				continue
			}
			raw := strings.TrimSpace(rd.ReleaseDate)
			if len(raw) >= 10 {
				raw = raw[:10]
			}
			if !db.ValidAirDate(raw) {
				continue
			}
			if earliest == "" || raw < earliest {
				earliest = raw
			}
		}
	}
	return earliest
}

// ExtractDigitalReleaseDate extracts the earliest valid YYYY-MM-DD Digital (type 4) or Physical (type 5)
// release date in preferredRegion, falling back to US when preferredRegion has none.
func ExtractDigitalReleaseDate(countries []TMDBReleaseCountry, preferredRegion string) string {
	pref := strings.ToUpper(strings.TrimSpace(preferredRegion))
	if pref == "" {
		pref = "US"
	}
	if d := earliestHomeReleaseInRegion(countries, pref); d != "" {
		return d
	}
	if pref != "US" {
		if d := earliestHomeReleaseInRegion(countries, "US"); d != "" {
			return d
		}
	}
	return ""
}

// ExtractMovieReleaseMeta normalizes franchise collection info and the home digital/physical release date.
func ExtractMovieReleaseMeta(col *TMDBBelongsToCollection, countries []TMDBReleaseCountry, preferredRegion string) MovieReleaseMeta {
	var out MovieReleaseMeta
	if col != nil && col.ID > 0 && col.ID <= maxTMDBID {
		name := db.SanitizeText(col.Name, 200)
		if name != "" {
			out.CollectionID = col.ID
			out.CollectionName = name
		}
	}
	out.DigitalReleaseDate = ExtractDigitalReleaseDate(countries, preferredRegion)
	return out
}

// LookupMovieReleaseMeta fetches a movie's belongs_to_collection and release_dates from TMDB,
// enforcing the 2 MiB JSON decode cap and caching in SQLite tmdb_cache for 12 hours.
func (c *Client) LookupMovieReleaseMeta(ctx context.Context, tmdbID int64) (*MovieReleaseMeta, error) {
	if tmdbID <= 0 || tmdbID > maxTMDBID {
		return nil, ErrTMDBNotFound
	}
	lang := languageFromContext(ctx)
	prefRegion := regionFromLocale(lang)
	cacheKey := fmt.Sprintf("movie_rel_meta:%d:%s", tmdbID, prefRegion)
	var cached MovieReleaseMeta
	if c.getJSONCache(ctx, cacheKey, "movie_release_meta", &cached) {
		cp := cached
		return &cp, nil
	}

	var raw struct {
		ID                  int64                    `json:"id"`
		BelongsToCollection *TMDBBelongsToCollection `json:"belongs_to_collection"`
		ReleaseDates        struct {
			Results []TMDBReleaseCountry `json:"results"`
		} `json:"release_dates"`
	}
	path := fmt.Sprintf("/movie/%d?append_to_response=release_dates", tmdbID)
	if err := c.fetchTMDBObject(ctx, path, "TMDB movie release details", &raw); err != nil {
		return nil, err
	}

	out := ExtractMovieReleaseMeta(raw.BelongsToCollection, raw.ReleaseDates.Results, prefRegion)
	c.putJSONCache(ctx, cacheKey, "movie_release_meta", out, collectionCacheTTL)
	return &out, nil
}

// Collection fetches a TMDB franchise collection (/collection/{id}) with a 2 MiB response cap,
// 12-hour SQLite tmdb_cache persistence, and a 100-part upper bound.
func (c *Client) Collection(ctx context.Context, collectionID int64) (*CollectionDetails, error) {
	if collectionID <= 0 || collectionID > maxTMDBID {
		return nil, ErrTMDBNotFound
	}
	lang := languageFromContext(ctx)
	cacheKey := fmt.Sprintf("collection:%d:%s", collectionID, lang)
	var cached CollectionDetails
	if c.getJSONCache(ctx, cacheKey, "collection", &cached) {
		cp := cached
		cp.Parts = append([]CollectionPart(nil), cached.Parts...)
		return &cp, nil
	}

	var raw struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Overview     string `json:"overview"`
		PosterPath   string `json:"poster_path"`
		BackdropPath string `json:"backdrop_path"`
		Parts        []struct {
			ID           int64   `json:"id"`
			MediaType    string  `json:"media_type"`
			Title        string  `json:"title"`
			Name         string  `json:"name"`
			ReleaseDate  string  `json:"release_date"`
			VoteAverage  float64 `json:"vote_average"`
			Overview     string  `json:"overview"`
			PosterPath   string  `json:"poster_path"`
			BackdropPath string  `json:"backdrop_path"`
		} `json:"parts"`
	}
	path := fmt.Sprintf("/collection/%d", collectionID)
	if err := c.fetchTMDBObject(ctx, path, "TMDB collection lookup", &raw); err != nil {
		return nil, err
	}

	seen := make(map[int64]bool, len(raw.Parts))
	parts := make([]CollectionPart, 0, len(raw.Parts))
	for _, p := range raw.Parts {
		if p.ID <= 0 || p.ID > maxTMDBID || seen[p.ID] {
			continue
		}
		if mt := strings.ToLower(strings.TrimSpace(p.MediaType)); mt != "" && mt != "movie" {
			continue
		}
		title := strings.TrimSpace(p.Title)
		if title == "" {
			title = strings.TrimSpace(p.Name)
		}
		title = db.SanitizeText(title, 200)
		if title == "" {
			continue
		}
		seen[p.ID] = true

		relDate := strings.TrimSpace(p.ReleaseDate)
		if len(relDate) >= 10 {
			relDate = relDate[:10]
		}
		yr := 0
		if len(relDate) >= 4 {
			yr, _ = strconv.Atoi(relDate[:4])
		}
		if !db.ValidAirDate(relDate) {
			relDate = ""
		}
		parts = append(parts, CollectionPart{
			TMDBID:      p.ID,
			MediaType:   "movie",
			Title:       title,
			Year:        yr,
			ReleaseDate: relDate,
			Rating:      math.Round(p.VoteAverage*10) / 10,
			Overview:    db.SanitizeText(p.Overview, 2000),
			PosterURL:   tmdbImageURL("w342", p.PosterPath),
			BackdropURL: tmdbImageURL("w1280", p.BackdropPath),
		})
	}

	sort.Slice(parts, func(i, j int) bool {
		di, dj := parts[i].ReleaseDate, parts[j].ReleaseDate
		if (di == "") != (dj == "") {
			return di != ""
		}
		if di != dj {
			return di < dj
		}
		return parts[i].TMDBID < parts[j].TMDBID
	})

	totalValid := len(parts)
	truncated := false
	if len(parts) > MaxCollectionParts {
		parts = parts[:MaxCollectionParts]
		truncated = true
	}

	id := collectionID
	if raw.ID > 0 {
		id = raw.ID
	}
	out := CollectionDetails{
		ID:          id,
		Name:        db.SanitizeText(raw.Name, 200),
		Overview:    db.SanitizeText(raw.Overview, 2000),
		PosterURL:   tmdbImageURL("w500", raw.PosterPath),
		BackdropURL: tmdbImageURL("w1280", raw.BackdropPath),
		TotalParts:  totalValid,
		Truncated:   truncated,
		Parts:       parts,
	}
	c.putJSONCache(ctx, cacheKey, "collection", out, collectionCacheTTL)

	cp := out
	cp.Parts = append([]CollectionPart(nil), out.Parts...)
	return &cp, nil
}
