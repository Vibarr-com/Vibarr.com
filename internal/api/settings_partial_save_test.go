package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestPartialSettingsSavesKeepTheSignInMode(t *testing.T) {
	h := newAccountHousehold(t)
	read := func() map[string]any {
		t.Helper()
		_, body := h.do(h.owner, "GET", "/api/v1/settings", "")
		var v map[string]any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatalf("settings: %v", err)
		}
		return v
	}
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", `{"auth_mode":"local_bypass","auth_mode_confirm":"UNDERSTAND","instance_name":"Den"}`); st != http.StatusOK {
		t.Fatalf("switch to local_bypass: %d %s", st, body)
	}

	steps := []struct {
		body string
		want int
	}{
		{`{"timezone":"Not/AZone"}`, http.StatusBadRequest},
		{`{"timezone":"America/New_York"}`, http.StatusOK},
		{`{"disk_floor_gb":12}`, http.StatusOK},
		{`{"air_date_guard":false,"show_smart_hunt_home":true}`, http.StatusOK},
		{`{"hosting_mode":"household","media_scope":"both","server_announcement":"hi"}`, http.StatusOK},
		{`{"stack_mode":"vibarr","download_mode":"usenet","module_web_player":true,"module_iptv":false,"confirm_stop":true}`, http.StatusOK},
		{`{"timezone":"UTC","instance_name":"Den"}`, http.StatusOK},
	}
	for _, s := range steps {
		st, body := h.do(h.owner, "PATCH", "/api/v1/settings", s.body)
		if st != s.want {
			t.Fatalf("PATCH %s = %d %s, want %d", s.body, st, body, s.want)
		}
		got := read()
		if got["auth_mode"] != "local_bypass" {
			t.Fatalf("after PATCH %s auth_mode = %v, want local_bypass", s.body, got["auth_mode"])
		}
		if got["instance_name"] != "Den" {
			t.Fatalf("after PATCH %s instance_name = %v, want Den", s.body, got["instance_name"])
		}
	}
	_, body := h.do(nil, "GET", "/api/v1/auth/status", "")
	var stt map[string]any
	_ = json.Unmarshal([]byte(body), &stt)
	if stt["auth_mode"] != "local_bypass" {
		t.Fatalf("auth/status auth_mode = %v after the saves", stt["auth_mode"])
	}
}
