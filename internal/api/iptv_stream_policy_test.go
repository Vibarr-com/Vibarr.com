package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// A continuous Live TV stream must end for household viewers once Lockdown Mode is switched on,
// the same as a new stream would be refused. The owner keeps watching.
func TestIPTVRunningStreamStopsOnLockdown(t *testing.T) {
	defer api.SetIPTVStreamRecheckForTest(100 * time.Millisecond)()
	h := newIPTVHousehold(t)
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
	m3u := "#EXTM3U\n#EXTINF:-1,One\n" + up.URL + "/live/1.ts\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": m3u, "filename": "home.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	h.setting(`{"iptv_for_members":true,"iptv_member_streams":3}`)
	list := h.channels(h.member, "")
	if len(list) != 1 {
		t.Fatalf("channels: %d", len(list))
	}
	path := list[0]["stream_path"].(string) + "?remux=0"

	open := func(c *http.Cookie) (*http.Response, chan struct{}) {
		t.Helper()
		resp := h.get(c, path)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("open stream: %d", resp.StatusCode)
		}
		if _, err := io.ReadFull(resp.Body, make([]byte, 2)); err != nil {
			resp.Body.Close()
			t.Fatalf("stream produced no data: %v", err)
		}
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, resp.Body)
			close(done)
		}()
		return resp, done
	}

	ownerStream, ownerEnded := open(h.owner)
	defer ownerStream.Body.Close()
	memberStream, memberEnded := open(h.member)
	defer memberStream.Body.Close()

	if st, b := h.do(h.owner, "POST", "/api/v1/security/lockdown", `{"enabled":true,"reason":"Maintenance"}`); st != http.StatusOK {
		t.Fatalf("enable lockdown: %d %s", st, b)
	}
	if resp := h.get(h.member, path); resp.StatusCode != http.StatusLocked {
		resp.Body.Close()
		t.Fatalf("new member stream during lockdown: got %d, want 423", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	select {
	case <-memberEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("a member's stream kept running after Lockdown Mode was switched on")
	}
	select {
	case <-ownerEnded:
		t.Fatal("the owner's stream was stopped by Lockdown Mode")
	case <-time.After(500 * time.Millisecond):
	}
}
