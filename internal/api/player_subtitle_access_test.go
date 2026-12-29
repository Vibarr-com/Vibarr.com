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

func TestKidCanLoadSubtitlesTheLibraryListsForAnAllowedVideo(t *testing.T) {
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
	const episode = "TV/Zoo Show/Season 01/Zoo.Show.S01E01.mkv"
	write(episode, "video")
	write("TV/Zoo Show/Season 01/Subs/Zoo.Show.S01E01.en.srt", srt)
	write("Movies/Other Film/Other.Film.mkv", "video")
	write("Movies/Other Film/Subs/Other.Film.en.srt", srt)
	write("Movies/Other Film/English.srt", srt)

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

	uKid := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"kid7","password":"KidPassword7!","role":"kid","weekly_quota":2}`)
	var kid map[string]any
	_ = json.NewDecoder(uKid.Body).Decode(&kid)
	uKid.Body.Close()
	login := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"kid7","password":"KidPassword7!"}`)
	kidCookie := login.Cookies()[0]
	login.Body.Close()

	episodeJSON, _ := json.Marshal(episode)
	doReq(ownerCookie, "POST", "/api/v1/scanner/import",
		`{"items":[{"rel_path":`+string(episodeJSON)+`,"kind":"episode","title":"Zoo Show","season":1,"episode":1}]}`).Body.Close()
	tvResp := doReq(ownerCookie, "GET", "/api/v1/tv", "")
	var tv []map[string]any
	_ = json.NewDecoder(tvResp.Body).Decode(&tv)
	tvResp.Body.Close()
	if len(tv) != 1 {
		t.Fatalf("expected the imported show, got %d titles", len(tv))
	}
	doReq(ownerCookie, "POST", "/api/v1/users/"+jsonNumber(kid["id"])+"/title-allowlist", `{"title_id":`+jsonNumber(tv[0]["id"])+`}`).Body.Close()

	lib := doReq(kidCookie, "GET", "/api/v1/player/library", "")
	var out struct {
		Files []struct {
			RelPath   string   `json:"rel_path"`
			Subtitles []string `json:"subtitles"`
		} `json:"files"`
	}
	_ = json.NewDecoder(lib.Body).Decode(&out)
	lib.Body.Close()
	if len(out.Files) != 1 || len(out.Files[0].Subtitles) != 1 {
		t.Fatalf("kid library should list the episode with its subtitle, got %+v", out.Files)
	}
	for _, sub := range out.Files[0].Subtitles {
		r := doReq(kidCookie, "GET", "/api/v1/player/subtitle?path="+url.QueryEscape(sub), "")
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Errorf("listed subtitle %q: status=%d, want 200", sub, r.StatusCode)
		}
	}
	for _, sub := range []string{"Movies/Other Film/Subs/Other.Film.en.srt", "Movies/Other Film/English.srt"} {
		r := doReq(kidCookie, "GET", "/api/v1/player/subtitle?path="+url.QueryEscape(sub), "")
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("subtitle of a video not on the allowlist %q: status=%d, want 403", sub, r.StatusCode)
		}
	}
}
