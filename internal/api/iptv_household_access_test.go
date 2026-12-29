package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// iptvHousehold is a test instance with an owner, a member and a kid signed in.
type iptvHousehold struct {
	t      *testing.T
	srv    *api.Server
	base   string
	client *http.Client
	owner  *http.Cookie
	member *http.Cookie
	kid    *http.Cookie
}

func newIPTVHousehold(t *testing.T) *iptvHousehold {
	t.Helper()
	srv, ts := newTestServer(t)
	h := &iptvHousehold{t: t, srv: srv, base: ts.URL, client: &http.Client{
		// A viewer's browser must never be sent anywhere else, so redirects are surfaced, not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	resp, err := h.client.Post(h.base+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	h.owner = resp.Cookies()[0]
	resp.Body.Close()
	h.member = h.addUser("viewer", "member")
	h.kid = h.addUser("kiddo", "kid")
	return h
}

func (h *iptvHousehold) addUser(name, role string) *http.Cookie {
	h.t.Helper()
	if st, b := h.do(h.owner, "POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":"UserPassword1!","role":%q}`, name, role)); st != http.StatusCreated {
		h.t.Fatalf("create %s: %d %s", role, st, b)
	}
	resp, err := h.client.Post(h.base+"/api/v1/auth/login", "application/json", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":"UserPassword1!"}`, name)))
	if err != nil || resp.StatusCode != http.StatusOK {
		h.t.Fatalf("login %s failed", name)
	}
	defer resp.Body.Close()
	return resp.Cookies()[0]
}

