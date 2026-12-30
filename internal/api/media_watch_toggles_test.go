package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestMediaWatchIndependentWebPlayerAndIPTVToggles(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	getSettings := func() map[string]any {
		t.Helper()
		res := doAuthedJSON(t, cl, ownerCookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/settings status=%d", res.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode settings: %v", err)
		}
		return out
	}

	patchSettings := func(body string) {
		t.Helper()
		res := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch, ts.URL+"/api/v1/settings", body)
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("PATCH /api/v1/settings status=%d", res.StatusCode)
		}
	}

	// 1. A fresh install has the Web Player on and Live TV (IPTV) off.
	s0 := getSettings()
	if s0["module_web_player"] != true || s0["module_iptv"] != false {
		t.Fatalf("expected module_web_player on and module_iptv off by default, got wp=%v iptv=%v",
			s0["module_web_player"], s0["module_iptv"])
	}

	// 2. Enable ONLY Live TV (IPTV) while keeping Web Player OFF.
	patchSettings(`{"module_web_player":false,"module_iptv":true}`)
	s1 := getSettings()
	if s1["module_web_player"] != false || s1["module_iptv"] != true {
		t.Fatalf("expected wp=false iptv=true, got wp=%v iptv=%v", s1["module_web_player"], s1["module_iptv"])
	}

	// 3. Enable ONLY Web Player while explicitly turning Live TV (IPTV) OFF.
	patchSettings(`{"module_web_player":true,"module_iptv":false}`)
	s2 := getSettings()
	if s2["module_web_player"] != true || s2["module_iptv"] != false {
		t.Fatalf("expected wp=true iptv=false, got wp=%v iptv=%v", s2["module_web_player"], s2["module_iptv"])
	}

	// 4. Enable BOTH Web Player and Live TV (IPTV).
	patchSettings(`{"module_web_player":true,"module_iptv":true}`)
	s3 := getSettings()
	if s3["module_web_player"] != true || s3["module_iptv"] != true {
		t.Fatalf("expected both true, got wp=%v iptv=%v", s3["module_web_player"], s3["module_iptv"])
	}
}
