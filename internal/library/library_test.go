package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

type fixture struct {
	t       *testing.T
	dbm     *db.Manager
	svc     *Service
	base    string
	main    string
	staging string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	base := filepath.Join(dir, "disks")
	f := &fixture{t: t, dbm: dbm, base: base, main: filepath.Join(base, "media"), staging: filepath.Join(base, "staging")}
	for _, p := range []string{f.main, f.staging} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.svc = New(dbm, Options{
		MainPath:       func(context.Context) string { return f.main },
		ProtectedPaths: func(context.Context) []string { return []string{f.staging, filepath.Join(dir, "config")} },
	})
	return f
}

func (f *fixture) mkdir(name string) string {
	f.t.Helper()
	p := filepath.Join(f.base, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) addRoot(name, kind string) RootFolder {
	f.t.Helper()
	r, err := f.svc.AddRoot(context.Background(), AddInput{Path: f.mkdir(name), Label: name, MediaKind: kind})
	if err != nil {
		f.t.Fatalf("AddRoot(%s): %v", name, err)
	}
	return r
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.dbm.Main.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *fixture) title(mediaType, name string) int64 {
	f.t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := f.dbm.Main.Exec("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES (?, ?, 2020, ?, ?)", mediaType, name, now, now)
	if err != nil {
		f.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f *fixture) slot(titleID int64, label, file string, root any) {
	f.t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.exec("INSERT INTO slots (title_id, label, status, file_path, root_id, created_at, updated_at) VALUES (?, ?, 'available', ?, ?, ?, ?)",
		titleID, label, file, root, now, now)
}

func TestCleanRelPath(t *testing.T) {
	good := map[string]string{
		"Movies/A (2020)/A (2020).mkv":   "Movies/A (2020)/A (2020).mkv",
		"/TV/Show/Season 01/S01E01.mkv":  "TV/Show/Season 01/S01E01.mkv",
		`Movies\Back Slash\file.mkv`:     "Movies/Back Slash/file.mkv",
		"  Movies/Trimmed/file.mkv  ":    "Movies/Trimmed/file.mkv",
		"Movies/Unicode Ünïcödé/大.mkv":   "Movies/Unicode Ünïcödé/大.mkv",
		"Movies/..dots../name..mkv":      "Movies/..dots../name..mkv",
		"Movies/.hidden-but-legal/a.mkv": "Movies/.hidden-but-legal/a.mkv",
	}
	for in, want := range good {
		got, err := CleanRelPath(in)
		if err != nil || got != want {
			t.Errorf("CleanRelPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "   ", "../etc/passwd", "Movies/../../x.mkv", "Movies/./x.mkv", "Movies//x.mkv",
		"C:/Windows/x.mkv", `c:\x.mkv`, `\\server\share\x.mkv`, "//server/share/x.mkv",
		"Movies/x\x00.mkv", "Movies/x\n.mkv", ".vibarr-trash/x.mkv", "Movies/.VIBARR-TRASH/x.mkv",
		string([]byte{0xff, 0xfe}),
	}
	for _, in := range bad {
		if _, err := CleanRelPath(in); !errors.Is(err, ErrInvalidRelPath) {
			t.Errorf("CleanRelPath(%q) accepted; want ErrInvalidRelPath", in)
		}
	}
}

func TestResolveInStaysInsideFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, p := range []string{filepath.Join(root, "Movies", "A"), outside} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "Movies", "A", "a.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.mkv"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "Escape")); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveIn(root, "Movies/A/a.mkv")
	if err != nil {
		t.Fatalf("ResolveIn existing file: %v", err)
	}
	if filepath.Base(got) != "a.mkv" {
		t.Fatalf("resolved %q", got)
	}
	if _, err := ResolveIn(root, "Movies/A/new/deeper/b.mkv"); err != nil {
		t.Fatalf("missing descendant of a real folder should resolve: %v", err)
	}
	if _, err := ResolveIn(root, "Escape/secret.mkv"); err == nil {
		t.Fatal("existing file behind an escaping symlink was accepted")
	}
	if _, err := ResolveIn(root, "Escape/not-yet/new.mkv"); err == nil {
		t.Fatal("missing path beneath an escaping symlink was accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "not-yet")); !os.IsNotExist(err) {
		t.Fatal("resolution created a folder outside the library folder")
	}
	if _, err := ResolveIn(root, "../outside/secret.mkv"); err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestSeedIsIdempotentAndFollowsMediaDir(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := f.svc.EnsureSeeded(ctx); err != nil {
			t.Fatalf("EnsureSeeded #%d: %v", i, err)
		}
	}
	roots, err := f.svc.ListRoots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || !roots[0].IsMain || roots[0].Path != f.main {
		t.Fatalf("roots after seeding = %+v", roots)
	}
	if len(roots[0].DefaultFor) != 2 {
		t.Fatalf("main folder should be the default for movies and TV, got %v", roots[0].DefaultFor)
	}
	firstID := roots[0].ID

	f.main = f.mkdir("moved-media")
	main, err := f.svc.MainRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if main.ID != firstID || main.Path != f.main {
		t.Fatalf("main folder did not follow media_dir: %+v", main)
	}
}

func TestAddRootValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	nas := f.addRoot("nas", KindAny)
	for _, sub := range []string{"Movies", "TV"} {
		if fi, err := os.Stat(filepath.Join(nas.Path, sub)); err != nil || !fi.IsDir() {
			t.Fatalf("expected %s subfolder in a new library folder", sub)
		}
	}
	sibling := f.addRoot("media2", KindMovie)
	if sibling.MediaKind != KindMovie {
		t.Fatalf("kind = %q", sibling.MediaKind)
	}

	cases := map[string]string{
		"inside the main folder":    filepath.Join(f.main, "sub"),
		"inside another folder":     filepath.Join(nas.Path, "Movies"),
		"inside staging":            filepath.Join(f.staging, "x"),
		"containing staging + main": f.base,
	}
	for name, p := range cases {
		_ = os.MkdirAll(p, 0o755)
		if _, err := f.svc.AddRoot(ctx, AddInput{Path: p}); !errors.Is(err, ErrRootOverlap) {
			t.Errorf("%s: err = %v, want ErrRootOverlap", name, err)
		}
	}
	if _, err := f.svc.AddRoot(ctx, AddInput{Path: f.staging}); !errors.Is(err, ErrRootOverlap) {
		t.Errorf("staging itself accepted: %v", err)
	}
	if _, err := f.svc.AddRoot(ctx, AddInput{Path: nas.Path}); !errors.Is(err, ErrRootOverlap) {
		t.Errorf("duplicate accepted: %v", err)
	}
	for _, p := range []string{"relative/path", filepath.Join(f.base, "missing"), "", string(filepath.Separator)} {
		if _, err := f.svc.AddRoot(ctx, AddInput{Path: p}); err == nil {
			t.Errorf("AddRoot(%q) accepted", p)
		}
	}
	if _, err := f.svc.AddRoot(ctx, AddInput{Path: f.mkdir("odd"), MediaKind: "music"}); !errors.Is(err, ErrRootInvalid) {
		t.Errorf("unknown kind accepted: %v", err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(f.base, "alias-of-nas")
		if err := os.Symlink(nas.Path, link); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.AddRoot(ctx, AddInput{Path: link}); !errors.Is(err, ErrRootOverlap) {
			t.Errorf("symlink alias accepted: %v", err)
		}
		if _, err := f.svc.AddRoot(ctx, AddInput{Path: "/etc"}); !errors.Is(err, ErrRootInvalid) {
			t.Errorf("/etc accepted: %v", err)
		}
	}
}

func TestDefaultsAndKinds(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	movies := f.addRoot("movies-only", KindMovie)
	if err := f.svc.SetDefault(ctx, KindTV, movies.ID); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("TV default on a movie-only folder: %v", err)
	}
	if err := f.svc.SetDefault(ctx, KindMovie, movies.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := f.svc.Root(ctx, movies.ID)
	if len(got.DefaultFor) != 1 || got.DefaultFor[0] != KindMovie {
		t.Fatalf("DefaultFor = %v", got.DefaultFor)
	}
	tv := KindTV
	if _, err := f.svc.UpdateRoot(ctx, movies.ID, UpdateInput{MediaKind: &tv}); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("narrowing a default folder away from its kind: %v", err)
	}
	main, _ := f.svc.MainRoot(ctx)
	if _, err := f.svc.UpdateRoot(ctx, main.ID, UpdateInput{MediaKind: &tv}); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("main folder narrowed: %v", err)
	}
	label := "  Big NAS  "
	upd, err := f.svc.UpdateRoot(ctx, movies.ID, UpdateInput{Label: &label, Revision: got.Revision})
	if err != nil || upd.Label != "Big NAS" {
		t.Fatalf("rename: %+v %v", upd, err)
	}
	if _, err := f.svc.UpdateRoot(ctx, movies.ID, UpdateInput{Label: &label, Revision: got.Revision}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale revision accepted: %v", err)
	}
}

