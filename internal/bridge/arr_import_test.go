package bridge_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

const radarrProfiles = `[
 {"id":4,"name":"HD-1080p","cutoff":7,"items":[
   {"quality":{"id":1,"name":"SDTV","source":"tv","resolution":480},"allowed":false},
   {"quality":{"id":7,"name":"Bluray-1080p","source":"bluray","resolution":1080},"allowed":true},
   {"id":1002,"name":"WEB 1080p","allowed":true,"items":[{"quality":{"id":3,"name":"WEBDL-1080p","source":"webdl","resolution":1080},"allowed":false}]}]},
 {"id":5,"name":"Ultra-HD","cutoff":31,"items":[
   {"quality":{"id":31,"name":"Remux-2160p","source":"bluray","resolution":2160,"modifier":"remux"},"allowed":true},
   {"quality":{"id":18,"name":"WEBDL-2160p","source":"webdl","resolution":2160},"allowed":true}]},
 {"id":1,"name":"Any","cutoff":1,"items":[
   {"quality":{"id":1,"name":"SDTV","source":"tv","resolution":480},"allowed":true},
   {"quality":{"id":7,"name":"Bluray-1080p","source":"bluray","resolution":1080},"allowed":true},
   {"quality":{"id":19,"name":"Bluray-2160p","source":"bluray","resolution":2160},"allowed":true}]}
]`

// fakeArr serves a fixed set of JSON answers and remembers every request method it saw.
type fakeArr struct {
	mu      sync.Mutex
	methods []string
	routes  map[string]string
}

func (f *fakeArr) handler(appName string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.methods = append(f.methods, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		if r.Header.Get("X-Api-Key") != "lab-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		key := r.URL.Path
		if q := r.URL.RawQuery; q != "" {
			key += "?" + q
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/system/status" {
			_, _ = w.Write([]byte(`{"appName":"` + appName + `","version":"5.0.0"}`))
			return
		}
		body, ok := f.routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	})
}

func (f *fakeArr) nonGet() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.methods {
		if !strings.HasPrefix(m, "GET ") {
			out = append(out, m)
		}
	}
	return out
}

type importEnv struct {
	dbm    *db.Manager
	bridge *bridge.Service
	tv     *tv.Service
	lib    string
	roots  []bridge.LibraryRoot
}

