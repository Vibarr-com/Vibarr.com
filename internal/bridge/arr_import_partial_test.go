package bridge_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
)

// manyMovies builds a Radarr answer of n movies that all have a file under /movies.
func manyMovies(n int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"title":"Film %04d","year":2001,"tmdbId":%d,"monitored":true,"qualityProfileId":4,"path":"/movies/Film %04d (2001)","rootFolderPath":"/movies","hasFile":true,"movieFile":{"path":"/movies/Film %04d (2001)/Film %04d (2001) Bluray-1080p.mkv"}}`, i, 900000+i, i, i, i)
	}
	b.WriteString("]")
	return b.String()
}

func manyMoviesEnv(t *testing.T, n int) (*importEnv, *httptest.Server) {
	t.Helper()
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	for i := 1; i <= n; i++ {
		e.file(t, fmt.Sprintf("Film %04d (2001)/Film %04d (2001) Bluray-1080p.mkv", i, i))
	}
	fake := radarrFake()
	fake.routes["/api/v3/movie"] = manyMovies(n)
	srv := httptest.NewServer(fake.handler("Radarr"))
	t.Cleanup(srv.Close)
	return e, srv
}

const monitoredWithoutFile = `SELECT COUNT(*) FROM slots s JOIN titles t ON t.id = s.title_id WHERE t.monitored = 1 AND s.status = 'missing'`

func TestRadarrImportThatFailsPartWayLinksAndCanUndoWhatItSaved(t *testing.T) {
	e, srv := manyMoviesEnv(t, 300)
	// Any write error in the second batch of titles.
	if _, err := e.dbm.Main.Exec(`CREATE TRIGGER fail_later_batch BEFORE INSERT ON slots
		WHEN (SELECT title FROM titles WHERE id = NEW.title_id) = 'Film 0250'
		BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}

	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err == nil {
		t.Fatalf("expected the import to fail, report = %+v", rep)
	}
	saved := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`)
	if saved != 200 || rep.Imported != 200 {
		t.Fatalf("saved titles = %d, report imported = %d, want the first 200", saved, rep.Imported)
	}
	if n := e.count(t, monitoredWithoutFile); n != 0 {
		t.Fatalf("%d saved titles are monitored with no file although every file is on disk", n)
	}
	if linked := e.count(t, `SELECT COUNT(*) FROM slots WHERE file_path != ''`); linked != 200 || rep.FilesLinked != 200 {
		t.Fatalf("linked files = %d, report = %d, want 200", linked, rep.FilesLinked)
	}
	if !rep.CanUndo {
		t.Fatal("the report does not offer undo for the titles that were saved")
	}
	undo, err := e.bridge.UndoLastImport(context.Background())
	if err != nil || undo.Titles != 200 {
		t.Fatalf("undo = %+v, err = %v, want the 200 saved titles removed", undo, err)
	}
	if left := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`); left != 0 {
		t.Fatalf("%d titles left after undo", left)
	}
}

func TestRadarrImportFinishesAfterTheRequestEnds(t *testing.T) {
	const n = 600
	e, srv := manyMoviesEnv(t, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var c int
			_ = e.dbm.Main.QueryRow(`SELECT COUNT(*) FROM titles`).Scan(&c)
			if c > 0 {
				cancel() // the browser tab closes or a proxy gives up
				return
			}
		}
	}()
	rep, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	cancel()
	<-done
	if err != nil {
		t.Fatalf("import stopped when the request ended: %v", err)
	}
	if saved := e.count(t, `SELECT COUNT(*) FROM titles WHERE media_type = 'movie'`); saved != n || rep.Imported != n {
		t.Fatalf("saved titles = %d, report imported = %d, want %d", saved, rep.Imported, n)
	}
	if missing := e.count(t, monitoredWithoutFile); missing != 0 {
		t.Fatalf("%d titles are monitored with no file although every file is on disk", missing)
	}
	if !rep.CanUndo {
		t.Fatal("no undo offered")
	}
}

func TestRadarrImportLinksFilesAfterTheRequestEnds(t *testing.T) {
	const n = 200
	e, srv := manyMoviesEnv(t, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var c int
			_ = e.dbm.Main.QueryRow(`SELECT COUNT(*) FROM titles`).Scan(&c)
			if c == n {
				cancel()
				return
			}
		}
	}()
	rep, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	cancel()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if missing := e.count(t, monitoredWithoutFile); missing != 0 || rep.FilesLinked != n {
		t.Fatalf("%d titles are monitored with no file, files_linked = %d, want 0 and %d; reasons=%v", missing, rep.FilesLinked, n, rep.SkipReasons)
	}
}
