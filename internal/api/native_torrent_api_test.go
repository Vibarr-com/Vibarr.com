package api_test

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/torrent"
)

func newNativeTorrentHousehold(t *testing.T) *accountHousehold {
	t.Helper()
	srv, ts := newTestServer(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Downloads().ShutdownBuiltInTorrent(ctx)
	})
	h := newAccountHouseholdOn(t, ts)
	staging := t.TempDir()
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", fmt.Sprintf(`{"staging_dir":%q,"download_mode":"both"}`, staging)); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, body)
	}
	return h
}

func TestNativeTorrentRoutesAreOwnerOnly(t *testing.T) {
	h := newNativeTorrentHousehold(t)
	hash := strings.Repeat("ab", 20)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/v1/downloads/torrent/settings", ""},
		{"PUT", "/api/v1/downloads/torrent/settings", `{"enabled":false}`},
		{"POST", "/api/v1/downloads/torrent/add", `{"magnet":"magnet:?xt=urn:btih:` + hash + `"}`},
		{"POST", "/api/v1/downloads/torrent/" + hash + "/pause", ""},
		{"POST", "/api/v1/downloads/torrent/" + hash + "/resume", ""},
		{"POST", "/api/v1/downloads/torrent/" + hash + "/recheck", ""},
		{"DELETE", "/api/v1/downloads/torrent/" + hash + "?delete_files=1", ""},
	}
	for _, rt := range routes {
		if st, _ := h.do(nil, rt.method, rt.path, rt.body); st != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s: %d", rt.method, rt.path, st)
		}
		if st, _ := h.do(h.member, rt.method, rt.path, rt.body); st != http.StatusForbidden {
			t.Errorf("member %s %s: %d", rt.method, rt.path, st)
		}
		if st, _ := h.do(h.kid, rt.method, rt.path, rt.body); st != http.StatusForbidden {
			t.Errorf("kid %s %s: %d", rt.method, rt.path, st)
		}
	}
	if st, _ := h.do(h.owner, "GET", "/api/v1/downloads/torrent/settings", ""); st != http.StatusOK {
		t.Fatalf("owner settings read: %d", st)
	}
}

func TestKillSwitchMakesBuiltInTorrentsNeedTheVPN(t *testing.T) {
	h := newNativeTorrentHousehold(t)
	put := func(method, path, body string) {
		t.Helper()
		if st, got := h.do(h.owner, method, path, body); st != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, st, got)
		}
	}
	check := func(when string, wantVPN bool) {
		t.Helper()
		var view struct {
			Config torrent.EngineConfig `json:"config"`
			Stats  torrent.EngineStats  `json:"stats"`
			VPN    struct {
				Required bool `json:"required"`
				Forced   bool `json:"forced"`
				OK       bool `json:"ok"`
			} `json:"vpn"`
		}
		st, body := h.do(h.owner, "GET", "/api/v1/downloads/torrent/settings", "")
		if err := json.Unmarshal([]byte(body), &view); st != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %v %s", when, st, err, body)
		}
		if view.Config.RequireVPN {
			t.Fatalf("%s: the saved setting must stay as the owner left it: %s", when, body)
		}
		if view.Stats.VPNRequired != wantVPN || view.Stats.VPNOK == wantVPN {
			t.Fatalf("%s: engine must need the VPN = %v: %s", when, wantVPN, body)
		}
		if view.VPN.Required != wantVPN || view.VPN.Forced != wantVPN || view.VPN.OK == wantVPN {
			t.Fatalf("%s: page must show VPN needed = %v: %s", when, wantVPN, body)
		}
	}

	put("PUT", "/api/v1/downloads/torrent/settings", `{"enabled":true,"listen_port":0,"require_vpn":false}`)
	check("kill switch off", false)
	put("PATCH", "/api/v1/vpn/config", `{"kill_switch_enabled":true}`)
	check("kill switch on", true)
	put("PUT", "/api/v1/downloads/torrent/settings", `{"upload_limit_kbps":128}`)
	check("torrent settings saved again", true)
	put("PATCH", "/api/v1/vpn/config", `{"kill_switch_enabled":false}`)
	check("kill switch off again", false)
}

func testTorrentBase64(t *testing.T) (string, string) {
	t.Helper()
	content := []byte(strings.Repeat("x", 40000))
	var pieces []byte
	for off := 0; off < len(content); off += 16 << 10 {
		h := sha1.Sum(content[off:min(off+16<<10, len(content))])
		pieces = append(pieces, h[:]...)
	}
	data, err := torrent.Encode(map[string]any{
		"announce": "http://tracker.invalid/announce?passkey=secret123",
		"info":     map[string]any{"name": "Manual.Grab.2024.mkv", "length": int64(len(content)), "piece length": int64(16 << 10), "pieces": string(pieces)},
	})
	if err != nil {
		t.Fatal(err)
	}
	mi, err := torrent.ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(data), mi.InfoHash.Hex()
}

