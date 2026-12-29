package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKidGenericSidecarSubtitlesInSingleVideoFolder(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	mediaDir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const srt = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
	const allowedMovie = "Movies/Toy Story (1995)/Toy Story (1995).mkv"
	write(allowedMovie, "video")
	write("Movies/Toy Story (1995)/Subs/2_English.srt", srt)
	write("Movies/Toy Story (1995)/English.srt", srt)

	// Multi-video folder: only ep1 allowlisted, generic English.srt must stay 403.
	const mixedEp1 = "TV/Mixed/Season 01/Mixed.S01E01.mkv"
	write(mixedEp1, "video")
	write("TV/Mixed/Season 01/Mixed.S01E02.mkv", "video")
	write("TV/Mixed/Season 01/English.srt", srt)

	// Unallowlisted single-video movie: generic English.srt must stay 403.
	write("Movies/Other (2024)/Other (2024).mkv", "video")
	write("Movies/Other (2024)/English.srt", srt)

	doReq := func(cookie *http.Cookie, method, path, body string) *http.Response {
		t.Helper()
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

	setup := doReq(nil, "POST", "/api/v1/auth/setup", `{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	ownerCookie := setup.Cookies()[0]
	setup.Body.Close()
	dirJSON, _ := json.Marshal(mediaDir)
	doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(dirJSON)+`}`).Body.Close()

	uKid := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"kid8","password":"KidPassword8!","role":"kid","weekly_quota":2}`)
	var kid map[string]any
	_ = json.NewDecoder(uKid.Body).Decode(&kid)
	uKid.Body.Close()
	login := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"kid8","password":"KidPassword8!"}`)
	kidCookie := login.Cookies()[0]
	login.Body.Close()

	movieJSON, _ := json.Marshal(allowedMovie)
	ep1JSON, _ := json.Marshal(mixedEp1)
	doReq(ownerCookie, "POST", "/api/v1/scanner/import",
		`{"items":[{"rel_path":`+string(movieJSON)+`,"kind":"movie","title":"Toy Story","year":1995},{"rel_path":`+string(ep1JSON)+`,"kind":"episode","title":"Mixed","season":1,"episode":1}]}`).Body.Close()

	movResp := doReq(ownerCookie, "GET", "/api/v1/movies", "")
	var movs []map[string]any
	_ = json.NewDecoder(movResp.Body).Decode(&movs)
	movResp.Body.Close()
	doReq(ownerCookie, "POST", "/api/v1/users/"+jsonNumber(kid["id"])+"/title-allowlist", `{"title_id":`+jsonNumber(movs[0]["id"])+`}`).Body.Close()

	tvResp := doReq(ownerCookie, "GET", "/api/v1/tv", "")
	var tvs []map[string]any
	_ = json.NewDecoder(tvResp.Body).Decode(&tvs)
	tvResp.Body.Close()
	doReq(ownerCookie, "POST", "/api/v1/users/"+jsonNumber(kid["id"])+"/title-allowlist", `{"title_id":`+jsonNumber(tvs[0]["id"])+`}`).Body.Close()

	// Both generic sidecars in the allowlisted single-video movie folder must load with 200 OK.
	for _, sub := range []string{
		"Movies/Toy Story (1995)/Subs/2_English.srt",
		"Movies/Toy Story (1995)/English.srt",
	} {
		r := doReq(kidCookie, "GET", "/api/v1/player/subtitle?path="+url.QueryEscape(sub), "")
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Errorf("generic subtitle for allowlisted single-video movie %q: status=%d, want 200", sub, r.StatusCode)
		}
	}

	// Multi-video folder generic sidecar and unallowlisted movie generic sidecar must stay 403.
	for _, sub := range []string{
		"TV/Mixed/Season 01/English.srt",
		"Movies/Other (2024)/English.srt",
	} {
		r := doReq(kidCookie, "GET", "/api/v1/player/subtitle?path="+url.QueryEscape(sub), "")
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("disallowed generic subtitle %q: status=%d, want 403", sub, r.StatusCode)
		}
	}
}
