package bridge_test

import (
	"context"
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

func TestSonarrBatchExactSeasonsTVDBPostersAndDedup_Cycle119(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	mSvc := movies.NewService(dbm)
	tSvc := tv.NewService(dbm)
	iSvc := indexers.NewService(dbm, mSvc)
	bSvc := bridge.NewService(mSvc, tSvc, iSvc)

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Sonarr","version":"4.0.16"}`))
		case "/api/v3/series":
			_, _ = w.Write([]byte(`[
				{
					"title": "Pawn Stars",
					"year": 2009,
					"tmdbId": 22582,
					"tvdbId": 107511,
					"overview": "Pawn shop reality series.",
					"monitored": true,
					"images": [{"coverType":"poster","remoteUrl":"https://artworks.thetvdb.com/banners/v4/series/107511/posters/abc123.jpg"}],
					"seasons": [
						{"seasonNumber": 0, "statistics": {"totalEpisodeCount": 5}},
						{"seasonNumber": 2009, "statistics": {"totalEpisodeCount": 4}},
						{"seasonNumber": 2010, "statistics": {"totalEpisodeCount": 2}}
					]
				},
				{
					"title": "Taken (2017)",
					"year": 2017,
					"tmdbId": 0,
					"tvdbId": 311892,
					"overview": "No TMDB ID, TVDB only.",
					"monitored": false,
					"images": [{"coverType":"poster","remoteUrl":"https://artworks.thetvdb.com/banners/posters/311892-1.jpg"}],
					"seasons": [
						{"seasonNumber": 1, "statistics": {"totalEpisodeCount": 3}}
					]
				}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sonarrSrv.Close()

	// Verify SafePosterURL allows TVDB HTTPS banners and rejects bad schemes/traversal/queries.
	if got := db.SafePosterURL("https://artworks.thetvdb.com/banners/v4/series/107511/posters/abc123.jpg"); got == "" {
		t.Fatal("expected canonical TVDB artwork URL accepted by SafePosterURL")
	}
	if got := db.SafePosterURL("http://artworks.thetvdb.com/banners/abc.jpg"); got != "" {
		t.Fatalf("expected plain HTTP TVDB URL rejected, got %q", got)
	}
	if got := db.SafePosterURL("https://artworks.thetvdb.com/banners/../secret.jpg"); got != "" {
		t.Fatalf("expected traversal TVDB URL rejected, got %q", got)
	}

	in := bridge.MigrateInput{App: "sonarr", BaseURL: sonarrSrv.URL, APIKey: "k"}
	rep, err := bSvc.Migrate(ctx, in)
	if err != nil || rep.Imported != 2 || rep.Skipped != 0 {
		t.Fatalf("first Migrate failed: rep=%+v err=%v", rep, err)
	}

	series, err := tSvc.ListSeries(ctx)
	if err != nil || len(series) != 2 {
		t.Fatalf("ListSeries = (%d, %v)", len(series), err)
	}
	for _, sr := range series {
		if sr.PosterURL == "" {
			t.Errorf("series %q lost TVDB poster URL", sr.Title)
		}
		if sr.Title == "Pawn Stars" {
			// Exact 4 + 2 = 6 episodes (zero phantom episodes!) with real season numbers 2009 and 2010!
			if len(sr.Episodes) != 6 {
				t.Fatalf("Pawn Stars expected exact 6 episodes, got %d", len(sr.Episodes))
			}
			if sr.Episodes[0].SeasonNumber != 2009 || sr.Episodes[5].SeasonNumber != 2010 {
				t.Fatalf("Pawn Stars lost year-numbered seasons: first=%d last=%d", sr.Episodes[0].SeasonNumber, sr.Episodes[5].SeasonNumber)
			}
		}
	}

	// Re-migrating is 100% idempotent even for TVDB-only shows (tmdbId=0).
	rep2, err := bSvc.Migrate(ctx, in)
	if err != nil || rep2.Imported != 0 || rep2.Skipped != 2 {
		t.Fatalf("re-migrate must skip both duplicates, got rep=%+v err=%v", rep2, err)
	}
}
