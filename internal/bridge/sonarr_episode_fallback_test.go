package bridge_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func TestSonarrImportKeepsEpisodeListsAfterOneSeriesHasNone(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Pioneer Lab/Season 01/Pioneer Lab - S01E01 - Pilot.mkv")
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[
		 {"id":6,"title":"Gone Show","year":2001,"tvdbId":444,"monitored":true,"qualityProfileId":4,"path":"/tv/Gone Show","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true}]},
		 {"id":7,"title":"Pioneer Lab","year":2010,"tvdbId":555,"monitored":true,"qualityProfileId":4,"path":"/tv/Pioneer Lab","rootFolderPath":"/tv",
		  "seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"totalEpisodeCount":2,"episodeFileCount":1}}]}]`,
		// Series 6 has no episode route: the fake answers 404 for it.
		"/api/v3/episode?seriesId=7": `[
		 {"seasonNumber":1,"episodeNumber":1,"title":"Pilot","airDate":"2010-03-01","monitored":true,"hasFile":true,"episodeFileId":10},
		 {"seasonNumber":1,"episodeNumber":2,"title":"Second","airDate":"2010-03-08","monitored":true,"hasFile":false}]`,
		"/api/v3/episodefile?seriesId=7": `[{"id":10,"path":"/tv/Pioneer Lab/Season 01/Pioneer Lab - S01E01 - Pilot.mkv"}]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()
	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 2 || rep.FilesFound != 1 || rep.FilesLinked != 1 {
		t.Fatalf("imported = %d, files_found = %d, files_linked = %d, want 2, 1, 1", rep.Imported, rep.FilesFound, rep.FilesLinked)
	}
	linked := e.count(t, `SELECT COUNT(*) FROM episodes e JOIN titles t ON t.id = e.title_id WHERE t.title = 'Pioneer Lab' AND e.file_path != ''`)
	total := e.count(t, `SELECT COUNT(*) FROM episodes e JOIN titles t ON t.id = e.title_id WHERE t.title = 'Pioneer Lab'`)
	if linked != 1 || total != 2 {
		t.Fatalf("Pioneer Lab has %d linked of %d episodes, want 1 of 2 as the other app lists them", linked, total)
	}
	if asked := episodeCalls(fake); asked != 2 {
		t.Fatalf("episode lists asked for = %d, want one per series", asked)
	}
	noted := false
	for _, r := range rep.SkipReasons {
		noted = noted || strings.Contains(r, "Gone Show")
	}
	if !noted {
		t.Fatalf("the report does not say Gone Show came over without its episode list: %v", rep.SkipReasons)
	}
}

func TestSonarrImportStopsAskingAnAPIWithoutEpisodeLists(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[
		 {"id":1,"title":"Show A","year":2001,"tvdbId":801,"seasons":[{"seasonNumber":1}]},
		 {"id":2,"title":"Show B","year":2002,"tvdbId":802,"seasons":[{"seasonNumber":1}]},
		 {"id":3,"title":"Show C","year":2003,"tvdbId":803,"seasons":[{"seasonNumber":1}]},
		 {"id":4,"title":"Show D","year":2004,"tvdbId":804,"seasons":[{"seasonNumber":1}]},
		 {"id":5,"title":"Show E","year":2005,"tvdbId":805,"seasons":[{"seasonNumber":1}]}]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()
	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil || rep.Imported != 5 {
		t.Fatalf("imported = %d, err = %v, want 5", rep.Imported, err)
	}
	if asked := episodeCalls(fake); asked != 3 {
		t.Fatalf("episode lists asked for = %d, want 3 before giving up on this API", asked)
	}
}