func (h *iptvHousehold) get(c *http.Cookie, path string) *http.Response {
	h.t.Helper()
	req, _ := http.NewRequest("GET", h.base+path, nil)
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

func (h *iptvHousehold) do(c *http.Cookie, method, path, body string) (int, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (h *iptvHousehold) setting(body string) {
	h.t.Helper()
	if st, b := h.do(h.owner, "PATCH", "/api/v1/settings", body); st != http.StatusOK {
		h.t.Fatalf("PATCH settings %s: %d %s", body, st, b)
	}
}

func (h *iptvHousehold) channels(c *http.Cookie, query string) []map[string]any {
	h.t.Helper()
	st, b := h.do(c, "GET", "/api/v1/player/iptv/channels"+query, "")
	if st != http.StatusOK {
		h.t.Fatalf("channels%s: %d %s", query, st, b)
	}
	var list []map[string]any
	if err := json.Unmarshal(b, &list); err != nil {
		h.t.Fatalf("channels%s: %v in %s", query, err, b)
	}
	return list
}

// Live TV stays closed to household accounts until the owner switches it on; once on, a member can
// browse, search and play, a kid still only gets kid-safe channels, and nobody but the owner can
// manage sources.
func TestIPTVHouseholdAccessFollowsOwnerSwitch(t *testing.T) {
	h := newIPTVHousehold(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = io.WriteString(w, "TS-PAYLOAD"+r.URL.Path)
	}))
	defer up.Close()
	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="news" group-title="News",News 24` + "\n" + up.URL + "/live/1.ts\n" +
		`#EXTINF:-1 tvg-id="toons" group-title="Kids",Toon Time` + "\n" + up.URL + "/live/2.ts\n" +
		`#EXTINF:-1 tvg-id="sport" group-title="Sports",Match Day` + "\n" + up.URL + "/live/3.ts\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": m3u, "filename": "home.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	h.setting(`{"module_iptv":true}`)
	owned := h.channels(h.owner, "")
	if len(owned) != 3 {
		t.Fatalf("owner should see 3 channels, got %d", len(owned))
	}
	ids := map[string]int64{}
	for _, c := range owned {
		ids[c["name"].(string)] = int64(c["id"].(float64))
	}
	if st, b := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", ids["Toon Time"]), `{"kid_safe":true}`); st != http.StatusOK {
		t.Fatalf("mark kid-safe: %d %s", st, b)
	}
	viewerPaths := []string{
		"/api/v1/player/iptv/channels", "/api/v1/player/iptv/guide",
		fmt.Sprintf("/api/v1/player/iptv/stream/%d?remux=0", ids["Toon Time"]),
		fmt.Sprintf("/api/v1/player/iptv/logo/%d", ids["Toon Time"]),
	}
	moduleShown := func(c *http.Cookie) bool {
		t.Helper()
		st, b := h.do(c, "GET", "/api/v1/settings", "")
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		if st != http.StatusOK {
			t.Fatalf("GET settings: %d %s", st, b)
		}
		return out["module_iptv"] == true
	}
	assertClosed := func(when string) {
		t.Helper()
		for name, c := range map[string]*http.Cookie{"member": h.member, "kid": h.kid} {
			for _, p := range viewerPaths {
				if st, b := h.do(c, "GET", p, ""); st != http.StatusForbidden {
					t.Errorf("%s: %s GET %s: expected 403, got %d %s", when, name, p, st, b)
				}
			}
			if moduleShown(c) {
				t.Errorf("%s: Live TV must be hidden from the %s navigation", when, name)
			}
		}
	}

	assertClosed("switch never set")
	if !moduleShown(h.owner) {
		t.Fatal("owner must keep Live TV in navigation")
	}
	if st, b := h.do(h.owner, "GET", viewerPaths[2], ""); st != http.StatusOK || !strings.HasPrefix(string(b), "TS-PAYLOAD") {
		t.Fatalf("owner playback while switch is off: %d %s", st, b)
	}
	for _, c := range []*http.Cookie{h.member, h.kid} {
		if st, _ := h.do(c, "PATCH", "/api/v1/settings", `{"iptv_for_members":true}`); st != http.StatusForbidden {
			t.Fatalf("a household account must not be able to flip the switch, got %d", st)
		}
	}
	for _, bad := range []string{`{"iptv_for_members":"yes"}`, `{"iptv_member_streams":0}`, `{"iptv_member_streams":1.5}`, `{"iptv_member_streams":"2"}`, `{"iptv_member_streams":500}`} {
		if st, b := h.do(h.owner, "PATCH", "/api/v1/settings", bad); st != http.StatusBadRequest {
			t.Errorf("PATCH settings %s: expected 400, got %d %s", bad, st, b)
		}
	}

	h.setting(`{"iptv_for_members":true}`)
	if !moduleShown(h.member) || !moduleShown(h.kid) {
		t.Fatal("Live TV must appear in household navigation once switched on")
	}
	if got := h.channels(h.member, ""); len(got) != 3 {
		t.Fatalf("member should see 3 channels, got %d", len(got))
	}
	if got := h.channels(h.member, "?q=match"); len(got) != 1 || got[0]["name"] != "Match Day" {
		t.Fatalf("member search: %v", got)
	}
	if got := h.channels(h.member, "?group=News"); len(got) != 1 || got[0]["name"] != "News 24" {
		t.Fatalf("member category filter: %v", got)
	}
	if st, b := h.do(h.member, "GET", "/api/v1/player/iptv/guide?hours=3", ""); st != http.StatusOK || !strings.Contains(string(b), "Match Day") {
		t.Fatalf("member guide: %d %s", st, b)
	}
	if st, b := h.do(h.member, "GET", fmt.Sprintf("/api/v1/player/iptv/stream/%d?remux=0", ids["News 24"]), ""); st != http.StatusOK || string(b) != "TS-PAYLOAD/live/1.ts" {
		t.Fatalf("member playback: %d %s", st, b)
	}

	// Kids stay fail-closed: only channels the owner marked kid-safe, whatever the switch says.
	if got := h.channels(h.kid, ""); len(got) != 1 || got[0]["name"] != "Toon Time" {
		t.Fatalf("kid should see exactly Toon Time: %v", got)
	}
	for _, p := range []string{"stream/%d?remux=0", "logo/%d"} {
		if st, _ := h.do(h.kid, "GET", fmt.Sprintf("/api/v1/player/iptv/"+p, ids["News 24"]), ""); st != http.StatusNotFound {
			t.Errorf("kid GET "+p+" of a channel that is not kid-safe: expected 404, got %d", ids["News 24"], st)
		}
	}

	// Source management and channel edits (favourites included) stay owner-only.
	managed := 0
	for _, route := range h.srv.Routes() {
		method, pattern, _ := strings.Cut(route.Pattern, " ")
		if !strings.HasPrefix(pattern, "/api/v1/iptv/") || route.Access == api.AccessToken {
			continue
		}
		managed++
		path := strings.ReplaceAll(pattern, "{id}", "1")
		for name, c := range map[string]*http.Cookie{"member": h.member, "kid": h.kid} {
			if st, b := h.do(c, method, path, `{"name":"x","is_favorite":true}`); st != http.StatusForbidden {
				t.Errorf("%s %s %s: expected 403, got %d %s", name, method, path, st, b)
			}
		}
	}
	if managed < 11 {
		t.Fatalf("expected the Live TV management routes to be checked, found %d", managed)
	}

	h.setting(`{"iptv_for_members":false}`)
	assertClosed("switched off again")
}

