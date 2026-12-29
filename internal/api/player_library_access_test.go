package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKidSeesAllowedFileInALibraryLargerThanTheListLimit(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	mediaDir := t.TempDir()
	write := func(rel string) {
		t.Helper()
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 230; i++ {
		write(fmt.Sprintf("Movies/A Film %03d/film.mkv", i))
	}
	const episode = "TV/Zoo Show/Season 01/Zoo.Show.S01E01.1080p.WEB-DL.mkv"
	write(episode)
	write("TV/Zoo Show/Season 01/Zoo.Show.S01E01.vibarr.tmp.4242.mkv")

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
	libraryPaths := func(cookie *http.Cookie) []string {
		t.Helper()
		r := doReq(cookie, "GET", "/api/v1/player/library", "")
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("player/library status=%d", r.StatusCode)
		}
		var out struct {
			Files []struct {
				RelPath string `json:"rel_path"`
			} `json:"files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		paths := make([]string, 0, len(out.Files))
		for _, f := range out.Files {
			paths = append(paths, f.RelPath)
		}
		return paths
	}

	setup := doReq(nil, "POST", "/api/v1/auth/setup", `{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	ownerCookie := setup.Cookies()[0]
	setup.Body.Close()

	dirJSON, _ := json.Marshal(mediaDir)
	if r := doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(dirJSON)+`}`); r.StatusCode != http.StatusOK {
		t.Fatalf("PATCH settings: %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	uKid := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"kid7","password":"KidPassword7!","role":"kid","weekly_quota":2}`)
	var kid map[string]any
	_ = json.NewDecoder(uKid.Body).Decode(&kid)
	uKid.Body.Close()
	login := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"kid7","password":"KidPassword7!"}`)
	kidCookie := login.Cookies()[0]
	login.Body.Close()

	episodeJSON, _ := json.Marshal(episode)
	imp := doReq(ownerCookie, "POST", "/api/v1/scanner/import",
		`{"items":[{"rel_path":`+string(episodeJSON)+`,"kind":"episode","title":"Zoo Show","season":1,"episode":1}]}`)
	if imp.StatusCode != http.StatusOK {
		t.Fatalf("scanner/import status=%d", imp.StatusCode)
	}
	imp.Body.Close()

	if got := libraryPaths(kidCookie); len(got) != 0 {
		t.Fatalf("kid must see nothing before a title is approved, got %v", got)
	}

	tvResp := doReq(ownerCookie, "GET", "/api/v1/tv", "")
	var tv []map[string]any
	_ = json.NewDecoder(tvResp.Body).Decode(&tv)
	tvResp.Body.Close()
	if len(tv) != 1 {
		t.Fatalf("expected the imported show, got %d titles", len(tv))
	}
	allow := doReq(ownerCookie, "POST", "/api/v1/users/"+jsonNumber(kid["id"])+"/title-allowlist", `{"title_id":`+jsonNumber(tv[0]["id"])+`}`)
	allow.Body.Close()

	got := libraryPaths(kidCookie)
	if len(got) != 1 || got[0] != episode {
		t.Fatalf("kid must see exactly the approved episode even though 230 other files sort first, got %v", got)
	}
	if n := len(libraryPaths(ownerCookie)); n != 200 {
		t.Fatalf("owner list should still stop at 200 files, got %d", n)
	}
}

func TestConversionWorkFilesCannotBeStreamed(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	mediaDir := t.TempDir()
	dir := filepath.Join(mediaDir, "Movies", "Film (2020)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Film.mkv", "Film.vibarr.tmp.991.mkv", "Film.mkv.vibarr.bak"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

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
	if r := doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(dirJSON)+`}`); r.StatusCode != http.StatusOK {
		t.Fatalf("PATCH settings: %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	uMem := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"member7","password":"MemberPassword7!","role":"member","weekly_quota":5}`)
	uMem.Body.Close()
	login := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"member7","password":"MemberPassword7!"}`)
	memberCookie := login.Cookies()[0]
	login.Body.Close()

	status := func(rel string) int {
		t.Helper()
		r := doReq(memberCookie, "GET", "/api/v1/player/stream?path="+strings.ReplaceAll(rel, " ", "%20"), "")
		defer r.Body.Close()
		return r.StatusCode
	}
	if got := status("Movies/Film (2020)/Film.mkv"); got != http.StatusOK {
		t.Fatalf("the finished file must stream, got %d", got)
	}
	if got := status("Movies/Film (2020)/Film.vibarr.tmp.991.mkv"); got != http.StatusNotFound {
		t.Fatalf("a half-written conversion file must not stream, got %d", got)
	}
	if got := status("Movies/Film (2020)/Film.MKV.vibarr.bak"); got == http.StatusOK {
		t.Fatalf("a conversion backup must not stream, got %d", got)
	}
}
