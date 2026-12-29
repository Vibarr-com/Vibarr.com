package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The Home setup walkthrough needs to know which downloaders can take a download and whether Live TV
// has channels; only the owner gets these counts.
func TestDashboardOpsReportDownloaderReadinessAndLiveTV(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, q := range []string{
		"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', '', '', 'vibarr', 1, '" + now + "', '" + now + "')",
		"INSERT INTO iptv_playlists (name, url, channel_count, created_at, updated_at) VALUES ('TV', 'http://tv.example.invalid/list.m3u', 42, '" + now + "', '" + now + "')",
		"INSERT INTO iptv_epg_sources (name, url, program_count, created_at, updated_at) VALUES ('Guide', 'http://tv.example.invalid/guide.xml', 900, '" + now + "', '" + now + "')",
	} {
		if _, err := dbm.Main.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	get := func(ck *http.Cookie) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/summary", nil)
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	code, body := get(ownerCookie)
	if code != http.StatusOK {
		t.Fatalf("owner summary: %d", code)
	}
	ops, _ := body["ops"].(map[string]any)
	dl, _ := ops["downloaders"].(map[string]any)
	if dl == nil || dl["ready_usenet"] != float64(0) || dl["retired"] != float64(1) {
		t.Fatalf("owner ops.downloaders = %v, want 0 ready Usenet and 1 retired client", ops["downloaders"])
	}
	if ops["download_clients"] != float64(0) {
		t.Fatalf("owner ops.download_clients = %v, want 0: a left-over client is not a download client", ops["download_clients"])
	}
	tv, _ := ops["iptv"].(map[string]any)
	if tv == nil || tv["channels"] != float64(42) || tv["guides"] != float64(1) {
		t.Fatalf("owner ops.iptv = %v, want 42 channels and 1 guide", ops["iptv"])
	}

	for name, ck := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		code, body := get(ck)
		if code != http.StatusOK {
			t.Fatalf("%s summary: %d", name, code)
		}
		if body["ops"] != nil {
			t.Fatalf("%s sees owner ops: %v", name, body["ops"])
		}
	}
	if code, _ := get(nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous summary: %d, want 401", code)
	}
}
