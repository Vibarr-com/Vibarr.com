package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type rootsEnv struct {
	ts      *httptest.Server
	srv     *api.Server
	dbm     *db.Manager
	owner   *http.Cookie
	member  *http.Cookie
	kid     *http.Cookie
	kidID   string
	readKey string
	base    string
	mainDir string
}

func newRootsEnv(t *testing.T) *rootsEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	e := &rootsEnv{ts: ts, srv: srv, dbm: dbm, base: filepath.Join(dir, "disks")}
	e.mainDir = e.mkdir(t, "media")
	staging := e.mkdir(t, "staging")

	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"rootowner","password":"OwnerPass123!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup: %v %v", err, resp)
	}
	e.owner = sessionCookie(resp)
	resp.Body.Close()

	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{"media_dir": e.mainDir, "staging_dir": staging}); code != http.StatusOK {
		t.Fatalf("settings: %d %s", code, raw)
	}
	for _, u := range []struct{ name, role string }{{"rootmember", "member"}, {"rootkid", "kid"}} {
		code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/users", map[string]any{"username": u.name, "password": "UserPass123!x", "role": u.role})
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", u.role, code, raw)
		}
		if u.role == "kid" {
			var created map[string]any
			_ = json.Unmarshal(raw, &created)
			e.kidID = fmt.Sprint(created["id"])
		}
		lr, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":"UserPass123!x"}`, u.name)))
		if err != nil || lr.StatusCode != http.StatusOK {
			t.Fatalf("login %s: %v", u.name, err)
		}
		if u.role == "kid" {
			e.kid = sessionCookie(lr)
		} else {
			e.member = sessionCookie(lr)
		}
		lr.Body.Close()
	}
	var ownerID int64
	if err := dbm.Main.QueryRow("SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if _, key, err := authSvc.CreateAPIKey(context.Background(), ownerID, "automation", []string{auth.ScopeRead, auth.ScopeWrite}); err != nil {
		t.Fatal(err)
	} else {
		e.readKey = key
	}
	return e
}

func sessionCookie(r *http.Response) *http.Cookie {
	for _, c := range r.Cookies() {
		if c.Name == auth.SessionCookieName {
			return c
		}
	}
	return nil
}

func (e *rootsEnv) mkdir(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(e.base, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *rootsEnv) do(t *testing.T, cookie *http.Cookie, apiKey, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

type rootsList struct {
	Revision       int64  `json:"revision"`
	DefaultMovieID string `json:"default_movie_id"`
	DefaultTVID    string `json:"default_tv_id"`
	Roots          []struct {
		ID         string   `json:"id"`
		Label      string   `json:"label"`
		Path       string   `json:"path"`
		IsMain     bool     `json:"is_main"`
		MediaKind  string   `json:"media_kind"`
		DefaultFor []string `json:"default_for"`
		Online     bool     `json:"online"`
		FreeBytes  uint64   `json:"free_bytes"`
		TitleCount int      `json:"title_count"`
		Revision   int64    `json:"revision"`
	} `json:"roots"`
}

func (e *rootsEnv) list(t *testing.T) rootsList {
	t.Helper()
	code, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/library/roots", nil)
	if code != http.StatusOK {
		t.Fatalf("list roots: %d %s", code, raw)
	}
	var out rootsList
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *rootsEnv) addRoot(t *testing.T, name, kind string) string {
	t.Helper()
	code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/library/roots", map[string]any{"path": e.mkdir(t, name), "label": name, "media_kind": kind})
	if code != http.StatusCreated {
		t.Fatalf("add root %s: %d %s", name, code, raw)
	}
	var r struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.ID
}

func TestLibraryRootRoutesAreOwnerOnly(t *testing.T) {
	e := newRootsEnv(t)
	nas := e.addRoot(t, "nas", "any")
	routes := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/library/roots", nil},
		{http.MethodPost, "/api/v1/library/roots", map[string]any{"path": e.mkdir(t, "x")}},
		{http.MethodPost, "/api/v1/library/roots/validate", map[string]any{"path": "/"}},
		{http.MethodPut, "/api/v1/library/roots/default", map[string]any{"media_kind": "tv", "root_id": nas}},
		{http.MethodPatch, "/api/v1/library/roots/" + nas, map[string]any{"label": "x"}},
		{http.MethodGet, "/api/v1/library/roots/" + nas + "/usage", nil},
		{http.MethodDelete, "/api/v1/library/roots/" + nas, nil},
		{http.MethodGet, "/api/v1/titles/1/location", nil},
		{http.MethodPut, "/api/v1/titles/1/location", map[string]any{"root_id": nas}},
	}
	for _, rt := range routes {
		if code, _ := e.do(t, nil, "", rt.method, rt.path, rt.body); code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", rt.method, rt.path, code)
		}
		for who, c := range map[string]*http.Cookie{"member": e.member, "kid": e.kid} {
			if code, _ := e.do(t, c, "", rt.method, rt.path, rt.body); code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d, want 403", who, rt.method, rt.path, code)
			}
		}
		if code, _ := e.do(t, nil, e.readKey, rt.method, rt.path, rt.body); code != http.StatusForbidden {
			t.Errorf("owner key without admin scope %s %s = %d, want 403", rt.method, rt.path, code)
		}
	}
	if code, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/library/roots", nil); code != http.StatusOK || !strings.Contains(string(raw), e.mainDir) {
		t.Fatalf("owner list: %d %s", code, raw)
	}
	if code, _ := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/library", nil); code != http.StatusOK {
		t.Fatalf("member player library: %d", code)
	} else if _, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/library", nil); strings.Contains(string(raw), e.base) || strings.Contains(string(raw), `"nas"`) {
		t.Fatalf("member saw library folder paths or labels: %s", raw)
	}
}

