package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// Behind a reverse proxy at /vibarr, an HLS playlist served from
// /vibarr/api/v1/player/iptv/stream/{id} must only reference URIs that resolve back under /vibarr,
// and every rewritten segment/key/variant URI must be fetchable through the subpath.
func TestIPTVHLSRewriteWorksBehindBaseURLSubpath(t *testing.T) {
	upMux := http.NewServeMux()
	upMux.HandleFunc("/live/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nlow/index.m3u8\n")
	})
	upMux.HandleFunc("/live/low/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"/keys/k.bin\"\n#EXTINF:6.0,\nseg1.ts\n")
	})
	upMux.HandleFunc("/live/low/seg1.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = io.WriteString(w, "G\x00TSDATA")
	})
	upMux.HandleFunc("/keys/k.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "\x00\x01KEY")
	})
	up := httptest.NewServer(upMux)
	defer up.Close()

	_, ts := newTestServer(t)
	cl, cookies := setupOwnerClient(t, ts.URL)

	resp := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/system/hosting", `{"base_url":"/vibarr"}`)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH hosting: %d", resp.StatusCode)
	}

	m3u := "#EXTM3U\n#EXTINF:-1 tvg-id=\"news\",News\n" + up.URL + "/live/master.m3u8\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": m3u, "filename": "home.m3u"})
	resp = doAuthedJSON(t, cl, cookies, http.MethodPost, ts.URL+"/vibarr/api/v1/iptv/playlists", string(body))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create playlist via subpath: %d", resp.StatusCode)
	}
	resp = doAuthedJSON(t, cl, cookies, http.MethodGet, ts.URL+"/vibarr/api/v1/player/iptv/channels", "")
	var chans []struct {
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&chans)
	_ = resp.Body.Close()
	if len(chans) != 1 {
		t.Fatalf("expected 1 channel, got %d", len(chans))
	}
	id := strconv.FormatInt(chans[0].ID, 10)

	fetch := func(u string) (int, string) {
		t.Helper()
		r := doAuthedJSON(t, cl, cookies, http.MethodGet, u, "")
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	// Collect every URI (plain lines and URI="..." attributes) in a playlist.
	uris := func(pl string) []string {
		var out []string
		for _, line := range strings.Split(pl, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if !strings.HasPrefix(line, "#") {
				out = append(out, line)
				continue
			}
			if i := strings.Index(line, `URI="`); i >= 0 {
				rest := line[i+5:]
				if j := strings.IndexByte(rest, '"'); j >= 0 {
					out = append(out, rest[:j])
				}
			}
		}
		return out
	}
	resolveAll := func(playlistURL, pl string) []string {
		t.Helper()
		base, _ := url.Parse(playlistURL)
		var out []string
		for _, ref := range uris(pl) {
			if strings.HasPrefix(ref, "/") || strings.Contains(ref, "://") {
				t.Fatalf("rewritten URI must be relative so it survives a subpath, got %q", ref)
			}
			u, err := base.Parse(ref)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(u.Path, "/vibarr/api/v1/player/iptv/stream/"+id) {
				t.Fatalf("URI %q resolved outside the subpath: %s", ref, u.Path)
			}
			out = append(out, u.String())
		}
		return out
	}

	masterURL := ts.URL + "/vibarr/api/v1/player/iptv/stream/" + id
	st, master := fetch(masterURL)
	if st != http.StatusOK || !strings.Contains(master, "#EXT-X-STREAM-INF") {
		t.Fatalf("master playlist via subpath: %d %q", st, master)
	}
	variants := resolveAll(masterURL, master)
	if len(variants) != 1 {
		t.Fatalf("expected 1 variant, got %v", variants)
	}
	st, media := fetch(variants[0])
	if st != http.StatusOK {
		t.Fatalf("variant playlist via subpath: %d %q", st, media)
	}
	refs := resolveAll(variants[0], media)
	if len(refs) != 2 {
		t.Fatalf("expected key + segment URIs, got %v\n%s", refs, media)
	}
	got := map[string]bool{}
	for _, u := range refs {
		st, b := fetch(u)
		if st != http.StatusOK {
			t.Fatalf("GET %s: %d %s", u, st, b)
		}
		got[b] = true
	}
	if !got["G\x00TSDATA"] || !got["\x00\x01KEY"] {
		t.Fatalf("segment/key bodies not proxied through the subpath: %v", got)
	}
}

// An encoded slash inside a path parameter must stay one segment after the /vibarr prefix is
// stripped (stale RawPath used to decode it into extra segments and fall through to the SPA).
func TestBaseURLStripKeepsEscapedPathInSync(t *testing.T) {
	_, ts := newTestServer(t)
	cl, cookies := setupOwnerClient(t, ts.URL)
	resp := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/system/hosting", `{"base_url":"/vibarr"}`)
	_ = resp.Body.Close()

	for _, p := range []string{"/api/v1/player/iptv/stream/7%2F8", "/vibarr/api/v1/player/iptv/stream/7%2F8"} {
		r := doAuthedJSON(t, cl, cookies, http.MethodGet, ts.URL+p, "")
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "invalid id") {
			t.Fatalf("GET %s: expected 400 invalid id from the stream handler, got %d %.120s", p, r.StatusCode, b)
		}
	}
}