func newImportEnv(t *testing.T) *importEnv {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	mSvc := movies.NewService(dbm)
	tSvc := tv.NewService(dbm)
	e := &importEnv{dbm: dbm, tv: tSvc, lib: filepath.Join(dir, "lib")}
	e.bridge = bridge.NewService(mSvc, tSvc, indexers.NewService(dbm, mSvc))
	e.bridge.SetLibrary(dbm, func(context.Context) ([]bridge.LibraryRoot, error) { return e.roots, nil }, nil)
	if err := os.MkdirAll(e.lib, 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

// root records a main library folder at p, as the library service does on first start.
func (e *importEnv) root(t *testing.T, p string) bridge.LibraryRoot {
	t.Helper()
	const id = "0123456789abcdef0123456789abcdef"
	if _, err := e.dbm.Main.Exec(`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES (?, 'Main', ?, 1, 'now', 'now')
		ON CONFLICT(id) DO UPDATE SET path = excluded.path`, id, p); err != nil {
		t.Fatal(err)
	}
	return bridge.LibraryRoot{ID: id, MainID: id, Path: p}
}

func (e *importEnv) file(t *testing.T, rel string) string {
	t.Helper()
	p := filepath.Join(e.lib, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("video bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type movieRow struct {
	monitored int
	profile   string
	status    string
	filePath  string
}

func (e *importEnv) movie(t *testing.T, title string) (movieRow, bool) {
	t.Helper()
	var r movieRow
	err := e.dbm.Main.QueryRow(`SELECT t.monitored, s.profile, s.status, s.file_path FROM titles t JOIN slots s ON s.title_id = t.id
		WHERE t.media_type = 'movie' AND t.title = ?`, title).Scan(&r.monitored, &r.profile, &r.status, &r.filePath)
	return r, err == nil
}

func (e *importEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.dbm.Main.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func radarrFake() *fakeArr {
	return &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/movies"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/movie": `[
 {"title":"Sintel","year":2010,"tmdbId":45745,"monitored":true,"qualityProfileId":4,"path":"/movies/Sintel (2010)","rootFolderPath":"/movies",
  "hasFile":true,"movieFile":{"path":"/movies/Sintel (2010)/Sintel (2010) Bluray-1080p.mkv","relativePath":"Sintel (2010) Bluray-1080p.mkv"}},
 {"title":"Big Buck Bunny","year":2008,"tmdbId":10378,"monitored":true,"qualityProfileId":5,"path":"/movies/Big Buck Bunny (2008)","rootFolderPath":"/movies",
  "hasFile":true,"movieFile":{"path":"/movies/Big Buck Bunny (2008)/Big Buck Bunny (2008) WEBDL-2160p.mkv"}},
 {"title":"Tears of Steel","year":2012,"tmdbId":133701,"monitored":true,"qualityProfileId":1,"path":"/movies/Tears of Steel (2012)","rootFolderPath":"/movies","hasFile":false},
 {"title":"Night of the Living Dead","year":1968,"tmdbId":10331,"monitored":false,"qualityProfileId":4,"path":"/movies/Night of the Living Dead (1968)","hasFile":false,"tags":[2]}
]`,
	}}
}

func TestRadarrImportLinksFilesAndNeverRedownloadsOnes(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	sintel := e.file(t, "Sintel (2010)/Sintel (2010) Bluray-1080p.mkv")
	before, _ := os.Stat(sintel)
	fake := radarrFake()
	srv := httptest.NewServer(fake.handler("Radarr"))
	defer srv.Close()

	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 4 || rep.WithFiles != 2 || rep.FilesFound != 1 || rep.FilesLinked != 1 || rep.FilesMissing != 1 || rep.Kept != 1 || rep.Tagged != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Folders) != 1 || rep.Folders[0].Path != "/movies" || rep.Folders[0].VibarrPath != e.lib {
		t.Fatalf("folders = %+v", rep.Folders)
	}

	s, _ := e.movie(t, "Sintel")
	if s.status != "available" || s.filePath != "Sintel (2010)/Sintel (2010) Bluray-1080p.mkv" || s.profile != "1080p-direct" || s.monitored != 1 {
		t.Fatalf("Sintel = %+v, want its existing file linked", s)
	}
	b, _ := e.movie(t, "Big Buck Bunny")
	if b.monitored != 0 || b.profile != "2160p-dv-remux" {
		t.Fatalf("Big Buck Bunny = %+v, want not monitored (file exists but Vibarr cannot see it) with the 4K profile", b)
	}
	tos, _ := e.movie(t, "Tears of Steel")
	if tos.monitored != 1 || tos.status != "missing" || tos.profile != decision.DefaultProfileID {
		t.Fatalf("Tears of Steel = %+v", tos)
	}
	n, _ := e.movie(t, "Night of the Living Dead")
	if n.monitored != 0 {
		t.Fatalf("unmonitored title came over monitored: %+v", n)
	}
	if got := fake.nonGet(); len(got) != 0 {
		t.Fatalf("import wrote to the other app: %v", got)
	}
	after, err := os.Stat(sintel)
	if err != nil || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatalf("library file changed: %v", err)
	}
}

func TestImportPreviewChangesNothing(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Sintel (2010)/Sintel (2010) Bluray-1080p.mkv")
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()

	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.Imported != 4 || rep.FilesFound != 1 || rep.Kept != 1 || rep.CanUndo {
		t.Fatalf("preview report = %+v", rep)
	}
	if len(rep.Profiles) != 3 {
		t.Fatalf("profiles = %+v", rep.Profiles)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM titles"); n != 0 {
		t.Fatalf("preview added %d titles", n)
	}
}

func TestRerunAfterPathMappingLinksFilesWithoutDuplicates(t *testing.T) {
	e := newImportEnv(t)
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()
	ctx := context.Background()

	// First run: Vibarr has no library folder that holds Radarr's files.
	first, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil || first.Imported != 4 || first.Kept != 2 {
		t.Fatalf("first run = %+v err=%v", first, err)
	}

	// The owner adds the folder (seen by Vibarr under another path) and maps Radarr's path to it.
	other := filepath.Join(filepath.Dir(e.lib), "nas", "films")
	e.roots = []bridge.LibraryRoot{e.root(t, other)}
	for _, rel := range []string{"Sintel (2010)/Sintel (2010) Bluray-1080p.mkv", "Big Buck Bunny (2008)/Big Buck Bunny (2008) WEBDL-2160p.mkv"} {
		p := filepath.Join(other, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("v"), 0o644)
	}
	second, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key",
		PathMappings: []bridge.PathMapping{{From: "/movies", To: other}}})
	if err != nil {
		t.Fatal(err)
	}
	if second.Imported != 0 || second.Existing != 4 || second.FilesLinked != 2 {
		t.Fatalf("second run = %+v", second)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie'"); n != 4 {
		t.Fatalf("titles = %d, want 4 (no duplicates)", n)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM slots"); n != 4 {
		t.Fatalf("slots = %d, want 4 (files fill the imported slots)", n)
	}
	for _, title := range []string{"Sintel", "Big Buck Bunny"} {
		if m, _ := e.movie(t, title); m.status != "available" || m.monitored != 1 {
			t.Fatalf("%s after re-run = %+v, want linked and monitored again", title, m)
		}
	}
}

