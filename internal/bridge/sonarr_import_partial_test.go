package bridge_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func manySeries(n int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":%d,"title":"Show %04d","year":2001,"tvdbId":%d,"monitored":true,"qualityProfileId":4,"path":"/tv/Show %04d","rootFolderPath":"/tv","seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"totalEpisodeCount":1}}]}`, i, i, 700000+i, i)
	}
	b.WriteString("]")
	return b.String()
}

func TestSonarrImportThatFailsPartWayKeepsUndoAndARetryAddsOnlyTheRest(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series":         manySeries(150),
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_later_batch BEFORE INSERT ON episodes
		WHEN (SELECT title FROM titles WHERE id = NEW.title_id) = 'Show 0120'
		BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	in := bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"}
	const seriesCount = `SELECT COUNT(*) FROM titles WHERE media_type = 'tv'`

	rep, err := e.bridge.Migrate(ctx, in)
	if err == nil {
		t.Fatalf("expected the import to fail, report = %+v", rep)
	}
	if saved := e.count(t, seriesCount); saved != 100 || rep.Imported != 100 || !rep.CanUndo {
		t.Fatalf("saved = %d, report imported = %d, can undo = %v, want the first 100 with undo", saved, rep.Imported, rep.CanUndo)
	}
	if _, err := e.dbm.Main.Exec(`DROP TRIGGER fail_later_batch`); err != nil {
		t.Fatal(err)
	}
	retry, err := e.bridge.Migrate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Imported != 50 || retry.Existing != 100 {
		t.Fatalf("retry imported = %d, existing = %d, want 50 and 100", retry.Imported, retry.Existing)
	}
	if n := e.count(t, seriesCount); n != 150 {
		t.Fatalf("series after the retry = %d, want 150", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM (SELECT tvdb_id FROM titles WHERE media_type = 'tv' GROUP BY tvdb_id HAVING COUNT(*) > 1)`); n != 0 {
		t.Fatalf("%d series are in the library twice", n)
	}
	if !retry.CanUndo {
		t.Fatal("no undo offered after the retry")
	}
	undo, err := e.bridge.UndoLastImport(ctx)
	if err != nil || undo.Titles != 150 {
		t.Fatalf("undo = %+v, err = %v, want everything both attempts added taken back", undo, err)
	}
	if n := e.count(t, seriesCount); n != 0 {
		t.Fatalf("%d series left after undo", n)
	}
}