func TestNativeTorrentSettingsAddAndControl(t *testing.T) {
	h := newNativeTorrentHousehold(t)
	st, body := h.do(h.owner, "GET", "/api/v1/downloads/torrent/settings", "")
	if st != http.StatusOK {
		t.Fatalf("read settings: %d %s", st, body)
	}
	var view struct {
		Config torrent.EngineConfig `json:"config"`
		Stats  torrent.EngineStats  `json:"stats"`
		VPN    struct {
			Required bool   `json:"required"`
			OK       bool   `json:"ok"`
			Reason   string `json:"reason"`
		} `json:"vpn"`
	}
	_ = json.Unmarshal([]byte(body), &view)
	if !view.Config.Enabled || !view.Config.RequireVPN || !view.VPN.Required || view.VPN.OK || view.VPN.Reason == "" {
		t.Fatalf("defaults must enable the engine for torrents but keep the VPN gate closed: %s", body)
	}

	for _, bad := range []string{`{"listen_port":80}`, `{"max_active_downloads":99}`, `{"default_seed_ratio":-1}`, `{"unknown":1}`, `{"save_dir":"/etc"}`} {
		if st, body := h.do(h.owner, "PUT", "/api/v1/downloads/torrent/settings", bad); st != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d %s", bad, st, body)
		}
	}
	if st, body := h.do(h.owner, "PUT", "/api/v1/downloads/torrent/settings", `{"enabled":true,"listen_port":0,"upload_limit_kbps":256}`); st != http.StatusOK ||
		!strings.Contains(body, `"upload_limit_kbps":256`) {
		t.Fatalf("save settings: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "GET", "/api/v1/download-clients", ""); st != http.StatusOK || !strings.Contains(body, downloads.ClientKindVibarrTorrent) {
		t.Fatalf("turning the engine on must add the built-in torrent client: %s", body)
	}

	hash := strings.Repeat("cd", 20)
	add := func(payload string) (int, string) {
		return h.do(h.owner, "POST", "/api/v1/downloads/torrent/add", payload)
	}
	for _, bad := range []string{`{}`, `{"magnet":"magnet:?xt=urn:btih:` + hash + `","torrent_base64":"AA=="}`, `{"torrent_base64":"!!!"}`,
		`{"magnet":"http://example.com/x.torrent"}`, `{"magnet":"magnet:?xt=urn:btih:zz"}`} {
		if st, body := add(bad); st != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d %s", bad, st, body)
		}
	}
	st, body = add(`{"magnet":"magnet:?xt=urn:btih:` + hash + `&dn=Some.Show.S01E01","category":"tv","title":"Some Show"}`)
	if st != http.StatusCreated || !strings.Contains(body, `"state":"metadata"`) || !strings.Contains(body, `"vpn_blocked":true`) {
		t.Fatalf("add magnet: %d %s", st, body)
	}
	b64, fileHash := testTorrentBase64(t)
	st, body = add(`{"torrent_base64":"` + b64 + `","title":"Manual Grab"}`)
	if st != http.StatusCreated || !strings.Contains(body, fileHash) || strings.Contains(body, "secret123") {
		t.Fatalf("add torrent file: %d %s", st, body)
	}

	if st, body := h.do(h.owner, "POST", "/api/v1/downloads/torrent/"+hash+"/pause", ""); st != http.StatusOK || !strings.Contains(body, `"state":"paused"`) {
		t.Fatalf("pause: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "POST", "/api/v1/downloads/torrent/"+hash+"/resume", ""); st != http.StatusOK || strings.Contains(body, `"state":"paused"`) {
		t.Fatalf("resume: %d %s", st, body)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/downloads/torrent/"+hash+"/recheck", ""); st != http.StatusConflict {
		t.Fatalf("recheck before metadata must be refused, got %d", st)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/downloads/torrent/"+fileHash+"/recheck", ""); st != http.StatusOK {
		t.Fatalf("recheck: %d", st)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/downloads/torrent/not-a-hash/pause", ""); st != http.StatusBadRequest {
		t.Fatalf("a bad hash must be refused, got %d", st)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/downloads/torrent/"+strings.Repeat("ef", 20)+"/pause", ""); st != http.StatusNotFound {
		t.Fatalf("an unknown torrent must be 404, got %d", st)
	}

	st, body = h.do(h.owner, "GET", "/api/v1/downloads/torrent/settings", "")
	if st != http.StatusOK || strings.Count(body, `"info_hash"`) != 2 || strings.Contains(body, "secret123") {
		t.Fatalf("settings must list both torrents without tracker secrets: %s", body)
	}
	if st, _ := h.do(h.owner, "DELETE", "/api/v1/downloads/torrent/"+hash+"?delete_files=1", ""); st != http.StatusOK {
		t.Fatalf("delete: %d", st)
	}
	if st, _ := h.do(h.owner, "DELETE", "/api/v1/downloads/torrent/"+hash, ""); st != http.StatusNotFound {
		t.Fatalf("deleting twice must be 404, got %d", st)
	}
}
