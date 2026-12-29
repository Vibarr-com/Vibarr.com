package bridge_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func TestSonarrImportSkipsOneSeriesWithTooManyEpisodes(t *testing.T) {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= 5001; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"seasonNumber":%d,"episodeNumber":%d,"title":"Ep","airDate":"2001-01-01","monitored":true,"hasFile":false}`, 1+i/300, 1+i%300)
	}
	b.WriteString("]")
	routes := map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[
		 {"id":8,"title":"Daily Soap","year":1990,"tvdbId":556,"monitored":true,"qualityProfileId":4,"path":"/tv/Daily Soap","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true}]},
		 {"id":7,"title":"Small Show","year":2010,"tvdbId":555,"monitored":true,"qualityProfileId":4,"path":"/tv/Small Show","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true}]}]`,
		"/api/v3/episode?seriesId=7": `[{"seasonNumber":1,"episodeNumber":1,"title":"Pilot","airDate":"2010-03-01","monitored":true,"hasFile":false}]`,
		"/api/v3/episode?seriesId=8": b.String(),
	}
	for _, dry := range []bool{true, false} {
		e := newImportEnv(t)
		e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
		srv := httptest.NewServer((&fakeArr{routes: routes}).handler("Sonarr"))
		rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key", DryRun: dry})
		srv.Close()
		if err != nil {
			t.Fatalf("dry_run=%v: one long series stopped the whole run: %v", dry, err)
		}
		if rep.Imported != 1 || rep.Skipped != 1 {
			t.Fatalf("dry_run=%v: imported = %d, skipped = %d, want 1 and 1", dry, rep.Imported, rep.Skipped)
		}
		if len(rep.SkipReasons) != 1 || !strings.Contains(rep.SkipReasons[0], "Daily Soap") {
			t.Fatalf("dry_run=%v: skip reasons = %v, want one that names Daily Soap", dry, rep.SkipReasons)
		}
		if dry {
			continue
		}
		if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'tv' AND title = 'Small Show'`); n != 1 {
			t.Fatalf("Small Show rows = %d, want 1", n)
		}
		if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'tv' AND title = 'Daily Soap'`); n != 0 {
			t.Fatalf("Daily Soap rows = %d, want 0: it was reported as skipped", n)
		}
	}
}

func TestSonarrImportStopsWhenEpisodeListsKeepFailing(t *testing.T) {
	var series []string
	for i := 1; i <= 6; i++ {
		series = append(series, fmt.Sprintf(`{"id":%d,"title":"Show %d","year":2010,"tvdbId":%d,"monitored":true,"qualityProfileId":4,"path":"/tv/Show %d","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true}]}`, i, i, 700+i, i))
	}
	routes := map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series":         "[" + strings.Join(series, ",") + "]",
	}
	for i := 1; i <= 6; i++ {
		routes[fmt.Sprintf("/api/v3/episode?seriesId=%d", i)] = `{"not":"a list"}`
	}
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	fake := &fakeArr{routes: routes}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()
	if _, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"}); err == nil {
		t.Fatal("expected an error when every episode list is unreadable")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'tv'`); n != 0 {
		t.Fatalf("%d series were saved from a run that failed", n)
	}
	if asked := episodeCalls(fake); asked > 3 {
		t.Fatalf("%d episode lists were asked for after they kept failing, want at most 3", asked)
	}
}

func episodeCalls(f *fakeArr) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.methods {
		if strings.HasSuffix(m, "/api/v3/episode") {
			n++
		}
	}
	return n
}
