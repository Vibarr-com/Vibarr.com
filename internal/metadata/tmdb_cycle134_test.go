package metadata_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
)

func TestYearNumberedSeasonsInTVDetailsAndTVSeason(t *testing.T) {
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/3/tv/77001"):
			return jsonResp(200, `{
				"id":77001,
				"name":"Documentary Anthology",
				"first_air_date":"1950-01-01",
				"seasons":[
					{"season_number":1950,"episode_count":12,"name":"Season 1950","air_date":"1950-01-01"},
					{"season_number":2024,"episode_count":20,"name":"Season 2024","air_date":"2024-01-10"},
					{"season_number":500,"episode_count":1,"name":"Garbage Season","air_date":"2024-01-01"}
				]
			}`), nil
		case strings.HasSuffix(req.URL.Path, "/3/tv/77001/season/2024"):
			return jsonResp(200, `{
				"season_number":2024,
				"name":"Season 2024",
				"episodes":[
					{"season_number":2024,"episode_number":5,"name":"Episode 5","air_date":"2024-02-07","overview":"Test"}
				]
			}`), nil
		default:
			return jsonResp(404, `{}`), nil
		}
	}))

	ctx := context.Background()
	det, err := c.TVDetails(ctx, 77001)
	if err != nil {
		t.Fatalf("TVDetails: %v", err)
	}
	if len(det.Seasons) != 2 || det.Seasons[0].SeasonNumber != 1950 || det.Seasons[1].SeasonNumber != 2024 {
		t.Fatalf("expected year-numbered seasons [1950, 2024] (and garbage 500 skipped), got %+v", det.Seasons)
	}

	se, err := c.TVSeason(ctx, 77001, 2024)
	if err != nil {
		t.Fatalf("TVSeason(2024): %v", err)
	}
	if len(se.Episodes) != 1 || se.Episodes[0].SeasonNumber != 2024 || se.Episodes[0].EpisodeNumber != 5 {
		t.Fatalf("unexpected Season 2024 episodes: %+v", se.Episodes)
	}

	if _, err := c.TVSeason(ctx, 77001, 500); !errors.Is(err, metadata.ErrTMDBNotFound) {
		t.Fatalf("expected season 500 rejected with ErrTMDBNotFound, got %v", err)
	}
}

func TestSmartHuntDoesNotCacheEmptyOnTransientOutageAndSetTMDBKeyClearsCache(t *testing.T) {
	var online atomic.Bool
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if !online.Load() {
			return jsonResp(503, `{}`), nil
		}
		if strings.Contains(req.URL.Path, "/3/tv/95396") {
			return jsonResp(200, `{"id":95396,"name":"Severance","first_air_date":"2022-02-18","seasons":[]}`), nil
		}
		return jsonResp(200, `{"results":[{"id":101,"title":"Dune","release_date":"2024-03-01","poster_path":"/p.jpg","vote_average":8.5}]}`), nil
	}))

	ctx := context.Background()
	if _, err := c.SmartHunt(ctx); err == nil {
		t.Fatalf("expected SmartHunt error while TMDB is returning 503")
	}

	// Negative-cache TVDetails while offline
	if _, err := c.TVDetails(ctx, 95396); !errors.Is(err, metadata.ErrTMDBUnavailable) {
		t.Fatalf("expected ErrTMDBUnavailable while offline, got %v", err)
	}

	// Bring TMDB back online: SmartHunt must recover immediately (no 20m empty cache poisoning!)
	online.Store(true)
	hits, err := c.SmartHunt(ctx)
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected SmartHunt to recover immediately after outage, got len=%d err=%v", len(hits), err)
	}

	// Saving a fresh TMDB key must clear the 2-minute negative TVDetails cache immediately.
	if err := c.SetTMDBKey(ctx, "fresh-valid-key-123456"); err != nil {
		t.Fatalf("SetTMDBKey: %v", err)
	}
	det, err := c.TVDetails(ctx, 95396)
	if err != nil || det.Name != "Severance" {
		t.Fatalf("expected TVDetails to succeed immediately after SetTMDBKey, got det=%+v err=%v", det, err)
	}
}

func TestPosterlessSearchAllowedAndLocaleCacheIsolation(t *testing.T) {
	c := newTestMetaClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		lang := req.URL.Query().Get("language")
		if strings.HasSuffix(req.URL.Path, "/3/movie/popular") {
			return jsonResp(200, `{"results":[
				{"id":1,"title":"Has Poster","release_date":"2026-01-01","poster_path":"/ok.jpg"},
				{"id":2,"title":"No Poster Yet","release_date":"2027-01-01","poster_path":null}
			]}`), nil
		}
		if lang == "es-ES" {
			return jsonResp(200, `{"results":[{"id":2,"title":"Sin Póster Todavía","release_date":"2027-01-01","poster_path":null}]}`), nil
		}
		return jsonResp(200, `{"results":[{"id":2,"title":"No Poster Yet","release_date":"2027-01-01","poster_path":null}]}`), nil
	}))

	ctxEN := metadata.WithLanguage(context.Background(), "en")
	ctxES := metadata.WithLanguage(context.Background(), "es")

	// Carousels (PopularMovies) keep poster filter for crisp UI cards.
	pop, err := c.PopularMovies(ctxEN)
	if err != nil || len(pop) != 1 || pop[0].TMDBID != 1 {
		t.Fatalf("expected PopularMovies to keep only postered items, got %+v err=%v", pop, err)
	}

	// Explicit search / scanner lookup returns posterless upcoming titles cleanly.
	hitsEN, err := c.SearchMovieYear(ctxEN, "No Poster Yet", 2027)
	if err != nil || len(hitsEN) != 1 || hitsEN[0].Title != "No Poster Yet" || hitsEN[0].PosterURL != "" {
		t.Fatalf("expected posterless SearchMovieYear hit in EN, got %+v err=%v", hitsEN, err)
	}

	// Spanish lookup must NOT get the cached English title!
	hitsES, err := c.SearchMovieYear(ctxES, "No Poster Yet", 2027)
	if err != nil || len(hitsES) != 1 || hitsES[0].Title != "Sin Póster Todavía" {
		t.Fatalf("expected locale-isolated ES result, got %+v err=%v", hitsES, err)
	}
}
