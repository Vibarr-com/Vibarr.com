package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type liveTranscodeEnv struct {
	t           *testing.T
	ts          *httptest.Server
	mediaDir    string
	owner       *http.Cookie
	member      *http.Cookie
	kid         *http.Cookie
	allowedPath string
	blockedPath string
}

func (e *liveTranscodeEnv) do(cookie *http.Cookie, method, path, body string) (int, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func newLiveTranscodeEnv(t *testing.T) *liveTranscodeEnv {
	t.Helper()
	_, ts := newTestServer(t)
	e := &liveTranscodeEnv{
		t:           t,
		ts:          ts,
		mediaDir:    t.TempDir(),
		allowedPath: "TV/Kids Show/Season 01/Kids.Show.S01E01.mkv",
		blockedPath: "Movies/Adult Film/Adult.Film.mkv",
	}
	for _, rel := range []string{e.allowedPath, e.blockedPath} {
		full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("not-a-real-video-but-regular-file"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/setup", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	req.Header.Set("Content-Type", "application/json")
	setup, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	e.owner = setup.Cookies()[0]
	setup.Body.Close()

	dirJSON, _ := json.Marshal(e.mediaDir)
	if code, _ := e.do(e.owner, "PATCH", "/api/v1/settings", `{"media_dir":`+string(dirJSON)+`}`); code != http.StatusOK {
		t.Fatalf("set media_dir: %d", code)
	}
	if code, _ := e.do(e.owner, "POST", "/api/v1/users", `{"username":"member1","password":"MemberPassword1!","role":"member"}`); code >= 300 {
		t.Fatalf("create member: %d", code)
	}
	if code, _ := e.do(e.owner, "POST", "/api/v1/users", `{"username":"kid7","password":"KidPassword7!","role":"kid","weekly_quota":2}`); code >= 300 {
		t.Fatalf("create kid: %d", code)
	}
	login := func(u, p string) *http.Cookie {
		r, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"`+u+`","password":"`+p+`"}`))
		r.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(r)
		if err != nil || len(resp.Cookies()) == 0 {
			t.Fatalf("login %s failed: %v", u, err)
		}
		resp.Body.Close()
		return resp.Cookies()[0]
	}
	e.member = login("member1", "MemberPassword1!")
	e.kid = login("kid7", "KidPassword7!")
	return e
}

func TestLiveTranscodeSettingsOwnerOnlyAndValidation(t *testing.T) {
	e := newLiveTranscodeEnv(t)

	// Unauthenticated -> 401
	if code, _ := e.do(nil, "GET", "/api/v1/player/transcode/settings", ""); code != http.StatusUnauthorized {
		t.Fatalf("unauth GET settings = %d, want 401", code)
	}
	// Member and kid -> 403
	for name, c := range map[string]*http.Cookie{"member": e.member, "kid": e.kid} {
		if code, _ := e.do(c, "GET", "/api/v1/player/transcode/settings", ""); code != http.StatusForbidden {
			t.Fatalf("%s GET settings = %d, want 403", name, code)
		}
		if code, _ := e.do(c, "PUT", "/api/v1/player/transcode/settings", `{"enabled":false}`); code != http.StatusForbidden {
			t.Fatalf("%s PUT settings = %d, want 403", name, code)
		}
	}

	// Owner GET returns default policy, gpus, balancer, active_sessions
	code, body := e.do(e.owner, "GET", "/api/v1/player/transcode/settings", "")
	if code != http.StatusOK {
		t.Fatalf("owner GET settings = %d (%v)", code, body)
	}
	if _, ok := body["policy"].(map[string]any); !ok {
		t.Fatalf("missing policy object: %v", body)
	}
	if _, ok := body["balancer"].(map[string]any); !ok {
		t.Fatalf("missing balancer object: %v", body)
	}

	// Owner PUT saves multi-GPU weighted policy
	payload := `{
		"enabled": true,
		"hw_mode": "selected",
		"balance_strategy": "weighted",
		"primary_gpu_id": "nvenc:0",
		"gpu_allocations": [
			{"device_id": "nvenc:0", "enabled": true, "weight_pct": 80, "max_streams": 6},
			{"device_id": "qsv:0", "enabled": true, "weight_pct": 20, "max_streams": 2}
		],
		"allow_cpu_fallback": true,
		"cpu_preset": "veryfast",
		"cpu_threads": 4,
		"cpu_max_streams": 2,
		"max_concurrent": 8,
		"default_max_bitrate_kbps": 12000,
		"prefer_hevc_apple": true,
		"hdr_tone_mapping": true,
		"throttle_buffer_sec": 120
	}`
	code, saved := e.do(e.owner, "PUT", "/api/v1/player/transcode/settings", payload)
	if code != http.StatusOK {
		t.Fatalf("owner PUT valid policy = %d (%v)", code, saved)
	}
	pol := saved["policy"].(map[string]any)
	if pol["primary_gpu_id"] != "nvenc:0" || pol["balance_strategy"] != "weighted" {
		t.Fatalf("unexpected saved policy: %v", pol)
	}

	// Validation rejects bad strategy, bad weight, and unknown fields
	for _, bad := range []string{
		`{"balance_strategy":"random"}`,
		`{"gpu_allocations":[{"device_id":"nvenc:0","enabled":true,"weight_pct":150,"max_streams":4}]}`,
		`{"hw_mode":"magic"}`,
		`{"unknown_field":true}`,
	} {
		if code, _ := e.do(e.owner, "PUT", "/api/v1/player/transcode/settings", bad); code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d, want 400", bad, code)
		}
	}

	// System pulse exposes live_transcodes and transcode_load to owner
	code, pulse := e.do(e.owner, "GET", "/api/v1/system/pulse", "")
	if code != http.StatusOK {
		t.Fatalf("GET pulse = %d", code)
	}
	if _, ok := pulse["transcode_load"]; !ok {
		t.Fatalf("pulse missing transcode_load: %v", pulse)
	}
}

func TestPlayInfoAndHLSSecurityAndTraversal(t *testing.T) {
	e := newLiveTranscodeEnv(t)

	// Path traversal rejected on play-info, hls/start, and fmp4 transcode
	for _, bad := range []string{"../etc/passwd.mkv", "/etc/passwd.mkv", "Movies/../../secret.mp4"} {
		body := `{"path":"` + bad + `"}`
		if code, _ := e.do(e.owner, "POST", "/api/v1/player/play-info", body); code != http.StatusBadRequest && code != http.StatusForbidden {
			t.Fatalf("play-info traversal %q = %d, want 400/403", bad, code)
		}
		if code, _ := e.do(e.owner, "POST", "/api/v1/player/hls/start", body); code != http.StatusBadRequest && code != http.StatusForbidden {
			t.Fatalf("hls/start traversal %q = %d, want 400/403", bad, code)
		}
		if code, _ := e.do(e.owner, "GET", "/api/v1/player/transcode?path="+url.QueryEscape(bad), ""); code != http.StatusBadRequest && code != http.StatusForbidden {
			t.Fatalf("transcode traversal %q = %d, want 400/403", bad, code)
		}
	}

	// Kid allowlist blocks unapproved movie on play-info, hls/start, and transcode
	blockedJSON := `{"path":"` + e.blockedPath + `"}`
	if code, _ := e.do(e.kid, "POST", "/api/v1/player/play-info", blockedJSON); code != http.StatusForbidden {
		t.Fatalf("kid play-info blocked movie = %d, want 403", code)
	}
	if code, _ := e.do(e.kid, "POST", "/api/v1/player/hls/start", blockedJSON); code != http.StatusForbidden {
		t.Fatalf("kid hls/start blocked movie = %d, want 403", code)
	}
	if code, _ := e.do(e.kid, "GET", "/api/v1/player/transcode?path="+url.QueryEscape(e.blockedPath), ""); code != http.StatusForbidden {
		t.Fatalf("kid transcode blocked movie = %d, want 403", code)
	}

	// Invalid HLS segment names rejected with 400
	sid := "0123456789abcdef0123456789abcdef"
	for _, seg := range []string{"secret.txt", "seg_00001.exe", "index.m3u8.bak", "seg_1.ts"} {
		if code, _ := e.do(e.owner, "GET", "/api/v1/player/hls/"+sid+"/"+seg, ""); code != http.StatusBadRequest {
			t.Fatalf("bad segment %q = %d, want 400", seg, code)
		}
	}
	// Missing HLS session returns 404
	if code, _ := e.do(e.owner, "GET", "/api/v1/player/hls/"+sid+"/index.m3u8", ""); code != http.StatusNotFound {
		t.Fatalf("missing playlist = %d, want 404", code)
	}
	if code, _ := e.do(e.owner, "GET", "/api/v1/player/hls/"+sid+"/seg_00000.ts", ""); code != http.StatusNotFound {
		t.Fatalf("missing segment = %d, want 404", code)
	}
	if code, _ := e.do(e.owner, "DELETE", "/api/v1/player/hls/"+sid, ""); code != http.StatusNotFound {
		t.Fatalf("delete missing session = %d, want 404", code)
	}
}