func TestMissingFilesChoice(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		imported   int
		bbbPresent bool
		bbbMonitor int
	}{
		{"skip", 2, false, 0},
		{"download", 4, true, 1},
	} {
		e := newImportEnv(t)
		srv := httptest.NewServer(radarrFake().handler("Radarr"))
		rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key", MissingFiles: tc.mode})
		srv.Close()
		if err != nil || rep.Imported != tc.imported {
			t.Fatalf("%s: report = %+v err=%v", tc.mode, rep, err)
		}
		m, ok := e.movie(t, "Big Buck Bunny")
		if ok != tc.bbbPresent || (ok && m.monitored != tc.bbbMonitor) {
			t.Fatalf("%s: Big Buck Bunny present=%v row=%+v", tc.mode, ok, m)
		}
	}
}

func TestUndoLastImportRemovesOnlyWhatItAdded(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	sintel := e.file(t, "Sintel (2010)/Sintel (2010) Bluray-1080p.mkv")
	ctx := context.Background()
	if _, err := e.tv.AddSeries(ctx, tv.AddSeriesInput{Title: "Already Here", Year: 2001, InitialSeasons: 1, EpsPerSeason: 1}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(radarrFake().handler("Radarr"))
	defer srv.Close()
	rep, err := e.bridge.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil || !rep.CanUndo {
		t.Fatalf("import = %+v err=%v", rep, err)
	}
	undo, err := e.bridge.UndoLastImport(ctx)
	if err != nil || undo.Titles != 4 {
		t.Fatalf("undo = %+v err=%v", undo, err)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM titles"); n != 1 {
		t.Fatalf("titles after undo = %d, want only the series that was there before", n)
	}
	if _, err := os.Stat(sintel); err != nil {
		t.Fatalf("undo touched a library file: %v", err)
	}
	if _, err := e.bridge.UndoLastImport(ctx); err != bridge.ErrNothingToUndo {
		t.Fatalf("second undo err = %v", err)
	}
}

func TestSonarrImportKeepsRealEpisodesSpecialsAndMonitoring(t *testing.T) {
	e := newImportEnv(t)
	e.roots = []bridge.LibraryRoot{e.root(t, e.lib)}
	e.file(t, "Pioneer Lab/Season 01/Pioneer Lab - S01E01E02 - Pilot.mkv")
	e.file(t, "Pioneer Lab/Specials/Pioneer Lab - S00E01 - Making Of.mkv")
	fake := &fakeArr{routes: map[string]string{
		"/api/v3/rootfolder":     `[{"path":"/tv"}]`,
		"/api/v3/qualityprofile": radarrProfiles,
		"/api/v3/series": `[{"id":7,"title":"Pioneer Lab","year":2010,"tvdbId":555,"monitored":true,"seriesType":"anime","qualityProfileId":4,
		  "path":"/tv/Pioneer Lab","rootFolderPath":"/tv","seasons":[{"seasonNumber":0,"monitored":false},{"seasonNumber":1,"monitored":true},{"seasonNumber":2,"monitored":false}]}]`,
		"/api/v3/episode?seriesId=7": `[
		 {"seasonNumber":0,"episodeNumber":1,"title":"Making Of","airDate":"2010-01-01","monitored":false,"hasFile":true,"episodeFileId":11},
		 {"seasonNumber":0,"episodeNumber":2,"title":"Bloopers","airDate":"2010-02-01","monitored":false,"hasFile":false},
		 {"seasonNumber":1,"episodeNumber":1,"absoluteEpisodeNumber":1,"title":"Pilot","airDate":"2010-03-01","monitored":true,"hasFile":true,"episodeFileId":10},
		 {"seasonNumber":1,"episodeNumber":2,"absoluteEpisodeNumber":2,"title":"Pilot Part 2","airDate":"2010-03-01","monitored":true,"hasFile":true,"episodeFileId":10},
		 {"seasonNumber":1,"episodeNumber":3,"absoluteEpisodeNumber":3,"title":"Third","airDate":"2099-01-01","monitored":true,"hasFile":false},
		 {"seasonNumber":2,"episodeNumber":1,"absoluteEpisodeNumber":4,"title":"Not Wanted","airDate":"2011-01-01","monitored":false,"hasFile":false}]`,
		"/api/v3/episodefile?seriesId=7": `[
		 {"id":10,"path":"/tv/Pioneer Lab/Season 01/Pioneer Lab - S01E01E02 - Pilot.mkv"},
		 {"id":11,"path":"/tv/Pioneer Lab/Specials/Pioneer Lab - S00E01 - Making Of.mkv"}]`,
	}}
	srv := httptest.NewServer(fake.handler("Sonarr"))
	defer srv.Close()

	rep, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "sonarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 1 || rep.Anime != 1 || rep.Specials != 1 || rep.EpisodesLeftOut != 2 || rep.FilesLinked != 2 {
		t.Fatalf("report = %+v", rep)
	}
	type ep struct {
		s, e, abs int
		status    string
		air, name string
	}
	rows, err := e.dbm.Main.Query("SELECT season_number, episode_number, absolute_number, status, air_date, name FROM episodes ORDER BY season_number, episode_number")
	if err != nil {
		t.Fatal(err)
	}
	var got []ep
	for rows.Next() {
		var x ep
		_ = rows.Scan(&x.s, &x.e, &x.abs, &x.status, &x.air, &x.name)
		got = append(got, x)
	}
	_ = rows.Close()
	want := []ep{
		{0, 1, 0, "available", "2010-01-01", "Making Of"},
		{1, 1, 1, "available", "2010-03-01", "Pilot"},
		{1, 2, 2, "available", "2010-03-01", "Pilot Part 2"},
		{1, 3, 3, "missing", "2099-01-01", "Third"},
	}
	if len(got) != len(want) {
		t.Fatalf("episodes = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("episode %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	var profile string
	_ = e.dbm.Main.QueryRow("SELECT profile FROM titles WHERE media_type = 'tv'").Scan(&profile)
	if profile != "1080p-direct" {
		t.Fatalf("series profile = %q", profile)
	}
	if got := fake.nonGet(); len(got) != 0 {
		t.Fatalf("import wrote to Sonarr: %v", got)
	}
}

func TestWrongAppIsNamedPlainly(t *testing.T) {
	e := newImportEnv(t)
	srv := httptest.NewServer((&fakeArr{routes: map[string]string{"/api/v3/series": `[]`}}).handler("Sonarr"))
	defer srv.Close()
	rep, err := e.bridge.TestConnection(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key"})
	if err != nil || rep.OK || !strings.Contains(rep.Detail, "not Radarr") || !strings.Contains(rep.Detail, "pick Sonarr") {
		t.Fatalf("detail = %q err=%v", rep.Detail, err)
	}
	if _, err := e.bridge.Migrate(context.Background(), bridge.MigrateInput{App: "radarr", BaseURL: srv.URL, APIKey: "lab-key", DryRun: true}); err == nil || !strings.Contains(err.Error(), "not Radarr") {
		t.Fatalf("migrate err = %v", err)
	}
}
