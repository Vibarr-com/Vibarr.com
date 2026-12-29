package bridge_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func TestProwlarrPreviewRerunAndUndo(t *testing.T) {
	e := newImportEnv(t)
	fake := &fakeArr{routes: map[string]string{
		"/api/v1/system/status": `{"appName":"Prowlarr","version":"1.0.0"}`,
		"/api/v1/indexer": `[
 {"id":1,"name":"Usenet One","protocol":"usenet","enable":true},
 {"id":2,"name":"Torrent Two","protocol":"torrent","enable":true},
 {"id":3,"name":"Switched Off","protocol":"usenet","enable":false}]`,
	}}
	srv := httptest.NewServer(fake.handler("Prowlarr"))
	defer srv.Close()
	ctx := context.Background()
	in := bridge.MigrateInput{App: "prowlarr", BaseURL: srv.URL, APIKey: "lab-key"}

	preview := in
	preview.DryRun = true
	pre, err := e.bridge.Migrate(ctx, preview)
	if err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM indexers`); n != 0 {
		t.Fatalf("preview added %d indexers", n)
	}
	rep, err := e.bridge.Migrate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Imported != 2 || rep.Imported != 2 || pre.Skipped != rep.Skipped || pre.Disabled != 1 || !rep.CanUndo {
		t.Fatalf("preview = %+v, import = %+v", pre, rep)
	}
	again, err := e.bridge.Migrate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if again.Imported != 0 || again.Existing != 2 {
		t.Fatalf("second run = %+v, want nothing added and 2 already there", again)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM indexers`); n != 2 {
		t.Fatalf("indexers after the second run = %d, want 2", n)
	}
	undo, err := e.bridge.UndoLastImport(ctx)
	if err != nil || undo.Indexers != 2 {
		t.Fatalf("undo = %+v, err = %v", undo, err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM indexers`); n != 0 {
		t.Fatalf("indexers after undo = %d", n)
	}
	if got := fake.nonGet(); len(got) != 0 {
		t.Fatalf("import wrote to Prowlarr: %v", got)
	}
}

func TestUndoKeepsIndexersThatAreLeftWhenARemovalFails(t *testing.T) {
	e := newImportEnv(t)
	fake := &fakeArr{routes: map[string]string{
		"/api/v1/system/status": `{"appName":"Prowlarr","version":"1.0.0"}`,
		"/api/v1/indexer": `[
 {"id":1,"name":"Usenet One","protocol":"usenet","enable":true},
 {"id":2,"name":"Torrent Two","protocol":"torrent","enable":true}]`,
	}}
	srv := httptest.NewServer(fake.handler("Prowlarr"))
	defer srv.Close()
	ctx := context.Background()
	if _, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "prowlarr", BaseURL: srv.URL, APIKey: "lab-key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_one_removal BEFORE DELETE ON indexers
		WHEN OLD.name = 'Torrent Two' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	first, err := e.bridge.UndoLastImport(ctx)
	if err == nil || first.Indexers != 1 {
		t.Fatalf("first undo = %+v, err = %v, want one indexer removed and an error for the other", first, err)
	}
	if _, err := e.dbm.Main.Exec(`DROP TRIGGER fail_one_removal`); err != nil {
		t.Fatal(err)
	}
	second, err := e.bridge.UndoLastImport(ctx)
	if err != nil || second.Indexers != 1 {
		t.Fatalf("second undo = %+v, err = %v, want the indexer that was left removed", second, err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM indexers`); n != 0 {
		t.Fatalf("%d imported indexers are still there", n)
	}
}
