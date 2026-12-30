package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A household viewer who changes channel while the old stream is still open gets the new channel;
// the old stream is stopped so the provider never sees more connections than the owner allows,
// and another viewer is still refused.
func TestIPTVHouseholdChannelSwitchTakesOverOwnScreen(t *testing.T) {
	h := newIPTVHousehold(t)
	second := h.addUser("viewer2", "member")
	var open atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Add(-1)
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
	m3u := "#EXTM3U\n#EXTINF:-1,One\n" + up.URL + "/live/1.ts\n#EXTINF:-1,Two\n" + up.URL + "/live/2.ts\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": m3u, "filename": "home.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	h.setting(`{"iptv_for_members":true,"iptv_member_streams":1}`)
	list := h.channels(h.member, "")
	if len(list) != 2 {
		t.Fatalf("channels: %d", len(list))
	}
	one := list[0]["stream_path"].(string) + "?remux=0"
	two := list[1]["stream_path"].(string) + "?remux=0"

	first := h.get(h.member, one)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first channel: %d", first.StatusCode)
	}
	defer first.Body.Close()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(first.Body, buf); err != nil {
		t.Fatalf("first channel produced no data: %v", err)
	}

	// The browser has not let go of channel one yet when channel two is asked for.
	next := h.get(h.member, two)
	if next.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(next.Body)
		next.Body.Close()
		t.Fatalf("switching channel with the old stream still open: %d %s", next.StatusCode, b)
	}
	defer next.Body.Close()
	if _, err := io.ReadFull(next.Body, buf); err != nil {
		t.Fatalf("second channel produced no data: %v", err)
	}

	// The old stream ends on the server and upstream.
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, first.Body)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the replaced stream kept running")
	}
	deadline := time.Now().Add(5 * time.Second)
	for open.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("upstream connections after the switch: %d, want 1", open.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Another household viewer still cannot take the only screen.
	resp := h.get(second, one)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b), "iptv_screens_in_use") {
		t.Fatalf("other viewer over the limit: %d %s", resp.StatusCode, b)
	}
}
