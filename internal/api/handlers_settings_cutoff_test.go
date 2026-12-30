package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Turning a protocol off disables its clients and indexers before the mode is stored. When storing
// then fails, the answer must say what was already turned off and that saving again finishes it.
func TestSettingsSaveFailureAfterProtocolCutoffSaysWhatWasTurnedOff(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, fmt.Sprintf(`{"username":"owner","password":"Aa1!%d","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`, time.Now().UnixNano()))
	resp.Body.Close()
	ck := resp.Cookies()
	now := "2026-12-11T00:00:00Z"
	seedRow(t, dbm, "INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', 1, ?, ?)", now, now)
	seedRow(t, dbm, "INSERT INTO indexers (name, protocol, base_url, enabled, created_at, updated_at) VALUES ('tz', 'torznab', 'http://idx.invalid', 1, ?, ?)", now, now)
	for _, ev := range []string{"INSERT", "UPDATE"} {
		seedRow(t, dbm, "CREATE TRIGGER mode_write_fails_"+ev+" BEFORE "+ev+" ON settings WHEN NEW.namespace = 'general' AND NEW.key = 'download_mode' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END")
	}
	code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"usenet","confirm_stop":true}`)
	if code != http.StatusInternalServerError {
		t.Fatalf("a failed save must answer 500, got %d %v", code, body)
	}
	detail, _ := body["detail"].(string)
	if body["error"] != "settings_not_saved_after_cutoff" || !strings.Contains(detail, "torrent") || !strings.Contains(detail, "Save again") {
		t.Fatalf("the answer does not say torrents were already turned off: %v", body)
	}

	for _, ev := range []string{"INSERT", "UPDATE"} {
		seedRow(t, dbm, "DROP TRIGGER mode_write_fails_"+ev)
	}
	if code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"usenet","confirm_stop":true}`); code != http.StatusOK {
		t.Fatalf("saving again must finish the switch: %d %v", code, body)
	}
	if mode := savedGeneralSettings(t, dbm)["download_mode"]; mode != "usenet" {
		t.Fatalf("download_mode after saving again: %v", mode)
	}
}

// The torrent client is part of the built-in downloader and has no switch of its own, so turning
// torrents on again must bring it back.
func TestTurningTorrentsOnAgainBringsBackTheTorrentClient(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, fmt.Sprintf(`{"username":"owner","password":"Aa1!%d","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`, time.Now().UnixNano()))
	resp.Body.Close()
	ck := resp.Cookies()
	seedRow(t, dbm, "INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', 1, 't', 't')")
	for _, step := range []struct {
		mode string
		on   int
	}{{"usenet", 0}, {"usenet", 0}, {"both", 1}} {
		if code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"download_mode":"`+step.mode+`","confirm_stop":true}`); code != http.StatusOK {
			t.Fatalf("switch to %s: %d %v", step.mode, code, body)
		}
		var on int
		if err := dbm.Main.QueryRow("SELECT enabled FROM download_clients WHERE kind = 'vibarr_torrent'").Scan(&on); err != nil {
			t.Fatal(err)
		}
		if on != step.on {
			t.Fatalf("after the switch to %s the torrent client has enabled = %d, want %d", step.mode, on, step.on)
		}
	}
}
