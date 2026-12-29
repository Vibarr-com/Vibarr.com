package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A household viewer over the Live TV screen limit is refused a failover channel before the
// provider is contacted for it.
func TestIPTVLogicalStreamOverLimitDoesNotContactProvider(t *testing.T) {
	h := newIPTVHousehold(t)
	second := h.addUser("viewer2", "member")
	var newsHits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/news/") {
			newsHits.Add(1)
		}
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
	content := "#EXTM3U\n#EXTINF:-1,Live One\n" + up.URL + "/live/1.ts\n" +
		"#EXTINF:-1,News A\n" + up.URL + "/news/a.ts\n" +
		"#EXTINF:-1,News B\n" + up.URL + "/news/b.ts\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": content, "filename": "home.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	h.setting(`{"iptv_for_members":true}`)

	var livePath string
	var newsIDs []int64
	for _, ch := range h.channels(h.owner, "") {
		name, _ := ch["name"].(string)
		id, _ := ch["id"].(float64)
		switch {
		case name == "Live One":
			livePath = "/api/v1/player/iptv/stream/" + fmt.Sprint(int64(id)) + "?remux=0"
		case strings.HasPrefix(name, "News"):
			newsIDs = append(newsIDs, int64(id))
		}
	}
	if livePath == "" || len(newsIDs) != 2 {
		t.Fatalf("channels not found: live=%q news=%v", livePath, newsIDs)
	}
	lcBody, _ := json.Marshal(map[string]any{"name": "News", "source_ids": newsIDs})
	st, raw := h.do(h.owner, "POST", "/api/v1/iptv/logical", string(lcBody))
	if st != http.StatusCreated {
		t.Fatalf("create logical: %d %s", st, raw)
	}
	var lc struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &lc)
	logicalPath := fmt.Sprintf("/api/v1/player/iptv/logical/%d/stream?remux=0", lc.ID)

	// The first member takes the household's only screen.
	first := h.get(h.member, livePath)
	defer first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first viewer: %d", first.StatusCode)
	}
	if _, err := io.ReadFull(first.Body, make([]byte, 2)); err != nil {
		t.Fatalf("first viewer got no data: %v", err)
	}

	st, raw = h.do(second, "GET", logicalPath, "")
	if st != http.StatusTooManyRequests || !strings.Contains(string(raw), "iptv_screens_in_use") {
		t.Fatalf("second viewer over the limit: %d %s", st, raw)
	}
	if n := newsHits.Load(); n != 0 {
		t.Fatalf("the provider was contacted %d time(s) for a viewer who was then refused", n)
	}
}