func TestPlacementFollowsExistingAndDefaults(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	main, _ := f.svc.MainRoot(ctx)
	nas := f.addRoot("nas", KindAny)
	ssd := f.addRoot("ssd", KindAny)

	oldMovie := f.title("movie", "Old Movie")
	f.slot(oldMovie, "HD", "Movies/Old Movie (2020)/Old Movie (2020).mkv", nil)
	showOnNAS := f.title("tv", "Show On NAS")
	if _, err := f.svc.AssignTitle(ctx, showOnNAS, nas.ID, SourceScanner); err != nil {
		t.Fatal(err)
	}

	if err := f.svc.SetDefault(ctx, KindMovie, ssd.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetDefault(ctx, KindTV, ssd.ID); err != nil {
		t.Fatal(err)
	}

	got, err := f.svc.PlaceTitle(ctx, oldMovie)
	if err != nil || got.ID != main.ID {
		t.Fatalf("movie with files in the main folder placed in %v (%v)", got.ID, err)
	}
	got, err = f.svc.PlaceTitle(ctx, showOnNAS)
	if err != nil || got.ID != nas.ID {
		t.Fatalf("assigned show placed in %v (%v)", got.ID, err)
	}
	newMovie := f.title("movie", "New Movie")
	got, err = f.svc.PlaceTitle(ctx, newMovie)
	if err != nil || got.ID != ssd.ID {
		t.Fatalf("new movie placed in %v (%v), want default", got.ID, err)
	}
	event := f.title("event", "Big Game")
	got, err = f.svc.PlaceTitle(ctx, event)
	if err != nil || got.ID != main.ID {
		t.Fatalf("event placed in %v (%v), want main", got.ID, err)
	}

	if err := f.svc.SetDefault(ctx, KindMovie, nas.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = f.svc.PlaceTitle(ctx, newMovie)
	if got.ID != ssd.ID {
		t.Fatalf("changing the default moved an assigned title to %v", got.ID)
	}

	split := f.title("movie", "Split")
	f.slot(split, "A", "Movies/Split/a.mkv", nil)
	f.slot(split, "B", "Movies/Split/b.mkv", string(nas.ID))
	if _, err := f.svc.PlaceTitle(ctx, split); !errors.Is(err, ErrLocationConflict) {
		t.Fatalf("title split across folders: %v", err)
	}
	if _, err := f.svc.AssignTitle(ctx, oldMovie, nas.ID, SourceOwner); !errors.Is(err, ErrLocationConflict) {
		t.Fatalf("assigning a title away from its files: %v", err)
	}
	moviesOnly := f.addRoot("movies-only", KindMovie)
	if _, err := f.svc.AssignTitle(ctx, showOnNAS, moviesOnly.ID, SourceOwner); !errors.Is(err, ErrKindMismatch) {
		t.Fatalf("TV title on a movie-only folder: %v", err)
	}
}

func TestDeleteRootBlockedWhileUsed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	main, _ := f.svc.MainRoot(ctx)
	if err := f.svc.DeleteRoot(ctx, main.ID, 0); !errors.Is(err, ErrMainRoot) {
		t.Fatalf("main folder deletion: %v", err)
	}
	nas := f.addRoot("nas", KindAny)
	show := f.title("tv", "Show")
	if _, err := f.svc.AssignTitle(ctx, show, nas.ID, SourceOwner); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteRoot(ctx, nas.ID, 0); !errors.Is(err, ErrRootInUse) {
		t.Fatalf("delete with an assigned title: %v", err)
	}
	f.exec("DELETE FROM title_locations")
	f.slot(f.title("movie", "M"), "HD", "Movies/M/m.mkv", string(nas.ID))
	if err := f.svc.DeleteRoot(ctx, nas.ID, 0); !errors.Is(err, ErrRootInUse) {
		t.Fatalf("delete with a file row: %v", err)
	}
	f.exec("DELETE FROM slots")
	if err := f.svc.SetDefault(ctx, KindTV, nas.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteRoot(ctx, nas.ID, 0); !errors.Is(err, ErrRootInUse) {
		t.Fatalf("delete of a default folder: %v", err)
	}
	if err := f.svc.SetDefault(ctx, KindTV, main.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteRoot(ctx, nas.ID, 0); err != nil {
		t.Fatalf("delete of an unused folder: %v", err)
	}
	if _, err := os.Stat(nas.Path); err != nil {
		t.Fatal("removing a library folder touched the disk")
	}
	if _, err := f.svc.Root(ctx, nas.ID); !errors.Is(err, ErrRootNotFound) {
		t.Fatalf("folder still registered: %v", err)
	}
}

func TestPickRootUsesCatalog(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	main, _ := f.svc.MainRoot(ctx)
	nas := f.addRoot("nas", KindAny)
	rel := "Movies/Same (2020)/Same (2020).mkv"

	got, err := f.svc.PickRoot(ctx, "", "Movies/Unknown/u.mkv")
	if err != nil || got.ID != main.ID {
		t.Fatalf("uncatalogued path: %v %v", got.ID, err)
	}
	onNAS := f.title("movie", "Same")
	if _, err := f.svc.AssignTitle(ctx, onNAS, nas.ID, SourceScanner); err != nil {
		t.Fatal(err)
	}
	f.slot(onNAS, "HD", rel, nil)
	got, err = f.svc.PickRoot(ctx, "", rel)
	if err != nil || got.ID != nas.ID {
		t.Fatalf("catalogued on NAS: %v %v", got.ID, err)
	}
	f.slot(f.title("movie", "Same Elsewhere"), "HD", rel, nil)
	if _, err := f.svc.PickRoot(ctx, "", rel); !errors.Is(err, ErrRootRequired) {
		t.Fatalf("ambiguous path: %v", err)
	}
	got, err = f.svc.PickRoot(ctx, string(main.ID), rel)
	if err != nil || got.ID != main.ID {
		t.Fatalf("explicit folder: %v %v", got.ID, err)
	}
	if _, err := f.svc.PickRoot(ctx, "../../etc", rel); !errors.Is(err, ErrRootNotFound) {
		t.Fatalf("malformed folder id: %v", err)
	}
	item, err := f.svc.ItemRoot(ctx, "movie", 1)
	if err != nil || item.ID != nas.ID {
		t.Fatalf("ItemRoot: %v %v", item.ID, err)
	}
}

func TestStatusesCountTitlesAndFiles(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	main, _ := f.svc.MainRoot(ctx)
	nas := f.addRoot("nas", KindAny)
	m := f.title("movie", "A")
	f.slot(m, "HD", "Movies/A/a.mkv", nil)
	f.slot(m, "4K", "Movies/A/a4k.mkv", nil)
	show := f.title("tv", "B")
	if _, err := f.svc.AssignTitle(ctx, show, nas.ID, SourceOwner); err != nil {
		t.Fatal(err)
	}
	sts, err := f.svc.Statuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[RootID]RootStatus{}
	for _, s := range sts {
		byID[s.ID] = s
	}
	if s := byID[main.ID]; s.TitleCount != 1 || s.FileCount != 2 || !s.Online {
		t.Fatalf("main status = %+v", s)
	}
	if s := byID[nas.ID]; s.TitleCount != 1 || s.FileCount != 0 || !s.Online || s.FreeBytes == 0 {
		t.Fatalf("nas status = %+v", s)
	}
}

func TestContextTitle(t *testing.T) {
	ctx := WithTitle(context.Background(), 42)
	if id, ok := TitleFromContext(ctx); !ok || id != 42 {
		t.Fatalf("TitleFromContext = %d %v", id, ok)
	}
	if _, ok := TitleFromContext(WithTitle(context.Background(), 0)); ok {
		t.Fatal("zero title stored")
	}
}

func TestResetAllDataClearsRegistry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	nas := f.addRoot("nas", KindAny)
	show := f.title("tv", "Show")
	if _, err := f.svc.AssignTitle(ctx, show, nas.ID, SourceOwner); err != nil {
		t.Fatal(err)
	}
	f.slot(f.title("movie", "M"), "HD", "Movies/M/m.mkv", string(nas.ID))
	if err := f.dbm.ResetAllData(ctx); err != nil {
		t.Fatalf("ResetAllData: %v", err)
	}
	var n int
	if err := f.dbm.Main.QueryRow("SELECT (SELECT COUNT(*) FROM library_roots) + (SELECT COUNT(*) FROM title_locations)").Scan(&n); err != nil || n != 0 {
		t.Fatalf("registry rows after reset = %d (%v)", n, err)
	}
	if _, err := f.svc.MainRoot(ctx); err != nil {
		t.Fatalf("registry did not reseed after reset: %v", err)
	}
}

func TestTitleFolders(t *testing.T) {
	cases := []struct {
		rel           string
		ep            bool
		title, season string
	}{
		{"Movies/A (2020)/A (2020).mkv", false, "Movies/A (2020)", ""},
		{"Shows/B [2008]/Season 01/B S01E01.mkv", true, "Shows/B [2008]", "Shows/B [2008]/Season 01"},
		{"Shows/B [2008]/Specials/B S00E01.mkv", true, "Shows/B [2008]", "Shows/B [2008]/Specials"},
		{"Shows/C/C S01E01.mkv", true, "Shows/C", ""},
		{"loose.mkv", false, "", ""},
		{"../x.mkv", false, "", ""},
	}
	for _, c := range cases {
		title, season := TitleFolders(c.rel, c.ep)
		if title != c.title || season != c.season {
			t.Errorf("TitleFolders(%q) = %q, %q; want %q, %q", c.rel, title, season, c.title, c.season)
		}
	}
}

func TestRepairHistoricalDownloadRootsPreservesUnresolvedOnStatError(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()

	nasDir := filepath.Join(fx.base, "nas")
	if err := os.MkdirAll(nasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nasRoot, err := fx.svc.AddRoot(ctx, AddInput{Label: "NAS", Path: nasDir, MediaKind: KindAny})
	if err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	mainRoot, err := fx.svc.MainRoot(ctx)
	if err != nil {
		t.Fatalf("MainRoot: %v", err)
	}

	const (
		ambigRel    = "Movies/Shared (2025)/Shared (2025).mkv"
		mainOnlyRel = "Movies/OnlyMain (2025)/OnlyMain (2025).mkv"
	)
	for _, full := range []string{
		filepath.Join(fx.main, filepath.FromSlash(ambigRel)),
		filepath.Join(nasDir, filepath.FromSlash(ambigRel)),
		filepath.Join(fx.main, filepath.FromSlash(mainOnlyRel)),
	} {
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	r1, err := fx.dbm.Main.ExecContext(ctx,
		`INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES ('Shared.Ambiguous.2025', 'usenet', 'imported', ?, '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ambigRel)
	if err != nil {
		t.Fatal(err)
	}
	ambigID, _ := r1.LastInsertId()
	r2, err := fx.dbm.Main.ExecContext(ctx,
		`INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES ('MainOnly.2025', 'usenet', 'imported', ?, '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, mainOnlyRel)
	if err != nil {
		t.Fatal(err)
	}
	mainOnlyID, _ := r2.LastInsertId()

	// Simulate an offline/inaccessible NAS returning an unexpected I/O error (NOT os.ErrNotExist),
	// AND verify retry backoff prevents re-running repair synchronously on every EnsureSeeded call.
	prevStat := statFileHook
	prevBackoff := repairRetryBackoff
	t.Cleanup(func() {
		statFileHook = prevStat
		repairRetryBackoff = prevBackoff
	})
	repairRetryBackoff = 0
	nasOffline := true
	statFileHook = func(p string) (os.FileInfo, error) {
		if nasOffline && strings.HasPrefix(p, nasDir) {
			return nil, errors.New("simulated NAS EIO")
		}
		return prevStat(p)
	}

	svc1 := New(fx.dbm, Options{MainPath: func(context.Context) string { return fx.main }})
	if err := svc1.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded while NAS offline: %v", err)
	}
	if svc1.repairDone.Load() {
		t.Fatal("repairDone must remain false when a root returned a non-ErrNotExist stat error")
	}
	for _, id := range []int64{ambigID, mainOnlyID} {
		var got string
		if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Fatalf("download #%d incorrectly resolved to %q while NAS returned I/O error", id, got)
		}
	}

	// Also simulate an unmounted/missing NAS mountpoint (os.ErrNotExist on the root directory itself):
	// MUST NOT treat mainOnlyID or ambigID as uniquely on Main!
	statFileHook = func(p string) (os.FileInfo, error) {
		if strings.HasPrefix(p, nasDir) {
			return nil, os.ErrNotExist
		}
		return prevStat(p)
	}
	if err := svc1.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded while NAS unmounted: %v", err)
	}
	if svc1.repairDone.Load() {
		t.Fatal("repairDone must remain false when a configured root directory is unmounted/missing")
	}
	for _, id := range []int64{ambigID, mainOnlyID} {
		var got string
		if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Fatalf("download #%d incorrectly resolved to %q while NAS root was unmounted", id, got)
		}
	}

	// Bring NAS back online and retry EnsureSeeded on the same service instance:
	// - ambigID exists on BOTH main and NAS -> MUST stay unresolved ("")
	// - mainOnlyID exists ONLY on main (NAS returns ErrNotExist) -> MUST resolve to mainRoot.ID
	statFileHook = prevStat
	nasOffline = false
	if err := svc1.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded after NAS recovery: %v", err)
	}
	if !svc1.repairDone.Load() {
		t.Fatal("repairDone should become true after clean error-free pass")
	}
	var gotAmbig, gotMainOnly string
	if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", ambigID).Scan(&gotAmbig); err != nil {
		t.Fatal(err)
	}
	if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", mainOnlyID).Scan(&gotMainOnly); err != nil {
		t.Fatal(err)
	}
	if gotAmbig != "" {
		t.Fatalf("duplicate-file download resolved to %q (nas=%q), want empty (unresolved)", gotAmbig, nasRoot.ID)
	}
	if gotMainOnly != string(mainRoot.ID) {
		t.Fatalf("main-only download resolved to %q, want mainID %q", gotMainOnly, mainRoot.ID)
	}
}

