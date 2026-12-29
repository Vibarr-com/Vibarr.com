package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

func newMultiviewDVRHousehold(t *testing.T) (*iptvHousehold, string) {
	t.Helper()
	h := newIPTVHousehold(t)
	h.srv.RegisterIPTVMultiviewDVRRoutes()
	// Calling RegisterIPTVMultiviewDVRRoutes twice must be a safe no-op.
	h.srv.RegisterIPTVMultiviewDVRRoutes()
	t.Cleanup(h.srv.ShutdownIPTVDVR)

	mediaDir := t.TempDir()
	mediaSetting, _ := json.Marshal(map[string]any{"media_dir": mediaDir})
	h.setting(string(mediaSetting))
	return h, mediaDir
}

func installTestFFmpeg(t *testing.T, h *iptvHousehold) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock ffmpeg used on unix test hosts")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "mock-ffmpeg")
	script := "#!/bin/sh\nexec cat\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock ffmpeg: %v", err)
	}
	h.srv.IPTV().FFmpegPath = func() string { return bin }
	return bin
}

func TestIPTVMultiviewPrepareRolesPolicyAndScreenCapacity(t *testing.T) {
	h, _ := newMultiviewDVRHousehold(t)
	member2 := h.addUser("viewer2", "member")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte("TS"))
	}))
	defer up.Close()

	var m3u strings.Builder
	m3u.WriteString("#EXTM3U\n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&m3u, `#EXTINF:-1 tvg-id="sp.%d" tvg-logo="http://CANARY_LOGO_HOST/secret%d.png" group-title="Sports",Match %d`+"\n", i, i, i)
		fmt.Fprintf(&m3u, "%s/live/CANARY_PASS/%d.ts\n", up.URL, i)
	}
	plBody, _ := json.Marshal(map[string]any{"name": "Sports", "content": m3u.String(), "filename": "sports.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(plBody)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}

	chans := h.channels(h.owner, "")
	if len(chans) != 5 {
		t.Fatalf("expected 5 channels, got %d", len(chans))
	}
	idAt := func(idx int) int64 { return int64(chans[idx]["id"].(float64)) }

	// Mark channels 0 and 1 kid-safe.
	for _, idx := range []int{0, 1} {
		if st, b := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", idAt(idx)), `{"kid_safe":true}`); st != http.StatusOK {
			t.Fatalf("mark kid_safe: %d %s", st, b)
		}
	}

	twoKidsBody := fmt.Sprintf(`{"channel_ids":[%d,%d]}`, idAt(0), idAt(1))
	mixedBody := fmt.Sprintf(`{"channel_ids":[%d,%d]}`, idAt(0), idAt(2))
	fourBody := fmt.Sprintf(`{"channel_ids":[%d,%d,%d,%d]}`, idAt(0), idAt(1), idAt(2), idAt(3))
	fiveBody := fmt.Sprintf(`{"channel_ids":[%d,%d,%d,%d,%d]}`, idAt(0), idAt(1), idAt(2), idAt(3), idAt(4))

	// 1. Anonymous caller gets 401.
	if st, _ := h.do(nil, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusUnauthorized {
		t.Fatalf("anonymous prepare: got %d, want 401", st)
	}

	// 2. While iptv_for_members is false, member and kid get 403.
	for role, c := range map[string]*http.Cookie{"member": h.member, "kid": h.kid} {
		if st, b := h.do(c, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusForbidden {
			t.Fatalf("%s prepare while household IPTV off: got %d %s, want 403", role, st, b)
		}
	}

	// 3. Owner succeeds up to 4 tiles, but 0 tiles, duplicate tiles, and 5 tiles fail with 400.
	if st, b := h.do(h.owner, "POST", "/api/v1/player/iptv/multiview/prepare", fourBody); st != http.StatusOK {
		t.Fatalf("owner 4-up prepare: %d %s", st, b)
	}
	for _, bad := range []string{`{"channel_ids":[]}`, fmt.Sprintf(`{"channel_ids":[%d,%d]}`, idAt(0), idAt(0)), fiveBody} {
		if st, b := h.do(h.owner, "POST", "/api/v1/player/iptv/multiview/prepare", bad); st != http.StatusBadRequest {
			t.Fatalf("owner invalid prepare %s: got %d %s, want 400", bad, st, b)
		}
	}

	// 4. Enable household Live TV with default 1 screen: member 2-up is refused with 429 iptv_screens_in_use.
	h.setting(`{"iptv_for_members":true,"iptv_member_streams":1}`)
	if st, b := h.do(h.member, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusTooManyRequests || !strings.Contains(string(b), "iptv_screens_in_use") {
		t.Fatalf("member 2-up with 1 screen cap: got %d %s, want 429 iptv_screens_in_use", st, b)
	}

	// 5. Raise household cap to 2 screens: member1 gets 2-up, member2 is refused while member1 holds all 2 screens.
	h.setting(`{"iptv_member_streams":2}`)
	st, raw := h.do(h.member, "POST", "/api/v1/player/iptv/multiview/prepare", mixedBody)
	if st != http.StatusOK {
		t.Fatalf("member 2-up with 2 screen cap: %d %s", st, raw)
	}
	if strings.Contains(string(raw), "CANARY_LOGO_HOST") || strings.Contains(string(raw), "CANARY_PASS") {
		t.Fatalf("member multiview response leaked provider details: %s", raw)
	}
	if st2, b2 := h.do(member2, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st2 != http.StatusTooManyRequests {
		t.Fatalf("second member 2-up over household capacity: got %d %s, want 429", st2, b2)
	}

	// 6. Kid allowlist & lockdown policy enforcement.
	h.setting(`{"iptv_member_streams":4}`)
	if st, _ := h.do(h.kid, "POST", "/api/v1/player/iptv/multiview/prepare", mixedBody); st != http.StatusNotFound {
		t.Fatalf("kid prepare with non-kid-safe channel: got %d, want 404", st)
	}
	if st, b := h.do(h.kid, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusOK {
		t.Fatalf("kid prepare with 2 kid-safe channels: got %d %s, want 200", st, b)
	}

	// Enable lockdown: non-owner blocked with 423, owner still allowed.
	if st, b := h.do(h.owner, "POST", "/api/v1/security/lockdown", `{"enabled":true,"reason":"Night maintenance"}`); st != http.StatusOK {
		t.Fatalf("enable lockdown: %d %s", st, b)
	}
	if st, _ := h.do(h.member, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusLocked {
		t.Fatalf("member prepare during lockdown: got %d, want 423", st)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/player/iptv/multiview/prepare", twoKidsBody); st != http.StatusOK {
		t.Fatalf("owner prepare during lockdown: got %d, want 200", st)
	}
}

func TestIPTVDVREndpointsRolesPathPrivacyAndLiveRevocation(t *testing.T) {
	h, mediaDir := newMultiviewDVRHousehold(t)
	installTestFFmpeg(t, h)
	member2 := h.addUser("viewer2", "member")

	defer api.SetIPTVDVRIntervalsForTest(h.srv, 40*time.Millisecond, 40*time.Millisecond)()

	var freeBytes atomic.Uint64
	freeBytes.Store(20 << 30)
	defer api.SetIPTVDVRFreeBytesForTest(h.srv, func(string) (uint64, error) {
		return freeBytes.Load(), nil
	})()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(http.StatusOK)
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		copy(pkt[4:], []byte("DVR-PAYLOAD"))
		for {
			if _, err := w.Write(pkt); err != nil {
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(15 * time.Millisecond):
			}
		}
	}))
	defer up.Close()

	m3u := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"kids.1\",Toon Network\n" + up.URL + "/live/kids.ts\n" +
		"#EXTINF:-1 tvg-id=\"sport.1\",Sports Prime\n" + up.URL + "/live/sports.ts\n"
	plBody, _ := json.Marshal(map[string]any{"name": "Main", "content": m3u, "filename": "main.m3u"})
	if st, b := h.do(h.owner, "POST", "/api/v1/iptv/playlists", string(plBody)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}
	chans := h.channels(h.owner, "")
	var kidChanID, adultChanID int64
	for _, c := range chans {
		id := int64(c["id"].(float64))
		if c["name"] == "Toon Network" {
			kidChanID = id
		} else {
			adultChanID = id
		}
	}
	if st, b := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", kidChanID), `{"kid_safe":true}`); st != http.StatusOK {
		t.Fatalf("mark kid_safe: %d %s", st, b)
	}

	// 1. Anonymous rejected across all DVR routes.
	if st, _ := h.do(nil, "GET", "/api/v1/player/iptv/dvr", ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous GET dvr: got %d, want 401", st)
	}
	if st, _ := h.do(nil, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d}`, kidChanID)); st != http.StatusUnauthorized {
		t.Fatalf("anonymous POST dvr/start: got %d, want 401", st)
	}
	if st, _ := h.do(nil, "POST", "/api/v1/player/iptv/dvr/rec-none/stop", `{}`); st != http.StatusUnauthorized {
		t.Fatalf("anonymous POST dvr/stop: got %d, want 401", st)
	}

	// 2. Household accounts rejected while iptv_for_members is false.
	for _, c := range []*http.Cookie{h.member, h.kid} {
		if st, _ := h.do(c, "GET", "/api/v1/player/iptv/dvr", ""); st != http.StatusForbidden {
			t.Fatalf("GET dvr with household IPTV off: got %d, want 403", st)
		}
		if st, _ := h.do(c, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d}`, kidChanID)); st != http.StatusForbidden {
			t.Fatalf("POST dvr/start with household IPTV off: got %d, want 403", st)
		}
	}

	h.setting(`{"iptv_for_members":true,"iptv_member_streams":2}`)

	// 3. Low disk refuses recording start with 507 Insufficient Storage and names the setting behind it.
	for _, space := range []uint64{1 << 30, 10<<30 + 512<<20} {
		freeBytes.Store(space)
		st, b := h.do(h.member, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d}`, adultChanID))
		if st != http.StatusInsufficientStorage || !strings.Contains(string(b), "insufficient_disk_space") {
			t.Fatalf("start with %d MiB free: got %d %s, want 507", space>>20, st, b)
		}
		if strings.Contains(string(b), "2 GiB") || !strings.Contains(string(b), "Low-Disk Safety Brake") {
			t.Fatalf("low disk message must name the setting, not a fixed size: %s", b)
		}
	}
	freeBytes.Store(20 << 30)

	// 4. Kid cannot record adult channel (404), can record kid-safe channel (201).
	if st, _ := h.do(h.kid, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d}`, adultChanID)); st != http.StatusNotFound {
		t.Fatalf("kid start adult channel: got %d, want 404", st)
	}
	st, kidStartRaw := h.do(h.kid, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d,"duration_min":15}`, kidChanID))
	if st != http.StatusCreated {
		t.Fatalf("kid start kid-safe channel: %d %s", st, kidStartRaw)
	}
	if strings.Contains(string(kidStartRaw), mediaDir) || strings.Contains(string(kidStartRaw), "file_path") {
		t.Fatalf("kid start response leaked host path: %s", kidStartRaw)
	}
	var kidRec map[string]any
	_ = json.Unmarshal(kidStartRaw, &kidRec)
	kidRecID := kidRec["id"].(string)

	// 5. Member1 starts a recording on the adult channel (201).
	st, memStartRaw := h.do(h.member, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d,"duration_min":30}`, adultChanID))
	if st != http.StatusCreated {
		t.Fatalf("member start recording: %d %s", st, memStartRaw)
	}
	if strings.Contains(string(memStartRaw), mediaDir) || strings.Contains(string(memStartRaw), "file_path") {
		t.Fatalf("member start response leaked host path: %s", memStartRaw)
	}
	var memRec map[string]any
	_ = json.Unmarshal(memStartRaw, &memRec)
	memRecID := memRec["id"].(string)

	// 6. Household concurrency cap of 2 active recordings enforced even for owner.
	if st, b := h.do(h.owner, "POST", "/api/v1/player/iptv/dvr/start", fmt.Sprintf(`{"channel_id":%d}`, adultChanID)); st != http.StatusTooManyRequests || !strings.Contains(string(b), "dvr_limit_reached") {
		t.Fatalf("3rd concurrent recording: got %d %s, want 429 dvr_limit_reached", st, b)
	}

	// 7. Visibility & host-path privacy on GET /api/v1/player/iptv/dvr.
	_, kidListRaw := h.do(h.kid, "GET", "/api/v1/player/iptv/dvr", "")
	var kidList []map[string]any
	_ = json.Unmarshal(kidListRaw, &kidList)
	if len(kidList) != 1 || kidList[0]["id"] != kidRecID {
		t.Fatalf("kid must see only their own KidSafe recording, got %s", kidListRaw)
	}
	if strings.Contains(string(kidListRaw), mediaDir) {
		t.Fatalf("kid list leaked host path: %s", kidListRaw)
	}

	_, memListRaw := h.do(h.member, "GET", "/api/v1/player/iptv/dvr", "")
	if strings.Contains(string(memListRaw), mediaDir) || strings.Contains(string(memListRaw), "file_path") {
		t.Fatalf("member list leaked host path: %s", memListRaw)
	}

	var memList []map[string]any
	_ = json.Unmarshal(memListRaw, &memList)
	if len(memList) != 1 || memList[0]["id"] != memRecID {
		t.Errorf("member must see only their own recording, got %s", memListRaw)
	}
	if _, b := h.do(member2, "GET", "/api/v1/player/iptv/dvr", ""); strings.TrimSpace(string(b)) != "[]" {
		t.Errorf("a member without recordings must get an empty list, got %s", b)
	}

	_, ownListRaw := h.do(h.owner, "GET", "/api/v1/player/iptv/dvr", "")
	if !strings.Contains(string(ownListRaw), "file_path") {
		t.Fatalf("owner list should include file_path: %s", ownListRaw)
	}
	if !strings.Contains(string(ownListRaw), kidRecID) || !strings.Contains(string(ownListRaw), memRecID) {
		t.Fatalf("owner list should hold every recording: %s", ownListRaw)
	}

	// 8. Stop permissions: member2 and kid cannot stop member1's recording; member1 can stop their own.
	if st, _ := h.do(member2, "POST", "/api/v1/player/iptv/dvr/"+memRecID+"/stop", `{}`); st != http.StatusForbidden {
		t.Fatalf("member2 stopping member1 recording: got %d, want 403", st)
	}
	if st, _ := h.do(h.kid, "POST", "/api/v1/player/iptv/dvr/"+memRecID+"/stop", `{}`); st != http.StatusNotFound {
		t.Fatalf("kid stopping adult recording: got %d, want 404", st)
	}

	// Wait until member1's recording has written bytes, then stop it cleanly.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, b := h.do(h.owner, "GET", "/api/v1/player/iptv/dvr", "")
		var list []map[string]any
		_ = json.Unmarshal(b, &list)
		ready := false
		for _, item := range list {
			if item["id"] == memRecID && item["bytes_written"].(float64) > 0 {
				ready = true
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for DVR bytes on %s", memRecID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, b := h.do(h.member, "POST", "/api/v1/player/iptv/dvr/"+memRecID+"/stop", `{}`); st != http.StatusOK || !strings.Contains(string(b), `"status":"stopped"`) {
		t.Fatalf("member stopping own recording: %d %s", st, b)
	}

	// 9. Unmarking kid_safe revokes the kid's running recording on the next re-check tick!
	if st, b := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", kidChanID), `{"kid_safe":false}`); st != http.StatusOK {
		t.Fatalf("unmark kid_safe: %d %s", st, b)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, b := h.do(h.owner, "GET", "/api/v1/player/iptv/dvr", "")
		var list []map[string]any
		_ = json.Unmarshal(b, &list)
		revoked := false
		for _, item := range list {
			if item["id"] == kidRecID && item["status"] == "stopped" && item["stop_reason"] == "access_revoked" {
				revoked = true
			}
		}
		if revoked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("kid recording did not auto-stop after kid_safe was revoked: %s", b)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
