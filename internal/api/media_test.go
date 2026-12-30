package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMediaRoutesRBACPathConfinementAndUnknownFields(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	mediaDir := t.TempDir()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(mediaDir, "notes.txt"), []byte("hi"), 0o644)
	_ = os.WriteFile(filepath.Join(outside, "secret.mkv"), []byte("sec"), 0o644)
	if runtime.GOOS != "windows" {
		_ = os.Symlink(filepath.Join(outside, "secret.mkv"), filepath.Join(mediaDir, "escape.mkv"))
	}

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

	mDirJSON, _ := json.Marshal(mediaDir)
	pRes := doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(mDirJSON)+`}`)
	pRes.Body.Close()

	uMem := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"mem6","password":"MemberPassword6!","role":"member","weekly_quota":5}`)
	uMem.Body.Close()
	mLogin := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"mem6","password":"MemberPassword6!"}`)
	memberCookie := mLogin.Cookies()[0]
	mLogin.Body.Close()

	// RBAC: all inspect/probe/transcode routes MUST be owner-only
	ownerRoutes := []struct{ method, path, body string }{
		{"POST", "/api/v1/media/probe", `{"rel_path":"a.mkv"}`},
		{"POST", "/api/v1/media/inspect", `{"rel_path":"a.mkv"}`},
		{"POST", "/api/v1/media/transcodes", `{"rel_path":"a.mkv","preset_id":"1080p-hevc-direct"}`},
		{"GET", "/api/v1/media/transcodes", ""},
		{"POST", "/api/v1/media/transcodes/1/cancel", `{}`},
	}
	for _, tc := range ownerRoutes {
		r1 := doReq(nil, tc.method, tc.path, tc.body)
		r1.Body.Close()
		if r1.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauth expected 401 on %s %s, got %d", tc.method, tc.path, r1.StatusCode)
		}
		r2 := doReq(memberCookie, tc.method, tc.path, tc.body)
		r2.Body.Close()
		if r2.StatusCode != http.StatusForbidden {
			t.Errorf("member expected 403 on %s %s, got %d", tc.method, tc.path, r2.StatusCode)
		}
	}

	// Path confinement checks on /api/v1/media/inspect
	badCases := []struct {
		body string
		want int
	}{
		{`{"rel_path":"../../etc/passwd"}`, http.StatusForbidden},
		{`{"rel_path":"notes.txt"}`, http.StatusBadRequest},
		{`{"rel_path":".clip.vibarr.tmp.1.mkv"}`, http.StatusBadRequest},
		{`{"rel_path":"missing.mkv"}`, http.StatusNotFound},
		{`{"rel_path":"a.mkv","ffmpeg_args":["-y"]}`, http.StatusBadRequest},
	}
	if runtime.GOOS != "windows" {
		badCases = append(badCases, struct {
			body string
			want int
		}{`{"rel_path":"escape.mkv"}`, http.StatusForbidden})
	}
	for _, tc := range badCases {
		r := doReq(ownerCookie, "POST", "/api/v1/media/inspect", tc.body)
		r.Body.Close()
		if r.StatusCode != tc.want {
			t.Errorf("inspect %s got status %d, want %d", tc.body, r.StatusCode, tc.want)
		}
	}

	// Unknown JSON field on POST /api/v1/media/transcodes -> 400
	rUnk := doReq(ownerCookie, "POST", "/api/v1/media/transcodes", `{"rel_path":"missing.mkv","preset_id":"1080p-hevc-direct","ffmpeg_args":["-exec"]}`)
	rUnk.Body.Close()
	if rUnk.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown ffmpeg_args field, got %d", rUnk.StatusCode)
	}
}