func TestRepairHistoricalDownloadRootsVerifiesMountIdentityAgainstPlaceholderMountpoint(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()

	nasDir := filepath.Join(fx.base, "nas-mount")
	if err := os.MkdirAll(nasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nasRoot, err := fx.svc.AddRoot(ctx, AddInput{Label: "NAS-Mount", Path: nasDir, MediaKind: KindAny})
	if err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	mainRoot, err := fx.svc.MainRoot(ctx)
	if err != nil {
		t.Fatalf("MainRoot: %v", err)
	}

	// Seed a cataloged media witness assigned to NAS, plus an unresolved historical download
	// whose file exists on Main.
	const (
		witnessRel  = "Movies/NASWitness (2025)/NASWitness (2025).mkv"
		mainOnlyRel = "Movies/Candidate (2025)/Candidate (2025).mkv"
	)
	mainCand := filepath.Join(fx.main, filepath.FromSlash(mainOnlyRel))
	if err := os.MkdirAll(filepath.Dir(mainCand), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainCand, []byte("main-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	resT, err := fx.dbm.Main.ExecContext(ctx, `INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (77881, 'movie', 'NAS Witness', 2025, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := resT.LastInsertId()
	if _, err := fx.dbm.Main.ExecContext(ctx,
		`INSERT INTO slots (title_id, label, profile, status, file_path, root_id, created_at, updated_at) VALUES (?, '1080p', 'any', 'available', ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		tid, witnessRel, string(nasRoot.ID),
	); err != nil {
		t.Fatal(err)
	}
	resDL, err := fx.dbm.Main.ExecContext(ctx,
		`INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES ('Candidate.2025', 'usenet', 'imported', ?, '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		mainOnlyRel,
	)
	if err != nil {
		t.Fatal(err)
	}
	candDLID, _ := resDL.LastInsertId()

	prevBackoff := repairRetryBackoff
	prevDev := rootMountDevHook
	t.Cleanup(func() {
		repairRetryBackoff = prevBackoff
		rootMountDevHook = prevDev
	})
	repairRetryBackoff = 0

	// 1. Simulate an unmounted NAS mountpoint (no .vibarr-root-id marker underneath!) containing
	// residual .DS_Store + empty Movies/ dir: witness file is absent -> MUST refuse permanent resolution!
	_ = os.Remove(filepath.Join(nasDir, rootMarkerFilename))
	if err := os.WriteFile(filepath.Join(nasDir, ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := New(fx.dbm, Options{MainPath: func(context.Context) string { return fx.main }})
	if err := svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.repairDone.Load() {
		t.Fatal("repairDone must stay false when NAS mountpoint has only .DS_Store/empty Movies and misses cataloged witness")
	}
	var got string
	_ = fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", candDLID).Scan(&got)
	if got != "" {
		t.Fatalf("download resolved to %q while NAS was unmounted with .DS_Store placeholder", got)
	}

	// 2. Without the .vibarr-root-id marker, a mount_dev_id drop ('9999' -> '1111') MUST refuse resolution!
	witnessFull := filepath.Join(nasDir, filepath.FromSlash(witnessRel))
	if err := os.MkdirAll(filepath.Dir(witnessFull), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(witnessFull, []byte("nas-witness"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.dbm.Main.ExecContext(ctx, "UPDATE library_roots SET mount_dev_id = '9999' WHERE id = ?", string(nasRoot.ID)); err != nil {
		t.Fatal(err)
	}
	rootMountDevHook = func(dir string) (string, bool, error) {
		return "1111", false, nil
	}
	if err := svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.repairDone.Load() {
		t.Fatal("repairDone must stay false when mount_dev_id mismatches and no root marker is present")
	}
	_ = fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", candDLID).Scan(&got)
	if got != "" {
		t.Fatalf("download resolved to %q despite mount_dev_id mismatch without marker", got)
	}

	// 3. Simulate a NAS reboot/remount where st_dev changed ('9999' -> '7777') BUT the mounted share
	// carries the matching .vibarr-root-id marker: MUST succeed, refresh mount_dev_id='7777', and
	// resolve candDLID cleanly with final_root_source='disk_unique'!
	if err := os.WriteFile(filepath.Join(nasDir, rootMarkerFilename), []byte(string(nasRoot.ID)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rootMountDevHook = func(dir string) (string, bool, error) {
		if dir == nasDir {
			return "7777", true, nil
		}
		return "1111", false, nil
	}
	if err := svc.EnsureSeeded(ctx); err != nil {
		t.Fatal(err)
	}
	if !svc.repairDone.Load() {
		t.Fatal("repairDone should become true once mounted share carries matching .vibarr-root-id across reboot")
	}
	var gotSrc, refreshedDev string
	if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source FROM downloads WHERE id = ?", candDLID).Scan(&got, &gotSrc); err != nil {
		t.Fatal(err)
	}
	if got != string(mainRoot.ID) || gotSrc != "disk_unique" {
		t.Fatalf("mount-verified download = (%q, %q), want (%q, 'disk_unique')", got, gotSrc, mainRoot.ID)
	}
	if err := fx.dbm.ReadMain().QueryRowContext(ctx, "SELECT mount_dev_id FROM library_roots WHERE id = ?", string(nasRoot.ID)).Scan(&refreshedDev); err != nil || refreshedDev != "7777" {
		t.Fatalf("mount_dev_id not refreshed after reboot remount: got %q (err=%v), want '7777'", refreshedDev, err)
	}
}

func TestVerifyRootMountedRejectsPlaceholderAndUnreferencedLegacyDirs(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	svc := fx.svc

	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{
			name:  "empty_legacy_dir",
			setup: func(t *testing.T, dir string) {},
		},
		{
			name: "nested_hidden_ds_store",
			setup: func(t *testing.T, dir string) {
				sub := filepath.Join(dir, "Movies")
				if err := os.MkdirAll(sub, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sub, ".DS_Store"), []byte("junk"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "unrelated_visible_file_no_catalog_witness",
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "README.txt"), []byte("placeholder"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := t.TempDir()
			tc.setup(t, rootDir)
			rootID := fmt.Sprintf("333333333333333333333333333333%02d", i+1)
			if _, err := fx.dbm.Main.ExecContext(ctx,
				`INSERT INTO library_roots (id, label, path, media_kind, is_main, mount_dev_id, created_at, updated_at)
				 VALUES (?, ?, ?, 'movie', 0, '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				rootID, tc.name, rootDir,
			); err != nil {
				t.Fatal(err)
			}
			if svc.VerifyRootMounted(ctx, rootID, rootDir) {
				t.Fatalf("case %s: VerifyRootMounted unexpectedly trusted un-markered directory without catalog witness", tc.name)
			}
			if _, err := os.Stat(filepath.Join(rootDir, rootMarkerFilename)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("case %s: VerifyRootMounted must NOT write %s onto unverified directory (stat err=%v)", tc.name, rootMarkerFilename, err)
			}
		})
	}
}