func TestLibraryRootLifecycle(t *testing.T) {
	e := newRootsEnv(t)
	l := e.list(t)
	if len(l.Roots) != 1 || !l.Roots[0].IsMain || l.Roots[0].Path != e.mainDir || l.DefaultMovieID != l.Roots[0].ID || l.DefaultTVID != l.Roots[0].ID {
		t.Fatalf("seeded registry = %+v", l)
	}
	mainID := l.Roots[0].ID

	nas := e.addRoot(t, "nas", "tv")
	for name, body := range map[string]map[string]any{
		"nested in nas":       {"path": e.mkdir(t, "nas/TV/inner")},
		"inside main":         {"path": e.mkdir(t, "media/sub")},
		"staging":             {"path": filepath.Join(e.base, "staging")},
		"parent of all":       {"path": e.base},
		"relative":            {"path": "relative/path"},
		"missing":             {"path": filepath.Join(e.base, "nope")},
		"unknown field":       {"path": e.mkdir(t, "ok"), "is_main": true},
		"traversal in label?": {"path": e.mkdir(t, "ok2"), "media_kind": "../../etc"},
	} {
		if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/library/roots", body); code < 400 || code >= 500 {
			t.Errorf("%s accepted: %d %s", name, code, raw)
		}
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/library/roots/validate", map[string]any{"path": filepath.Join(e.base, "staging")}); code != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) {
		t.Fatalf("validate staging: %d %s", code, raw)
	}

	if code, raw := e.do(t, e.owner, "", http.MethodPut, "/api/v1/library/roots/default", map[string]any{"media_kind": "movie", "root_id": nas}); code != http.StatusConflict {
		t.Fatalf("movie default on a TV-only folder: %d %s", code, raw)
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPut, "/api/v1/library/roots/default", map[string]any{"media_kind": "tv", "root_id": nas}); code != http.StatusOK {
		t.Fatalf("tv default: %d %s", code, raw)
	}
	if l = e.list(t); l.DefaultTVID != nas || l.DefaultMovieID != mainID {
		t.Fatalf("defaults = movie %s tv %s", l.DefaultMovieID, l.DefaultTVID)
	}

	if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/movies", map[string]any{"title": "Wrong Shelf", "year": 2020, "root_id": nas}); code != http.StatusConflict {
		t.Fatalf("movie on a TV-only folder: %d %s", code, raw)
	}
	code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/tv", map[string]any{"title": "Pinned Show", "year": 2021, "root_id": nas})
	if code != http.StatusCreated {
		t.Fatalf("add show: %d %s", code, raw)
	}
	var show struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &show)
	code, raw = e.do(t, e.owner, "", http.MethodGet, fmt.Sprintf("/api/v1/titles/%d/location", show.ID), nil)
	if code != http.StatusOK || !strings.Contains(string(raw), nas) {
		t.Fatalf("show location: %d %s", code, raw)
	}

	code, raw = e.do(t, e.owner, "", http.MethodDelete, "/api/v1/library/roots/"+nas, nil)
	if code != http.StatusConflict || !strings.Contains(string(raw), "root_in_use") {
		t.Fatalf("delete of a used folder: %d %s", code, raw)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodDelete, "/api/v1/library/roots/"+mainID, nil); code != http.StatusConflict {
		t.Fatalf("main folder deletion: %d", code)
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPut, fmt.Sprintf("/api/v1/titles/%d/location", show.ID), map[string]any{"root_id": mainID}); code != http.StatusOK {
		t.Fatalf("move empty show to main: %d %s", code, raw)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPut, "/api/v1/titles/999999/location", map[string]any{"root_id": mainID}); code != http.StatusNotFound {
		t.Fatalf("unknown title: %d", code)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPut, "/api/v1/library/roots/default", map[string]any{"media_kind": "tv", "root_id": mainID}); code != http.StatusOK {
		t.Fatal("reset tv default")
	}

	newMain := filepath.Join(e.base, "nas", "TV")
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{"media_dir": newMain}); code != http.StatusConflict {
		t.Fatalf("media_dir inside another library folder: %d %s", code, raw)
	}

	label := "Big NAS"
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/library/roots/"+nas, map[string]any{"label": label}); code != http.StatusOK || !strings.Contains(string(raw), label) {
		t.Fatalf("rename: %d %s", code, raw)
	}
	if code, raw := e.do(t, e.owner, "", http.MethodDelete, "/api/v1/library/roots/"+nas, nil); code != http.StatusNoContent {
		t.Fatalf("delete of an unused folder: %d %s", code, raw)
	}
	if _, err := os.Stat(filepath.Join(e.base, "nas")); err != nil {
		t.Fatal("removing a library folder touched the disk")
	}
	if code, _ := e.do(t, e.owner, "", http.MethodGet, "/api/v1/library/roots/"+nas+"/usage", nil); code != http.StatusNotFound {
		t.Fatalf("usage of a removed folder: %d", code)
	}
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSamePathInTwoLibraryFoldersStaysSeparate(t *testing.T) {
	e := newRootsEnv(t)
	mainID := e.list(t).Roots[0].ID
	nas := e.addRoot(t, "nas", "any")
	nasDir := filepath.Join(e.base, "nas")
	const rel = "Movies/Twin (2020)/Twin (2020).mkv"
	writeFile(t, e.mainDir, rel, "MAIN-COPY")
	writeFile(t, nasDir, rel, "NAS-COPY")
	writeFile(t, nasDir, "Movies/Twin (2020)/Twin (2020).en.srt", "1\n00:00:01,000 --> 00:00:02,000\nnas subtitle\n")

	importItem := func(rootID string, tmdb int, title string, paths ...string) []byte {
		t.Helper()
		p := rel
		if len(paths) > 0 {
			p = paths[0]
		}
		body := map[string]any{"items": []map[string]any{{"rel_path": p, "kind": "movie", "title": title, "year": 2020, "tmdb_id": tmdb}}}
		if rootID != "" {
			body["root_id"] = rootID
		}
		code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", body)
		if code != http.StatusOK {
			t.Fatalf("import into %q: %d %s", rootID, code, raw)
		}
		return raw
	}
	importItem("", 7001, "Twin Main")
	if raw := importItem(nas, 7002, "Twin NAS"); !strings.Contains(string(raw), `"imported":1`) {
		t.Fatalf("NAS copy not imported as its own file: %s", raw)
	}
	writeFile(t, nasDir, "Movies/Twin Copy/Twin Copy.mkv", "DUPLICATE")
	if raw := importItem(nas, 7001, "Twin Main", "Movies/Twin Copy/Twin Copy.mkv"); !strings.Contains(string(raw), "another library folder") {
		t.Fatalf("a title living in the main folder was silently merged with a NAS copy: %s", raw)
	}

	code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/scan", map[string]any{"root_id": nas, "offline": true})
	if code != http.StatusOK || !strings.Contains(string(raw), `"already_imported":true`) {
		t.Fatalf("NAS scan should mark its own copy imported: %d %s", code, raw)
	}

	stream := func(c *http.Cookie, root string) (int, string) {
		q := url.Values{"path": {rel}}
		if root != "" {
			q.Set("root_id", root)
		}
		code, raw := e.do(t, c, "", http.MethodGet, "/api/v1/player/stream?"+q.Encode(), nil)
		return code, string(raw)
	}
	if code, body := stream(e.owner, ""); code != http.StatusBadRequest {
		t.Fatalf("ambiguous path without a folder: %d %s", code, body)
	}
	if code, body := stream(e.owner, mainID); code != http.StatusOK || body != "MAIN-COPY" {
		t.Fatalf("main copy: %d %q", code, body)
	}
	if code, body := stream(e.owner, nas); code != http.StatusOK || body != "NAS-COPY" {
		t.Fatalf("NAS copy: %d %q", code, body)
	}
	if code, _ := stream(e.owner, "ffffffffffffffffffffffffffffffff"); code != http.StatusNotFound {
		t.Fatalf("unknown folder: %d", code)
	}

	code, raw = e.do(t, e.owner, "", http.MethodGet, "/api/v1/movies", nil)
	if code != http.StatusOK {
		t.Fatalf("movies: %d", code)
	}
	var movies []struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	_ = json.Unmarshal(raw, &movies)
	nasTitle := int64(0)
	for _, m := range movies {
		if m.Title == "Twin NAS" {
			nasTitle = m.ID
		}
	}
	if nasTitle == 0 {
		t.Fatalf("NAS title missing: %s", raw)
	}
	if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/users/"+e.kidID+"/title-allowlist", map[string]any{"title_id": nasTitle}); code >= 300 {
		t.Fatalf("allow NAS title: %d %s", code, raw)
	}

	if code, body := stream(e.kid, nas); code != http.StatusOK || body != "NAS-COPY" {
		t.Fatalf("kid NAS copy: %d %q", code, body)
	}
	if code, _ := stream(e.kid, mainID); code != http.StatusForbidden {
		t.Fatalf("kid opened the main-folder file with the same path: %d", code)
	}
	subQ := url.Values{"path": {"Movies/Twin (2020)/Twin (2020).en.srt"}, "root_id": {nas}}
	if code, raw := e.do(t, e.kid, "", http.MethodGet, "/api/v1/player/subtitle?"+subQ.Encode(), nil); code != http.StatusOK || !strings.Contains(string(raw), "nas subtitle") {
		t.Fatalf("kid NAS subtitle: %d %s", code, raw)
	}
	subQ.Set("root_id", mainID)
	if code, _ := e.do(t, e.kid, "", http.MethodGet, "/api/v1/player/subtitle?"+subQ.Encode(), nil); code == http.StatusOK {
		t.Fatal("kid loaded a subtitle from the main folder")
	}

	code, raw = e.do(t, e.kid, "", http.MethodGet, "/api/v1/player/library", nil)
	if code != http.StatusOK {
		t.Fatalf("kid library: %d", code)
	}
	var lib struct {
		Files []struct {
			RootID  string `json:"root_id"`
			RelPath string `json:"rel_path"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw, &lib)
	if len(lib.Files) != 1 || lib.Files[0].RootID != nas || lib.Files[0].RelPath != rel {
		t.Fatalf("kid library = %+v", lib.Files)
	}
	_, raw = e.do(t, e.owner, "", http.MethodGet, "/api/v1/player/library", nil)
	_ = json.Unmarshal(raw, &lib)
	seen := map[string]bool{}
	for _, f := range lib.Files {
		if f.RelPath == rel {
			seen[f.RootID] = true
		}
	}
	if !seen[mainID] || !seen[nas] {
		t.Fatalf("owner library should list both copies, got %+v", lib.Files)
	}

	l := e.list(t)
	for _, r := range l.Roots {
		if r.TitleCount != 1 {
			t.Errorf("folder %s title_count = %d, want 1", r.Label, r.TitleCount)
		}
		if !r.Online || r.FreeBytes == 0 {
			t.Errorf("folder %s health = online %v free %d", r.Label, r.Online, r.FreeBytes)
		}
	}
	if code, raw := e.do(t, e.owner, "", http.MethodDelete, "/api/v1/library/roots/"+nas, nil); code != http.StatusConflict {
		t.Fatalf("delete of a folder holding files: %d %s", code, raw)
	}
}
