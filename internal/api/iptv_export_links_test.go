package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

type exportLink struct {
	RawToken    string `json:"raw_token"`
	PlaylistURL string `json:"playlist_url"`
	GuideURL    string `json:"guide_url"`
}

func (h *iptvHousehold) exportLink(prefix string) exportLink {
	h.t.Helper()
	var link exportLink
	st, b := h.do(h.owner, "POST", prefix+"/api/v1/iptv/export/tokens", `{"name":"TV"}`)
	if st != http.StatusCreated || json.Unmarshal(b, &link) != nil || link.RawToken == "" {
		h.t.Fatalf("create export link: %d %s", st, b)
	}
	return link
}

// endlessChannel saves a one-channel playlist whose stream runs until the viewer leaves.
func (h *iptvHousehold) endlessChannel() {
	h.t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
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
	h.t.Cleanup(up.Close)
	body, _ := json.Marshal(map[string]any{"name": "Home", "filename": "home.m3u", "content": "#EXTM3U\n#EXTINF:-1 tvg-id=\"one\",One\n" + up.URL + "/live/1.ts\n"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		h.t.Fatalf("create playlist: %d %s", st, b)
	}
}

func streamLines(m3u string) (out []string) {
	for _, l := range strings.Split(m3u, "\n") {
		if strings.HasPrefix(l, "http") {
			out = append(out, l)
		}
	}
	return out
}

func TestExportLinksKeepTheBaseURL(t *testing.T) {
	h := newIPTVHousehold(t)
	h.endlessChannel()
	if st, b := h.do(h.owner, "PATCH", "/api/v1/system/hosting", `{"base_url":"/vibarr"}`); st != http.StatusOK {
		t.Fatalf("set base URL: %d %s", st, b)
	}
	link := h.exportLink("/vibarr")
	want := h.base + "/vibarr/api/v1/iptv/export/"
	if !strings.HasPrefix(link.PlaylistURL, want) || !strings.HasPrefix(link.GuideURL, want) {
		t.Errorf("links = %q and %q, want both under %s", link.PlaylistURL, link.GuideURL, want)
	}
	st, b := h.do(nil, "GET", "/vibarr/api/v1/iptv/export/playlist.m3u?token="+link.RawToken, "")
	lines := streamLines(string(b))
	if st != http.StatusOK || len(lines) != 1 || !strings.HasPrefix(lines[0], want+"stream/") {
		t.Errorf("exported playlist = %d %s, want one channel under %sstream/", st, b, want)
	}
}

func TestLockdownStopsExportLinks(t *testing.T) {
	defer api.SetIPTVStreamRecheckForTest(100 * time.Millisecond)()
	h := newIPTVHousehold(t)
	h.endlessChannel()
	link := h.exportLink("")
	channelID := int64(h.channels(h.owner, "")[0]["id"].(float64))
	var logical struct {
		ID int64 `json:"id"`
	}
	st, b := h.do(h.owner, "POST", "/api/v1/iptv/logical", fmt.Sprintf(`{"name":"One","source_ids":[%d]}`, channelID))
	if st != http.StatusCreated || json.Unmarshal(b, &logical) != nil {
		t.Fatalf("create failover channel: %d %s", st, b)
	}
	h.setting(`{"iptv_member_streams":3}`)
	export := "/api/v1/iptv/export/"
	token := "?remux=0&token=" + link.RawToken
	running := []string{
		fmt.Sprintf("%sstream/logical/%d%s", export, logical.ID, token),
		fmt.Sprintf("%sstream/channel/%d%s", export, channelID, token),
	}
	paths := append([]string{export + "playlist.m3u" + token, export + "guide.xml" + token}, running...)
	var ended []chan struct{}
	for _, p := range running {
		resp := h.get(nil, p)
		defer resp.Body.Close()
		if _, err := io.ReadFull(resp.Body, make([]byte, 2)); resp.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("open %s: %d %v", p, resp.StatusCode, err)
		}
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, resp.Body)
			close(done)
		}()
		ended = append(ended, done)
	}

	lock := func(body string) {
		t.Helper()
		if st, b := h.do(h.owner, "POST", "/api/v1/security/lockdown", body); st != http.StatusOK {
			t.Fatalf("lockdown: %d %s", st, b)
		}
	}
	lock(`{"enabled":true}`)
	for i, done := range ended {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s kept running in lockdown", running[i])
		}
	}
	for _, p := range paths {
		resp := h.get(nil, p)
		resp.Body.Close()
		if resp.StatusCode != http.StatusLocked {
			t.Errorf("GET %s in lockdown = %d, want 423", p, resp.StatusCode)
		}
	}
	lock(`{"enabled":false}`)
	if st, b := h.do(nil, "GET", paths[0], ""); st != http.StatusOK {
		t.Errorf("playlist after lockdown = %d %s, want 200", st, b)
	}
}
