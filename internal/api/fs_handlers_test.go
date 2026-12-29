package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fsBrowseBody struct {
	CurrentPath string `json:"current_path"`
	ParentPath  string `json:"parent_path"`
	Breadcrumbs []struct {
		Label string `json:"label"`
		Path  string `json:"path"`
	} `json:"breadcrumbs"`
	QuickRoots []struct {
		Label string `json:"label"`
		Path  string `json:"path"`
	} `json:"quick_roots"`
	Entries []struct {
		Name     string `json:"name"`
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
	} `json:"entries"`
	Writable  bool    `json:"writable"`
	FreeBytes *uint64 `json:"free_bytes"`
	Error     string  `json:"error"`
}

func TestFSBrowseListsSortedFoldersWithBreadcrumbs(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie := setupBackupVPNServer(t)
	h := srv.Handler()

	root := t.TempDir()
	for _, d := range []string{"zeta", "Alpha", "beta", ".hidden"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	get := func(c *http.Cookie, p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/fs/browse?path="+url.QueryEscape(p), nil)
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(nil, root); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous browse: got %d, want 401", rec.Code)
	}
	if rec := get(memberCookie, root); rec.Code != http.StatusForbidden {
		t.Fatalf("member browse: got %d, want 403", rec.Code)
	}

	rec := get(ownerCookie, root+string(filepath.Separator)+"."+string(filepath.Separator))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner browse: %d %s", rec.Code, rec.Body.String())
	}
	var body fsBrowseBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	cleanRoot := filepath.Clean(root)
	if body.CurrentPath != cleanRoot {
		t.Fatalf("current_path = %q, want %q", body.CurrentPath, cleanRoot)
	}
	if body.ParentPath != filepath.Dir(cleanRoot) {
		t.Fatalf("parent_path = %q", body.ParentPath)
	}
	names := []string{}
	for _, e := range body.Entries {
		names = append(names, e.Name)
		if !e.Writable {
			t.Errorf("expected %s writable", e.Name)
		}
	}
	if strings.Join(names, ",") != "Alpha,beta,zeta" {
		t.Fatalf("entries = %v, want case-insensitive sorted folders without hidden/files", names)
	}
	if !body.Writable {
		t.Fatalf("expected current folder writable")
	}
	if body.FreeBytes == nil || *body.FreeBytes == 0 {
		t.Fatalf("expected free_bytes, got %v", body.FreeBytes)
	}
	if len(body.Breadcrumbs) < 2 || body.Breadcrumbs[len(body.Breadcrumbs)-1].Path != cleanRoot {
		t.Fatalf("breadcrumbs end mismatch: %+v", body.Breadcrumbs)
	}
	if len(body.QuickRoots) == 0 {
		t.Fatalf("expected at least one quick root")
	}
	for _, q := range body.QuickRoots {
		if info, err := os.Stat(q.Path); err != nil || !info.IsDir() {
			t.Fatalf("quick root %q does not exist", q.Path)
		}
	}

	// A missing path falls back to its nearest existing ancestor.
	rec = get(ownerCookie, filepath.Join(root, "beta", "not", "there"))
	body = fsBrowseBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.CurrentPath != filepath.Join(cleanRoot, "beta") {
		t.Fatalf("fallback current_path = %q", body.CurrentPath)
	}

	// Empty path falls back to a real directory (media_dir, home or OS root).
	rec = get(ownerCookie, "")
	body = fsBrowseBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if info, err := os.Stat(body.CurrentPath); rec.Code != http.StatusOK || err != nil || !info.IsDir() {
		t.Fatalf("empty path fallback: %d %q", rec.Code, body.CurrentPath)
	}
}

func TestFSMkdirValidatesNameAndCreatesFolder(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie := setupBackupVPNServer(t)
	h := srv.Handler()
	root := t.TempDir()

	post := func(c *http.Cookie, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/system/fs/mkdir", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	mk := func(parent, name string) string {
		b, _ := json.Marshal(map[string]string{"parent": parent, "name": name})
		return string(b)
	}

	if rec := post(memberCookie, mk(root, "Movies")); rec.Code != http.StatusForbidden {
		t.Fatalf("member mkdir: got %d, want 403", rec.Code)
	}

	bad := []string{"", "  ", ".", "..", "a/b", `a\b`, "../escape", "bad\x00name", "tab\tname", ".media", "$incoming"}
	for _, name := range bad {
		if rec := post(ownerCookie, mk(root, name)); rec.Code != http.StatusBadRequest {
			t.Fatalf("mkdir name %q: got %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
	}
	if rec := post(ownerCookie, mk("relative/dir", "Movies")); rec.Code != http.StatusBadRequest {
		t.Fatalf("relative parent: got %d, want 400", rec.Code)
	}
	if rec := post(ownerCookie, mk(filepath.Join(root, "missing"), "Movies")); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing parent: got %d, want 400", rec.Code)
	}
	if rec := post(ownerCookie, `{"parent":"/tmp","name":"x","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d, want 400", rec.Code)
	}

	rec := post(ownerCookie, mk(root, "Movies 4K"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("mkdir: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	want := filepath.Join(root, "Movies 4K")
	if out.Path != want {
		t.Fatalf("created path = %q, want %q", out.Path, want)
	}
	info, err := os.Stat(want)
	if err != nil || !info.IsDir() {
		t.Fatalf("folder not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o700 != 0o700 {
		t.Fatalf("unexpected perms %v", info.Mode().Perm())
	}

	if rec := post(ownerCookie, mk(root, "Movies 4K")); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate mkdir: got %d, want 409", rec.Code)
	}
}

func TestFolderSuggestionsOwnerOnly(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie := setupBackupVPNServer(t)
	h := srv.Handler()
	get := func(c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/path/suggestions", nil)
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := get(nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: got %d", rec.Code)
	}
	if rec := get(memberCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("member: got %d", rec.Code)
	}
	rec := get(ownerCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner: got %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		InContainer *bool    `json:"in_container"`
		Mounts      []any    `json:"mounts"`
		Media       []string `json:"media"`
		Staging     []string `json:"staging"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.InContainer == nil || body.Mounts == nil || body.Media == nil || body.Staging == nil {
		t.Fatalf("missing fields: %s", rec.Body.String())
	}
	if !*body.InContainer && len(body.Media) == 0 {
		t.Fatalf("outside a container the default library folder is always offered: %s", rec.Body.String())
	}
}
