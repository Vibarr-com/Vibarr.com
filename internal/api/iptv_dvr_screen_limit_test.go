package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// A household recording holds a provider connection, so it must count as one of the allowed screens.
func TestIPTVDVRMemberRecordingUsesAHouseholdScreen(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		_, _ = w.Write(pkt)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)

	h, _ := newMultiviewDVRHousehold(t)
	installTestFFmpeg(t, h)
	member2 := h.addUser("viewer2", "member")
	defer api.SetIPTVDVRFreeBytesForTest(h.srv, func(string) (uint64, error) { return 20 << 30, nil })()

	m3u := "#EXTM3U\n#EXTINF:-1 tvg-id=\"n.1\",News 1\n" + up.URL + "/live/1.ts\n#EXTINF:-1 tvg-id=\"n.2\",News 2\n" + up.URL + "/live/2.ts\n"
	plBody, _ := json.Marshal(map[string]any{"name": "News", "content": m3u, "filename": "news.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(plBody)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	chans := h.channels(h.owner, "")
	if len(chans) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(chans))
	}
	first, second := int64(chans[0]["id"].(float64)), int64(chans[1]["id"].(float64))
	h.setting(`{"iptv_for_members":true,"iptv_member_streams":1}`)

	start := func(c *http.Cookie, channel int64) (int, string, string) {
		st, b := h.do(c, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d,"duration_min":5}`, channel))
		var rec struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(b, &rec)
		return st, rec.ID, string(b)
	}
	check := func(c *http.Cookie, channel int64) int {
		st, _ := h.do(c, "GET", fmt.Sprintf("/api/v1/player/iptv/stream/%d?check=1", channel), "")
		return st
	}
	stop := func(c *http.Cookie, id string) {
		t.Helper()
		if st, b := h.do(c, "POST", "/api/v1/player/iptv/dvr/"+id+"/stop", `{}`); st != http.StatusOK {
			t.Fatalf("stop recording: %d %s", st, b)
		}
	}
	waitFree := func(c *http.Cookie) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for check(c, second) != http.StatusNoContent {
			if time.Now().After(deadline) {
				t.Fatal("the screen was not given back after the recording ended")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// A start that fails gives the screen back.
	if st, _, b := start(h.member, 999999); st != http.StatusNotFound {
		t.Fatalf("record an unknown channel: got %d %s, want 404", st, b)
	}

	st, recID, body := start(h.member, first)
	if st != http.StatusCreated {
		t.Fatalf("member recording: %d %s", st, body)
	}
	if st, _, b := start(member2, second); st != http.StatusTooManyRequests || !strings.Contains(b, "iptv_screens_in_use") {
		t.Fatalf("second member recording with the only screen taken: got %d %s, want 429 iptv_screens_in_use", st, b)
	}
	for name, c := range map[string]*http.Cookie{"recording member": h.member, "other member": member2} {
		if st := check(c, second); st != http.StatusTooManyRequests {
			t.Fatalf("%s starting a channel while the only screen records: got %d, want 429", name, st)
		}
	}
	// The owner is not held to the household screens.
	st, ownerRec, body := start(h.owner, second)
	if st != http.StatusCreated {
		t.Fatalf("owner recording: %d %s", st, body)
	}
	stop(h.owner, ownerRec)
	stop(h.member, recID)
	waitFree(member2)

	// With screens to spare, one member still cannot take both of the server's recordings.
	h.setting(`{"iptv_member_streams":4}`)
	st, recID, body = start(h.member, first)
	if st != http.StatusCreated {
		t.Fatalf("member recording again: %d %s", st, body)
	}
	if st, _, b := start(h.member, second); st != http.StatusTooManyRequests || !strings.Contains(b, "dvr_limit_reached") {
		t.Fatalf("same member's second recording: got %d %s, want 429 dvr_limit_reached", st, b)
	}
	st, otherRec, body := start(member2, second)
	if st != http.StatusCreated {
		t.Fatalf("other member recording with a free screen: %d %s", st, body)
	}
	stop(member2, otherRec)
	stop(h.member, recID)
}
