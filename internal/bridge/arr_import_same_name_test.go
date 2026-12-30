package bridge_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

const twoFilmsOneName = `[
 {"title":"Pinocchio","year":2022,"tmdbId":532639,"monitored":true,"qualityProfileId":4,"path":"/movies/Pinocchio (2022) A","rootFolderPath":"/movies","hasFile":false},
 {"title":"Pinocchio","year":2022,"tmdbId":555604,"monitored":true,"qualityProfileId":4,"path":"/movies/Pinocchio (2022) B","rootFolderPath":"/movies","hasFile":false}
]`

func migrateBoth(t *testing.T, e *importEnv, app, url string) (preview, done bridge.MigrateReport) {
	t.Helper()
	ctx := context.Background()
	preview, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: app, BaseURL: url, APIKey: "lab-key", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	done, err = e.bridge.Migrate(ctx, bridge.MigrateInput{App: app, BaseURL: url, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Imported != done.Imported || preview.Skipped != done.Skipped || preview.Existing != done.Existing {
		t.Fatalf("preview said added=%d skipped=%d existing=%d, the import did added=%d skipped=%d existing=%d (reasons %v)",
			preview.Imported, preview.Skipped, preview.Existing, done.Imported, done.Skipped, done.Existing, done.SkipReasons)
	}
	return preview, done
}

func TestRadarrImportAddsADifferentFilmWithTheSameNameAndYear(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	if _, err := e.dbm.Main.Exec(`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
		VALUES ('movie', 532639, 'Pinocchio', 2022, 1, 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	fake := radarrFake()
	fake.routes["/api/v3/movie"] = twoFilmsOneName
	srv := httptest.NewServer(fake.handler("Radarr"))
	defer srv.Close()

	_, done := migrateBoth(t, e, "radarr", srv.URL)
	if done.Imported != 1 || done.Existing != 1 {
		t.Fatalf("imported = %d, existing = %d, want the other film added and the known one matched", done.Imported, done.Existing)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'movie' AND tmdb_id = 555604`); n != 1 {
		t.Fatalf("the second film is in the library %d times, want 1", n)
	}
	_, again := migrateBoth(t, e, "radarr", srv.URL)
	if again.Imported != 0 || again.Existing != 2 {
		t.Fatalf("second run imported = %d, existing = %d, want 0 and 2", again.Imported, again.Existing)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`); n != 2 {
		t.Fatalf("titles after the second run = %d, want 2", n)
	}
}

func TestRadarrPreviewCountsARepeatedEntryWithoutAnIDOnce(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	fake := radarrFake()
	fake.routes["/api/v3/movie"] = `[
 {"title":"Home Video","year":1999,"tmdbId":0,"monitored":true,"qualityProfileId":4,"path":"/movies/Home Video (1999)","rootFolderPath":"/movies","hasFile":false},
 {"title":"home video","year":1999,"tmdbId":0,"monitored":true,"qualityProfileId":4,"path":"/movies/Home Video (1999) copy","rootFolderPath":"/movies","hasFile":false}
]`
	srv := httptest.NewServer(fake.handler("Radarr"))
	defer srv.Close()

	preview, done := migrateBoth(t, e, "radarr", srv.URL)
	if preview.Imported != 1 || done.Imported != 1 {
		t.Fatalf("preview added = %d, import added = %d, want 1 and 1", preview.Imported, done.Imported)
	}
}

func TestSonarrImportAddsADifferentSeriesWithTheSameNameAndYear(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[
 {"id":1,"title":"Kingdom","year":2019,"tmdbId":70593,"tvdbId":355774,"monitored":true,"qualityProfileId":4,"path":"/tv/Kingdom (2019) A","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"totalEpisodeCount":2}}]},
 {"id":2,"title":"Kingdom","year":2019,"tmdbId":99999,"tvdbId":111111,"monitored":true,"qualityProfileId":4,"path":"/tv/Kingdom (2019) B","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"totalEpisodeCount":2}}]}
]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()

	_, done := migrateBoth(t, e, "sonarr", srv.URL)
	if done.Imported != 2 {
		t.Fatalf("imported = %d, want both series (reasons %v)", done.Imported, done.SkipReasons)
	}
	_, again := migrateBoth(t, e, "sonarr", srv.URL)
	if again.Imported != 0 || again.Existing != 2 {
		t.Fatalf("second run imported = %d, existing = %d, want 0 and 2", again.Imported, again.Existing)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'tv'`); n != 2 {
		t.Fatalf("series after the second run = %d, want 2", n)
	}
}
