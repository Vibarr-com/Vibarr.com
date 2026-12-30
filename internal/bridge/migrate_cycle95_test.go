package bridge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestMigratePreservesMonitoredStateAndPostersFromRadarrAndSonarr(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	idxSvc := indexers.NewService(dbm, movSvc)
	br := bridge.NewService(movSvc, tvSvc, idxSvc)

	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"appName": "Radarr", "version": "5.14.0"})
		case "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"title": "Dune", "year": 2021, "tmdbId": 438631, "overview": "Desert epic", "monitored": false,
					"images": []map[string]string{
						{"coverType": "fanart", "remoteUrl": "https://image.tmdb.org/t/p/original/fanart.jpg"},
						{"coverType": "poster", "remoteUrl": "https://image.tmdb.org/t/p/original/dune.jpg"},
					},
				},
				{
					"title": "Arrival", "year": 2016, "tmdbId": 329865, "overview": "First contact", "monitored": true,
				},
			})
		}
	}))
	defer radarrSrv.Close()

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"appName": "Sonarr", "version": "4.0.9"})
		case "/api/v3/series":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"title": "Completed Show", "year": 2015, "tmdbId": 1001, "tvdbId": 2001, "monitored": false,
					"images":  []map[string]string{{"coverType": "poster", "remoteUrl": "https://image.tmdb.org/t/p/original/show.jpg"}},
					"seasons": []map[string]any{{"seasonNumber": 1, "statistics": map[string]int{"totalEpisodeCount": 6}}},
				},
				{
					"title": "Active Show", "year": 2024, "tmdbId": 1002, "tvdbId": 2002, "monitored": true,
					"images":  []map[string]string{{"coverType": "poster", "remoteUrl": "https://untrusted.example/tracker.jpg"}},
					"seasons": []map[string]any{{"seasonNumber": 1, "statistics": map[string]int{"totalEpisodeCount": 4}}},
				},
			})
		}
	}))
	defer sonarrSrv.Close()

	ctx := context.Background()
	rRep, err := br.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: radarrSrv.URL, APIKey: "k1"})
	if err != nil || rRep.Imported != 2 {
		t.Fatalf("radarr migrate = (%+v, %v), want 2 imported", rRep, err)
	}
	sRep, err := br.Migrate(ctx, bridge.MigrateInput{App: "sonarr", BaseURL: sonarrSrv.URL, APIKey: "k2"})
	if err != nil || sRep.Imported != 2 {
		t.Fatalf("sonarr migrate = (%+v, %v), want 2 imported", sRep, err)
	}

	movs, err := movSvc.ListMovies(ctx)
	if err != nil || len(movs) != 2 {
		t.Fatalf("ListMovies = (%d, %v)", len(movs), err)
	}
	for _, m := range movs {
		if m.Title == "Dune" {
			if m.Monitored {
				t.Fatalf("Dune should preserve monitored=false from Radarr")
			}
			if m.PosterURL != "https://image.tmdb.org/t/p/original/dune.jpg" {
				t.Fatalf("Dune PosterURL = %q, want remote poster", m.PosterURL)
			}
		}
		if m.Title == "Arrival" && !m.Monitored {
			t.Fatalf("Arrival should preserve monitored=true from Radarr")
		}
	}

	series, err := tvSvc.ListSeries(ctx)
	if err != nil || len(series) != 2 {
		t.Fatalf("ListSeries = (%d, %v)", len(series), err)
	}
	for _, sr := range series {
		if sr.Title == "Completed Show" {
			if sr.Monitored {
				t.Fatalf("Completed Show should preserve monitored=false from Sonarr")
			}
			if sr.PosterURL != "https://image.tmdb.org/t/p/original/show.jpg" {
				t.Fatalf("Completed Show PosterURL = %q, want TMDB poster", sr.PosterURL)
			}
		}
		if sr.Title == "Active Show" {
			if !sr.Monitored {
				t.Fatalf("Active Show should preserve monitored=true from Sonarr")
			}
			if sr.PosterURL != "" {
				t.Fatalf("Active Show untrusted poster URL should be stripped, got %q", sr.PosterURL)
			}
		}
	}
}
