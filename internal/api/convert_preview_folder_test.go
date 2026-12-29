package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvertRulesPreviewTargetsSpecificFolderAndBlocksTraversal(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	mediaDir := t.TempDir()
	// Configure media_dir via settings PATCH as owner.
	setBody, _ := json.Marshal(map[string]any{"media_dir": mediaDir})
	setReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(string(setBody)))
	setReq.Header.Set("Content-Type", "application/json")
	setReq.AddCookie(ownerCookie)
	setRec := httptest.NewRecorder()
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("set media_dir = %d: %s", setRec.Code, setRec.Body.String())
	}

	// Create video files in two separate folders.
	moviePath := filepath.Join(mediaDir, "Movies", "Arrival (2016)", "Arrival.mkv")
	tvPath := filepath.Join(mediaDir, "TV", "Chernobyl", "Season 01", "Chernobyl - S01E01.mkv")
	for _, p := range []string{moviePath, tvPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte{0x1A, 0x45, 0xDF, 0xA3, 0, 0, 0, 0}, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	post := func(c *http.Cookie, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/media/convert-rules/preview", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// RBAC: anonymous 401, member 403, kid 403.
	if rec := post(nil, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	if rec := post(memberCookie, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member status = %d, want 403", rec.Code)
	}
	if rec := post(kidCookie, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("kid status = %d, want 403", rec.Code)
	}

	// Targeting folder "TV/Chernobyl" must return ONLY Chernobyl, never Arrival.
	rec := post(ownerCookie, `{"target_preset":"1080p-av1-compact","min_size_gb":0,"folder":"TV/Chernobyl"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder preview status = %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Folder  string `json:"folder"`
		Scanned int    `json:"scanned"`
		Items   []struct {
			RelPath string `json:"rel_path"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Folder != "TV/Chernobyl" || res.Scanned != 1 || len(res.Items) != 1 || !strings.HasPrefix(res.Items[0].RelPath, "TV/Chernobyl/") {
		t.Fatalf("expected only TV/Chernobyl file, got folder=%q scanned=%d items=%+v", res.Folder, res.Scanned, res.Items)
	}

	// Path traversal, absolute path, and missing folder must be rejected with 400.
	for _, bad := range []string{`{"folder":"../../etc"}`, `{"folder":"/etc"}`, `{"folder":"Movies/DoesNotExist"}`} {
		if rec := post(ownerCookie, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad folder %s status = %d, want 400 (%s)", bad, rec.Code, rec.Body.String())
		}
	}
}
