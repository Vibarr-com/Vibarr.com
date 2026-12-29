package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// A continuous Live TV stream must end soon after the viewer loses the right to watch it, not
// only when the viewer closes it. A viewer who keeps that right keeps watching.
func TestIPTVRunningStreamStopsWhenAccessIsWithdrawn(t *testing.T) {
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

	open := func(c *http.Cookie) *http.Response {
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
		return resp
	}
	ended := func(resp *http.Response) chan struct{} {
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, resp.Body)
			close(done)
		}()
		return done
	}

	ownerStream := open(h.owner)
	defer ownerStream.Body.Close()
	ownerEnded := ended(ownerStream)

	signedOut := open(h.member)
	defer signedOut.Body.Close()
	signedOutEnded := ended(signedOut)
	if st, b := h.do(h.member, "POST", "/api/v1/auth/logout", ""); st >= 300 {
		t.Fatalf("sign out: %d %s", st, b)
	}
	select {
	case <-signedOutEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream kept running after its viewer signed out")
	}

	channel := fmt.Sprintf("/api/v1/iptv/channels/%d", int64(list[0]["id"].(float64)))
	if st, b := h.do(h.owner, "PATCH", channel, `{"kid_safe":true}`); st != http.StatusOK {
		t.Fatalf("mark kid-safe: %d %s", st, b)
	}
	kidStream := open(h.kid)
	defer kidStream.Body.Close()
	kidEnded := ended(kidStream)
	if st, b := h.do(h.owner, "PATCH", channel, `{"kid_safe":false}`); st != http.StatusOK {
		t.Fatalf("unmark kid-safe: %d %s", st, b)
	}
	select {
	case <-kidEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("a kid's stream kept running after the channel stopped being kid-safe")
	}

	second := h.addUser("viewer2", "member")
	switchedOff := open(second)
	defer switchedOff.Body.Close()
	switchedOffEnded := ended(switchedOff)
	h.setting(`{"iptv_for_members":false}`)
	select {
	case <-switchedOffEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream kept running after Live TV was switched off for the household")
	}

	select {
	case <-ownerEnded:
		t.Fatal("the owner's stream was stopped although nothing changed for the owner")
	case <-time.After(500 * time.Millisecond):
	}
}
