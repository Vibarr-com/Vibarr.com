package bridge_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func TestRadarrImportHoldsTitlesWhoseFileCouldNotBeLinked(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Sintel (2010)/Sintel (2010) Bluray-1080p.mkv")
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()

	// Any write error while linking: a slot write that carries a file path fails.
	for _, ev := range []string{"INSERT", "UPDATE"} {
		if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_link_` + ev + ` BEFORE ` + ev + ` ON slots
			WHEN NEW.file_path != '' BEGIN SELECT RAISE(ABORT, 'simulated link failure'); END`); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := e.movie(t, "Sintel")
	if !ok {
		t.Fatal("Sintel was not imported")
	}
	if s.filePath != "" || rep.FilesLinked != 0 {
		t.Fatalf("the link was expected to fail: file %q, files_linked %d", s.filePath, rep.FilesLinked)
	}
	if s.monitored != 0 {
		t.Fatalf("Sintel's file is on disk (files_found=%d) but the title is monitored with no file, so it would be searched again; reasons=%v", rep.FilesFound, rep.SkipReasons)
	}
	// Big Buck Bunny's file is not in the library folder; Sintel's is but could not be linked.
	if rep.Kept != 2 {
		t.Fatalf("kept = %d, want 2: both titles held back from searching", rep.Kept)
	}
	// A title that never had a file keeps searching as the other app had it.
	if tos, ok := e.movie(t, "Tears of Steel"); !ok || tos.monitored != 1 {
		t.Fatalf("Tears of Steel = %+v (found %v), want it still monitored", tos, ok)
	}
}

func TestSonarrImportHoldsEpisodesWhoseFileCouldNotBeLinked(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Pioneer Lab/Season 01/Pioneer Lab - S01E01 - Pilot.mkv")
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[{"id":7,"title":"Pioneer Lab","year":2010,"tvdbId":555,"monitored":true,"qualityProfileId":4,"path":"/tv/Pioneer Lab","rootFolderPath":"/tv",
		  "seasons":[{"seasonNumber":1,"monitored":true}]}]`,
		"/api/v3/episode?seriesId=7": `[
		 {"seasonNumber":1,"episodeNumber":1,"title":"Pilot","airDate":"2010-03-01","monitored":true,"hasFile":true,"episodeFileId":10},
		 {"seasonNumber":1,"episodeNumber":2,"title":"Second","airDate":"2010-03-08","monitored":true,"hasFile":false}]`,
		"/api/v3/episodefile?seriesId=7": `[{"id":10,"path":"/tv/Pioneer Lab/Season 01/Pioneer Lab - S01E01 - Pilot.mkv"}]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_episode_link BEFORE UPDATE ON episodes
		WHEN NEW.file_path != '' BEGIN SELECT RAISE(ABORT, 'simulated link failure'); END`); err != nil {
		t.Fatal(err)
	}
	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	const episode = `SELECT COUNT(*) FROM episodes e JOIN titles t ON t.id = e.title_id WHERE t.title = 'Pioneer Lab' AND e.episode_number = ? AND e.monitored = ? AND e.file_path = ''`
	if rep.FilesFound != 1 || rep.FilesLinked != 0 {
		t.Fatalf("the link was expected to fail: files_found %d, files_linked %d", rep.FilesFound, rep.FilesLinked)
	}
	if e.count(t, episode, 1, 0) != 1 {
		t.Fatalf("episode 1 is on disk but still set to be searched; reasons=%v", rep.SkipReasons)
	}
	if e.count(t, episode, 2, 1) != 1 {
		t.Fatal("episode 2 never had a file and must stay monitored")
	}
	if rep.Kept != 1 {
		t.Fatalf("kept = %d, want 1", rep.Kept)
	}
}
