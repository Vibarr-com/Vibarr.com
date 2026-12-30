package bridge_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

func TestUndoCanBeRepeatedAfterItFailed(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()
	if _, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"}); err != nil {
		t.Fatal(err)
	}
	const movieCount = `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`
	imported := e.count(t, movieCount)
	if imported == 0 {
		t.Fatal("nothing was imported")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the undo request is dropped
	_, _ = e.bridge.UndoLastImport(ctx)

	rep, err := e.bridge.UndoLastImport(context.Background())
	if left := e.count(t, movieCount); left != 0 {
		t.Fatalf("%d of %d imported titles are still in the library; the second undo answered %+v, err = %v", left, imported, rep, err)
	}
	if _, err := e.bridge.UndoLastImport(context.Background()); err != bridge.ErrNothingToUndo {
		t.Fatalf("a finished undo must not be repeatable, err = %v", err)
	}
}

func TestUndoKeepsWhatIsLeftWhenARemovalFails(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()
	if _, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_one_removal BEFORE DELETE ON titles
		WHEN OLD.title = 'Big Buck Bunny' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	const movieCount = `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`
	first, err := e.bridge.UndoLastImport(context.Background())
	left := e.count(t, movieCount)
	if err == nil || left == 0 {
		t.Fatalf("the first undo was expected to stop part-way: %+v, %d titles left", first, left)
	}
	if _, err := e.dbm.Main.Exec(`DROP TRIGGER fail_one_removal`); err != nil {
		t.Fatal(err)
	}
	second, err := e.bridge.UndoLastImport(context.Background())
	if err != nil || second.Titles != left {
		t.Fatalf("second undo = %+v, err = %v, want the %d titles that were left removed", second, err, left)
	}
	if n := e.count(t, movieCount); n != 0 {
		t.Fatalf("%d imported titles are still in the library", n)
	}
}
