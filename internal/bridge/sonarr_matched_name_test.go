package bridge_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSonarrFilesOfAMatchedSeriesWithAnotherSpellingGoToThatSeries(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Pioneer Lab (2010)/Season 01/Pioneer Lab (2010) - S01E01 - Pilot.mkv")
	ctx := context.Background()
	if _, err := e.tv.AddSeries(ctx, tv.AddSeriesInput{Title: "Pioneer Lab", Year: 2010, TMDBID: 4242, TVDBID: 555, InitialSeasons: 1, EpsPerSeason: 1}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[{"id":7,"title":"Pioneer Lab (2010)","year":2011,"tvdbId":555,"monitored":true,"qualityProfileId":4,
		  "path":"/tv/Pioneer Lab (2010)","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true}]}]`,
		"/api/v3/episode?seriesId=7": `[
		 {"seasonNumber":1,"episodeNumber":1,"title":"Pilot","airDate":"2010-03-01","monitored":true,"hasFile":true,"episodeFileId":10}]`,
		"/api/v3/episodefile?seriesId=7": `[
		 {"id":10,"path":"/tv/Pioneer Lab (2010)/Season 01/Pioneer Lab (2010) - S01E01 - Pilot.mkv"}]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()

	rep, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Existing != 1 || rep.Imported != 0 {
		t.Fatalf("report = %+v, want the series matched", rep)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'tv'`); n != 1 {
		t.Fatalf("series in the library = %d, want the one that was there", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM episodes e JOIN titles t ON t.id = e.title_id
		WHERE t.tvdb_id = 555 AND e.season_number = 1 AND e.episode_number = 1 AND e.file_path != ''`); n != 1 {
		t.Fatalf("the file was not linked to the matched series (files_linked = %d, reasons %v)", rep.FilesLinked, rep.SkipReasons)
	}
	if rep.CanUndo {
		t.Fatal("undo offered although nothing was added")
	}
}
