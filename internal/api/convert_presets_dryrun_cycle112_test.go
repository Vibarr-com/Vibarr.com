package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaCustomPresetsCRUDAndDryRunEndpoints(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	doReq := func(cookie *http.Cookie, method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return r
	}

	sResp := doReq(nil, "POST", "/api/v1/auth/setup", `{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	ownerCookie := sResp.Cookies()[0]
	sResp.Body.Close()

	mediaDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(mediaDir, "sample.mp4"), []byte("not-a-real-video"), 0o644)
	mDirJSON, _ := json.Marshal(mediaDir)
	pRes := doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(mDirJSON)+`}`)
	pRes.Body.Close()

	// 1. Create custom conversion profile
	resp := doReq(ownerCookie, "POST", "/api/v1/media/presets", `{
		"name": "4K High Quality HEVC",
		"description": "Keep 4K HDR10 with Q20",
		"container": "mp4",
		"video_codec": "hevc",
		"max_height": 2160,
		"quality": 20,
		"speed_preset": "balanced",
		"bit_depth": 10,
		"audio_action": "copy_or_aac",
		"audio_bitrate_k": 320,
		"subtitle_mode": "english_only"
	}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create preset status = %d, want 201", resp.StatusCode)
	}
	var created struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Quality int    `json:"quality"`
		Builtin bool   `json:"builtin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID != "custom-4k-high-quality-hevc" || created.Quality != 20 || created.Builtin {
		t.Fatalf("unexpected created preset: %+v", created)
	}

	// 2. Verify custom profile appears in GET /api/v1/media/presets
	listResp := doReq(ownerCookie, "GET", "/api/v1/media/presets", "")
	defer listResp.Body.Close()
	var list []struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&list)
	found := false
	for _, p := range list {
		if p.ID == created.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("created preset %q not found in /api/v1/media/presets", created.ID)
	}

	// 3. Patch custom profile quality 20 -> 26
	patchResp := doReq(ownerCookie, "PATCH", "/api/v1/media/presets/"+created.ID, `{
		"name": "4K Balanced HEVC",
		"container": "mp4",
		"video_codec": "hevc",
		"max_height": 2160,
		"quality": 26,
		"speed_preset": "fast",
		"bit_depth": 10,
		"audio_action": "copy_or_aac",
		"subtitle_mode": "keep_compatible"
	}`)
	patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("patch preset status = %d, want 200", patchResp.StatusCode)
	}

	// 4. Dry-run endpoint rejects path traversal cleanly (403 Forbidden)
	drResp := doReq(ownerCookie, "POST", "/api/v1/media/transcodes/dry-run", `{"rel_path":"../etc/passwd","preset_id":"`+created.ID+`"}`)
	drResp.Body.Close()
	if drResp.StatusCode != http.StatusForbidden {
		t.Fatalf("dry-run traversal expected 403, got %d", drResp.StatusCode)
	}

	// 5. Deleting builtin returns 409; deleting custom succeeds (200)
	delBuiltinResp := doReq(ownerCookie, "DELETE", "/api/v1/media/presets/1080p-hevc-direct", "")
	delBuiltinResp.Body.Close()
	if delBuiltinResp.StatusCode != http.StatusConflict {
		t.Fatalf("delete builtin expected 409, got %d", delBuiltinResp.StatusCode)
	}

	delResp := doReq(ownerCookie, "DELETE", "/api/v1/media/presets/"+created.ID, "")
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete custom preset expected 200, got %d", delResp.StatusCode)
	}
}