// What the fake provider below must never let a household viewer learn.
var providerCanaries = []string{
	"CANARYUSER1", "CANARYPASS1", "CANARYUSER2", "CANARYPASS2", "CANARYUSER3", "CANARYPASS3",
	"CANARYTOKEN", "CANARYLOGO", "CANARYCOOKIE", "CANARYSERVER", "CANARYVIA", "CANARYFILE", "CANARYHEADER",
	"CANARYREDIRECT", "CANARYBODY", "CANARYTITLE", "CANARYBEACON", "CANARYKEYHOST",
}

var hlsURIAttr = regexp.MustCompile(`URI="([^"]*)"`)

// A member with Live TV switched on browses, opens the guide and plays every channel of a provider whose
// credentials sit in the URLs three ways (userinfo, path segments, query string). Nothing they receive
// (JSON, logos, rewritten playlists, keys, segments, headers, errors, redirects) may name the provider
// or its credentials, and nothing may send their browser to it.
func TestIPTVHouseholdViewerNeverSeesProviderDetails(t *testing.T) {
	h := newIPTVHousehold(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Set-Cookie", "session=CANARYCOOKIE")
		hd.Set("Server", "CANARYSERVER")
		hd.Set("Via", "1.1 CANARYVIA")
		hd.Set("Content-Disposition", `attachment; filename="CANARYFILE.ts"`)
		hd.Set("X-Provider", "CANARYHEADER")
		abs := provider.URL
		authed := "http://CANARYUSER1:CANARYPASS1@" + r.Host
		p := r.URL.Path
		switch {
		case p == "/userinfo/list.m3u":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1 tvg-id=\"one\" tvg-logo=\"%s/logo/CANARYLOGO/one.png?token=CANARYTOKEN\" group-title=\"News\",One\n"+
				"http://CANARYUSER1:CANARYPASS1@%s/userinfo/master.m3u8\n", abs, r.Host)
		case p == "/userinfo/master.m3u8":
			hd.Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n# served by %s for CANARYUSER1\n"+
				"#EXT-X-SESSION-DATA:DATA-ID=\"com.provider.home\",VALUE=\"%s\"\n"+
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"English\",URI=\"audio.m3u8\"\n"+
				"#EXT-X-STREAM-INF:BANDWIDTH=800000,AUDIO=\"aud\"\nvideo.m3u8\n", abs, r.Host)
		case p == "/userinfo/video.m3u8", p == "/userinfo/audio.m3u8":
			hd.Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n"+
				"#EXT-X-KEY:METHOD=AES-128,URI=\"%s/userinfo/key.bin?auth=CANARYTOKEN\"\n"+
				"#EXT-X-KEY:METHOD=AES-128,URI=\"ftp://CANARYKEYHOST/key.bin\"\n"+
				"#EXT-X-MAP:URI=\"init.mp4?username=CANARYUSER1\"\n"+
				"#EXT-X-DATERANGE:ID=\"ad1\",START-DATE=\"2026-01-01T00:00:00Z\",X-AD-URL=\"https://ads.invalid/CANARYBEACON\"\n"+
				"#EXTINF:6.0,CANARYTITLE %s\nseg1.ts\n#EXTINF:6.0,\n%s/userinfo/redirect.ts\n#EXT-X-ENDLIST\n", authed, abs, authed)
		case p == "/userinfo/redirect.ts":
			http.Redirect(w, r, "/userinfo/CANARYREDIRECT/seg2.ts", http.StatusFound)
		case strings.HasPrefix(p, "/userinfo/"):
			if user, pass, ok := r.BasicAuth(); !strings.Contains(p, "CANARYREDIRECT") && (!ok || user != "CANARYUSER1" || pass != "CANARYPASS1") {
				http.Error(w, "CANARYBODY bad login", http.StatusUnauthorized)
				return
			}
			hd.Set("Content-Type", "video/mp2t")
			_, _ = io.WriteString(w, "MEDIA:"+p)
		case p == "/path/list.m3u":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1 tvg-id=\"two\" group-title=\"Sports\",Two\n%s/live/CANARYUSER2/CANARYPASS2/2.ts\n"+
				"#EXTINF:-1 tvg-id=\"gone\" group-title=\"Sports\",Gone\n%s/live/CANARYUSER2/CANARYPASS2/denied.ts\n", abs, abs)
		case p == "/live/CANARYUSER2/CANARYPASS2/2.ts":
			hd.Set("Content-Type", "video/mp2t")
			_, _ = io.WriteString(w, "MEDIA:path-ts")
		case p == "/live/CANARYUSER2/CANARYPASS2/denied.ts":
			http.Error(w, "CANARYBODY account CANARYUSER2 exceeded max connections at "+abs, http.StatusForbidden)
		case p == "/get.php":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1 tvg-id=\"three\" tvg-logo=\"%s/logo/three.png\" group-title=\"Movies\",Three\n"+
				"%s/play.m3u8?username=CANARYUSER3&password=CANARYPASS3\n", abs, abs)
		case p == "/play.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\n/seg/q1.ts?username=CANARYUSER3&password=CANARYPASS3\n#EXT-X-ENDLIST\n")
		case p == "/seg/q1.ts":
			hd.Set("Content-Type", "video/mp2t")
			_, _ = io.WriteString(w, "MEDIA:query-seg")
		case p == "/xmltv.php":
			now := time.Now().UTC()
			fmt.Fprintf(w, `<?xml version="1.0"?><tv generator-info-url="%s"><channel id="one"><display-name>One</display-name></channel>`+
				`<programme start="%s +0000" stop="%s +0000" channel="one"><title>Evening Bulletin</title></programme></tv>`,
				abs, now.Add(-30*time.Minute).Format("20060102150405"), now.Add(30*time.Minute).Format("20060102150405"))
		case strings.HasPrefix(p, "/logo/"):
			hd.Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	providerURL, _ := url.Parse(provider.URL)
	// The provider is addressed as "localhost" so its name differs from the instance under test.
	host := "localhost:" + providerURL.Port()

	for _, src := range []string{
		fmt.Sprintf(`{"name":"Userinfo","url":"http://CANARYUSER1:CANARYPASS1@%s/userinfo/list.m3u"}`, host),
		fmt.Sprintf(`{"name":"Path","url":"http://%s/path/list.m3u"}`, host),
		fmt.Sprintf(`{"name":"Query","url":"http://%s/get.php?username=CANARYUSER3&password=CANARYPASS3&type=m3u_plus"}`, host),
	} {
		st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", src)
		if st != http.StatusCreated || !strings.Contains(string(b), `"sync"`) {
			t.Fatalf("create playlist %s: %d %s", src, st, b)
		}
	}
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/epg", fmt.Sprintf(`{"name":"Guide","url":"http://%s/xmltv.php?username=CANARYUSER3&password=CANARYPASS3"}`, host)); st != http.StatusCreated || !strings.Contains(string(b), `"sync"`) {
		t.Fatalf("create guide: %d %s", st, b)
	}
	h.setting(`{"module_iptv":true,"iptv_for_members":true,"iptv_member_streams":1}`)

	// Everything the member's browser receives is collected here and searched at the end.
	var seen bytes.Buffer
	fetch := func(path string) (int, http.Header, []byte) {
		t.Helper()
		resp := h.get(h.member, path)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(&seen, "\n== GET %s -> %d\n", path, resp.StatusCode)
		_ = resp.Header.Write(&seen)
		seen.Write(body)
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			t.Errorf("GET %s redirected the viewer (%d to %q)", path, resp.StatusCode, resp.Header.Get("Location"))
		}
		for _, hdr := range []string{"Set-Cookie", "Via", "Content-Disposition", "X-Provider", "Location"} {
			if v := resp.Header.Get(hdr); v != "" && strings.Contains(path, "/iptv/") {
				t.Errorf("GET %s passed on the provider's %s header: %q", path, hdr, v)
			}
		}
		return resp.StatusCode, resp.Header, body
	}

	fetch("/api/v1/settings")
	st, _, raw := fetch("/api/v1/player/iptv/channels")
	var chans []map[string]any
	if err := json.Unmarshal(raw, &chans); err != nil || st != http.StatusOK || len(chans) != 4 {
		t.Fatalf("member channels: %d %s", st, raw)
	}
	allowed := map[string]bool{"id": true, "name": true, "number": true, "group_title": true, "logo_url": true, "is_favorite": true, "stream_path": true, "on_now": true, "up_next": true}
	for _, c := range chans {
		for k := range c {
			if !allowed[k] {
				t.Errorf("member channel JSON carries %q, which the player does not need", k)
			}
		}
	}
	fetch("/api/v1/player/iptv/channels?q=one")
	if st, _, body := fetch("/api/v1/player/iptv/guide?hours=6"); st != http.StatusOK || !strings.Contains(string(body), "Evening Bulletin") {
		t.Fatalf("member guide should list the programme: %d %s", st, body)
	}

	// play fetches a stream address and, for playlists, everything they reference, the way a player would.
	var media []string
	var play func(path string, depth int)
	play = func(path string, depth int) {
		t.Helper()
		st, hdr, body := fetch(path)
		if st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "mpegurl") {
			media = append(media, fmt.Sprintf("%d %s", st, body))
			return
		}
		if depth > 3 {
			t.Fatalf("playlist nesting too deep at %s", path)
		}
		var refs []string
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") {
				for _, m := range hlsURIAttr.FindAllStringSubmatch(line, -1) {
					refs = append(refs, m[1])
				}
			} else if line != "" {
				refs = append(refs, line)
			}
		}
		for _, ref := range refs {
			if ref == "" {
				continue
			}
			if !regexp.MustCompile(`^\d+\?seg=[A-Za-z0-9_-]+$`).MatchString(ref) {
				t.Errorf("playlist %s hands the player a reference that is not an opaque proxy token: %q", path, ref)
				continue
			}
			play("/api/v1/player/iptv/stream/"+ref, depth+1)
		}
	}
	logos := 0
	for _, c := range chans {
		if logo, _ := c["logo_url"].(string); logo != "" {
			if !strings.HasPrefix(logo, "/api/v1/player/iptv/logo/") {
				t.Errorf("member logo for %v is not served from this instance: %q", c["name"], logo)
				continue
			}
			if st, hdr, body := fetch(logo); st != http.StatusOK || hdr.Get("Content-Type") != "image/png" || !bytes.Equal(body, png) {
				t.Errorf("logo relay for %v: %d %q", c["name"], st, hdr.Get("Content-Type"))
			}
			logos++
		}
		play(c["stream_path"].(string)+"?remux=0", 0)
	}
	if logos != 2 {
		t.Errorf("expected 2 relayed logos, got %d", logos)
	}
	joined := strings.Join(media, "\n")
	for _, want := range []string{
		"200 MEDIA:/userinfo/seg1.ts", "200 MEDIA:/userinfo/CANARYREDIRECT/seg2.ts", "200 MEDIA:/userinfo/key.bin",
		"200 MEDIA:/userinfo/init.mp4", "200 MEDIA:path-ts", "200 MEDIA:query-seg", "502 ",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("playback session is missing %q; got:\n%s", want, joined)
		}
	}

	// A token only works for the channel it was issued for, and a viewer cannot aim the proxy elsewhere.
	st, _, raw = fetch(chans[0]["stream_path"].(string) + "?remux=0&seg=" + url.QueryEscape(provider.URL+"/seg/q1.ts"))
	if st != http.StatusForbidden {
		t.Errorf("a made-up segment reference must be refused, got %d %s", st, raw)
	}

	// The only provider text allowed in the transcript is what the test itself sent in request paths.
	transcript := seen.String()
	transcript = strings.ReplaceAll(transcript, url.QueryEscape(provider.URL+"/seg/q1.ts"), "")
	transcript = strings.ReplaceAll(transcript, "MEDIA:/userinfo/CANARYREDIRECT/seg2.ts", "")
	for _, canary := range append([]string{"localhost", providerURL.Port(), providerURL.Host}, providerCanaries...) {
		if i := strings.Index(transcript, canary); i >= 0 {
			from, to := max(0, i-200), min(len(transcript), i+120)
			t.Errorf("the member session revealed %q:\n...%s...", canary, transcript[from:to])
		}
	}
}

