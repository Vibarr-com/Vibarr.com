package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaLibraryBrowseFoldersFilesRBACAndTraversal(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	mediaDir := t.TempDir()
	setBody, _ := json.Marshal(map[string]any{"media_dir": mediaDir})
	setReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(string(setBody)))
	setReq.Header.Set("Content-Type", "application/json")
	setReq.AddCookie(ownerCookie)
	setRec := httptest.NewRecorder()
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("set media_dir = %d: %s", setRec.Code, setRec.Body.String())
	}

	// Build a nested movie + TV directory layout plus skipped hidden/recycle folders.
	for _, rel := range []string{
		"Movies/Arrival (2016)/Arrival.mkv",
		"TV/Chernobyl/Season 01/Chernobyl - S01E01.mkv",
		"TV/Chernobyl/Season 01/Chernobyl - S01E01 [Optimized].mp4",
		"TV/Chernobyl/Season 01/Chernobyl - S01E01 [Test Sample].mp4",
		".hidden/secret.mkv",
		"#recycle/old.mkv",
		"Extras/bonus.mkv",
	} {
		p := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte{0x1A, 0x45, 0xDF, 0xA3, 0, 0, 0, 0}, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	get := func(c *http.Cookie, q string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/media/library-browse"+q, nil)
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// RBAC checks.
	if rec := get(nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	if rec := get(memberCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("member status = %d, want 403", rec.Code)
	}
	if rec := get(kidCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("kid status = %d, want 403", rec.Code)
	}

	// Root browse should list only Movies and TV (excluding .hidden, #recycle, Extras).
	rec := get(ownerCookie, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("root browse = %d: %s", rec.Code, rec.Body.String())
	}
	var rootRes struct {
		Path    string `json:"path"`
		Folders []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"folders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rootRes); err != nil {
		t.Fatal(err)
	}
	if rootRes.Path != "" || len(rootRes.Folders) != 2 || rootRes.Folders[0].Name != "Movies" || rootRes.Folders[1].Name != "TV" {
		t.Fatalf("unexpected root browse: %+v", rootRes)
	}

	// Recursive browse on TV/Chernobyl returns only Chernobyl files with mediaDir-relative rel_path and variant tags.
	rec = get(ownerCookie, "?path="+url.QueryEscape("TV/Chernobyl")+"&recursive=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("recursive browse = %d: %s", rec.Code, rec.Body.String())
	}
	var tvRes struct {
		Path   string `json:"path"`
		Parent string `json:"parent"`
		Files  []struct {
			Name     string `json:"name"`
			RelPath  string `json:"rel_path"`
			Variant  string `json:"variant"`
			IsSample bool   `json:"is_sample"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tvRes); err != nil {
		t.Fatal(err)
	}
	if tvRes.Path != "TV/Chernobyl" || tvRes.Parent != "TV" || len(tvRes.Files) != 3 {
		t.Fatalf("unexpected TV/Chernobyl browse: %+v", tvRes)
	}
	foundSample := false
	foundOpt := false
	for _, f := range tvRes.Files {
		if !strings.HasPrefix(f.RelPath, "TV/Chernobyl/") {
			t.Fatalf("rel_path %q missing folder prefix", f.RelPath)
		}
		if f.IsSample && f.Variant == "Test Sample" {
			foundSample = true
		}
		if f.Variant == "Optimized" {
			foundOpt = true
		}
	}
	if !foundSample || !foundOpt {
		t.Fatalf("expected sample and optimized variants in %+v", tvRes.Files)
	}

	// Traversal, absolute paths, and missing folders must fail with 400.
	for _, bad := range []string{"../../etc", "/etc", "Movies/Missing"} {
		if rec := get(ownerCookie, "?path="+url.QueryEscape(bad)); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad path %q status = %d, want 400 (%s)", bad, rec.Code, rec.Body.String())
		}
	}
}
