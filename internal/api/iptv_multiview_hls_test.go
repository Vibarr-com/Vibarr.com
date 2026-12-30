package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A member whose multiview grid fills every household screen must still be able to play the
// segments of each tile: the rewritten playlist links carry no multiview group id.
func TestIPTVMultiviewMemberHLSSegmentsPlayAtFullCapacity(t *testing.T) {
	h, _ := newMultiviewDVRHousehold(t)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".m3u8") {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\nseg1.ts\n"))
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte("TS"))
	}))
	defer up.Close()

	var m3u strings.Builder
	m3u.WriteString("#EXTM3U\n")
	for i := 1; i <= 2; i++ {
		fmt.Fprintf(&m3u, "#EXTINF:-1 tvg-id=\"n.%d\",News %d\n%s/live/%d/index.m3u8\n", i, i, up.URL, i)
	}
	plBody, _ := json.Marshal(map[string]any{"name": "News", "content": m3u.String(), "filename": "news.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(plBody)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	chans := h.channels(h.owner, "")
	if len(chans) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(chans))
	}
	h.setting(`{"iptv_for_members":true,"iptv_member_streams":2}`)

	body := fmt.Sprintf(`{"channel_ids":[%d,%d]}`, int64(chans[0]["id"].(float64)), int64(chans[1]["id"].(float64)))
	st, raw := h.do(h.member, "POST", "/api/v1/player/iptv/multiview/prepare", body)
	if st != http.StatusOK {
		t.Fatalf("member prepare: %d %s", st, raw)
	}
	var layout struct {
		Tiles []struct {
			StreamPath string `json:"stream_path"`
		} `json:"tiles"`
	}
	if err := json.Unmarshal(raw, &layout); err != nil || len(layout.Tiles) != 2 {
		t.Fatalf("prepare response: %v %s", err, raw)
	}

	segs := make([]string, 0, 2)
	for _, tile := range layout.Tiles {
		st, pl := h.do(h.member, "GET", tile.StreamPath, "")
		if st != http.StatusOK {
			t.Fatalf("tile playlist %s: %d %s", tile.StreamPath, st, pl)
		}
		seg := ""
		for _, line := range strings.Split(string(pl), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				seg = line
			}
		}
		if seg == "" {
			t.Fatalf("no segment link in playlist: %s", pl)
		}
		segs = append(segs, "/api/v1/player/iptv/stream/"+seg)
	}
	for pass := 0; pass < 2; pass++ {
		for i, seg := range segs {
			if st, b := h.do(h.member, "GET", seg, ""); st != http.StatusOK {
				t.Fatalf("pass %d tile %d segment: got %d %s, want 200", pass, i, st, b)
			}
		}
	}
}