// Each household viewer uses one of the provider's connections, so the owner caps how many can watch
// at once (one by default). A viewer over the cap gets a plain message; the slot frees when a viewer
// leaves; the owner is never counted.
func TestIPTVHouseholdStreamLimit(t *testing.T) {
	h := newIPTVHousehold(t)
	second := h.addUser("viewer2", "member")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(http.StatusOK)
		for {
			if _, err := io.WriteString(w, "TS"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}))
	defer up.Close()
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": "#EXTM3U\n#EXTINF:-1,Live One\n" + up.URL + "/live/1.ts\n", "filename": "home.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	h.setting(`{"iptv_for_members":true}`)
	path := h.channels(h.member, "")[0]["stream_path"].(string) + "?remux=0"

	// watch opens a stream and returns once the first bytes arrive (or with the refusal).
	watch := func(c *http.Cookie) (*http.Response, string) {
		t.Helper()
		resp := h.get(c, path)
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return resp, string(b)
		}
		buf := make([]byte, 2)
		if _, err := io.ReadFull(resp.Body, buf); err != nil {
			t.Fatalf("stream produced no data: %v", err)
		}
		return resp, ""
	}

	first, _ := watch(h.member)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first viewer: %d", first.StatusCode)
	}
	refused, msg := watch(second)
	if refused.StatusCode != http.StatusTooManyRequests || !strings.Contains(msg, "All Live TV screens are in use right now") || !strings.Contains(msg, `"code":"iptv_screens_in_use"`) {
		t.Fatalf("second viewer over the limit: %d %s", refused.StatusCode, msg)
	}
	// The player's pre-flight check gives the same answers without opening a stream.
	if st, b := h.do(second, "GET", path+"&check=1", ""); st != http.StatusTooManyRequests || !strings.Contains(string(b), "iptv_screens_in_use") {
		t.Fatalf("check while over the limit: %d %s", st, b)
	}
	if st, b := h.do(h.member, "GET", path+"&check=1", ""); st != http.StatusNoContent || len(b) != 0 {
		t.Fatalf("check for the viewer holding the slot: %d %s", st, b)
	}
	again, _ := watch(h.member) // the same viewer on another tab shares their slot
	if again.StatusCode != http.StatusOK {
		t.Fatalf("same viewer, second request: %d", again.StatusCode)
	}
	again.Body.Close()
	owner, _ := watch(h.owner)
	if owner.StatusCode != http.StatusOK {
		t.Fatalf("owner must not be limited: %d", owner.StatusCode)
	}
	owner.Body.Close()

	first.Body.Close() // the viewer leaves
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, _ := watch(second)
		if resp.StatusCode == http.StatusOK {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot was not released after the first viewer left (still %d)", resp.StatusCode)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// With two screens allowed both members watch together.
	h.setting(`{"iptv_member_streams":2}`)
	deadline = time.Now().Add(5 * time.Second)
	var a, b *http.Response
	for {
		a, _ = watch(h.member)
		b, _ = watch(second)
		if a.StatusCode == http.StatusOK && b.StatusCode == http.StatusOK {
			break
		}
		for _, r := range []*http.Response{a, b} {
			if r.StatusCode == http.StatusOK {
				r.Body.Close()
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("two viewers with a limit of two: %d and %d", a.StatusCode, b.StatusCode)
		}
		time.Sleep(25 * time.Millisecond)
	}
	a.Body.Close()
	b.Body.Close()
}
