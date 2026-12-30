package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func newForwardTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	return NewService(dbm)
}

func TestForwardSonarrIgnoresUnrelatedIDLookupHits(t *testing.T) {
	ctx := context.Background()
	svc := newForwardTestService(t)
	var postedTVDB atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/tv"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":2}]`))
		case r.URL.Path == "/api/v3/series/lookup":
			if r.URL.Query().Get("term") == "tmdb:95396" {
				_, _ = w.Write([]byte(`[{"title":"Unrelated Show","year":2010,"tvdbId":111,"tmdbId":222,"titleSlug":"unrelated-show"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"title":"Severance","year":2022,"tvdbId":371980,"tmdbId":95396,"titleSlug":"severance"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/series":
			var body struct {
				TVDBID int64 `json:"tvdbId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedTVDB.Store(body.TVDBID)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":5}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	if _, err := svc.Create(ctx, CreateInput{AppType: "sonarr", Name: "S", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "tv", TMDBID: 95396, Title: "Severance", Year: 2022})
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	if got := postedTVDB.Load(); got != 371980 {
		t.Fatalf("added tvdb %d, want 371980 (result %+v)", got, res[0])
	}
}

func TestForwardRadarrDoesNotAddDifferentMovie(t *testing.T) {
	ctx := context.Background()
	svc := newForwardTestService(t)
	var posted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		case r.URL.Path == "/api/v3/movie/lookup/tmdb":
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/api/v3/movie/lookup":
			_, _ = w.Write([]byte(`[{"title":"Dune: Part Two","year":2024,"tmdbId":693134,"titleSlug":"dune-part-two-693134"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			posted.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":7}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "R", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", TMDBID: 438631, Title: "Dune", Year: 2021})
	if posted.Load() != 0 {
		t.Fatalf("a different movie was added: %+v", res)
	}
	if len(res) != 1 || res[0].OK {
		t.Fatalf("want one failed result, got %+v", res)
	}
}

func TestForwardSkipsSameTitleWithOtherTMDBID(t *testing.T) {
	ctx := context.Background()
	svc := newForwardTestService(t)
	var posted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/media"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		case r.URL.Path == "/api/v3/movie/lookup/tmdb":
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/api/v3/movie/lookup":
			_, _ = w.Write([]byte(`[{"title":"Dracula","year":2020,"tmdbId":500,"titleSlug":"dracula-500"}]`))
		case r.URL.Path == "/api/v3/series/lookup":
			_, _ = w.Write([]byte(`[{"title":"Dracula","year":2020,"tvdbId":600,"tmdbId":700,"titleSlug":"dracula"}]`))
		case r.Method == http.MethodPost:
			posted.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":9}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "R", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateInput{AppType: "sonarr", Name: "S", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", TMDBID: 123, Title: "Dracula", Year: 2020})
	svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "tv", TMDBID: 456, Title: "Dracula", Year: 2020})
	if n := posted.Load(); n != 0 {
		t.Fatalf("%d titles with another TMDB id were added", n)
	}
}

func TestForwardRadarrPrefersExactTMDBMatchOverZeroTMDBHit(t *testing.T) {
	ctx := context.Background()
	svc := newForwardTestService(t)
	var postedTMDB atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		case r.URL.Path == "/api/v3/movie/lookup/tmdb":
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/api/v3/movie/lookup":
			_, _ = w.Write([]byte(`[{"title":"Arrival","year":2016,"tmdbId":0,"titleSlug":"arrival-0"},{"title":"Arrival","year":2016,"tmdbId":329865,"titleSlug":"arrival-329865"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			var body struct {
				TMDBID int64 `json:"tmdbId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedTMDB.Store(body.TMDBID)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":11,"title":"Arrival"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "R", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", TMDBID: 329865, Title: "Arrival", Year: 2016})
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("expected successful forward, got %+v", res)
	}
	if got := postedTMDB.Load(); got != 329865 {
		t.Fatalf("posted tmdbId = %d, want 329865", got)
	}
}
