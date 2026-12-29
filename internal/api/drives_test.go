package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDesktopShellSettingsOwnerOnlyAndValidated(t *testing.T) {
	e := newRootsEnv(t)

	// 1. Non-owner member and child-safe accounts MUST NOT receive desktop settings or access drives endpoints.
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
	}{
		{"member", e.member},
		{"kid", e.kid},
	} {
		code, raw := e.do(t, tc.cookie, "", http.MethodGet, "/api/v1/settings", nil)
		if code != http.StatusOK {
			t.Fatalf("%s GET settings = %d %s", tc.name, code, raw)
		}
		var got map[string]any
		_ = json.Unmarshal(raw, &got)
		for _, forbidden := range []string{"ui_shell_mode", "desktop_pinned_apps", "desktop_prefs", "desktop_notes"} {
			if _, exists := got[forbidden]; exists {
				t.Fatalf("%s received owner-only setting %q: %v", tc.name, forbidden, got[forbidden])
			}
		}
		if c, _ := e.do(t, tc.cookie, "", http.MethodGet, "/api/v1/drives/capabilities", nil); c != http.StatusForbidden {
			t.Fatalf("%s GET /api/v1/drives/capabilities = %d, want 403", tc.name, c)
		}
		if c, _ := e.do(t, tc.cookie, "", http.MethodGet, "/api/v1/drives/overview", nil); c != http.StatusForbidden {
			t.Fatalf("%s GET /api/v1/drives/overview = %d, want 403", tc.name, c)
		}
		if c, _ := e.do(t, tc.cookie, "", http.MethodGet, "/api/v1/system/pulse", nil); c != http.StatusForbidden {
			t.Fatalf("%s GET /api/v1/system/pulse = %d, want 403", tc.name, c)
		}
	}

	// 2. Owner can switch ui_shell_mode to desktop, save validated pinned web apps & wallpaper prefs.
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
		"ui_shell_mode": "desktop",
		"desktop_pinned_apps": []map[string]string{
			{"id": "nas", "label": "Home NAS", "url": "https://nas.local:8443", "icon": "server"},
		},
		"desktop_prefs": map[string]any{
			"wallpaper_mode":      "solid",
			"wallpaper_color":     "#0b1220",
			"wallpaper_blur":      8,
			"wallpaper_dim":       55,
			"auto_hide_dock":      true,
			"inactivity_lock_min": 5,
			"widgets":             map[string]bool{"drives": true, "downloads": true, "notes": true, "watchers": true},
		},
		"desktop_notes": "Check NAS parity Sunday\nUpdate backup drive",
	}); code != http.StatusOK {
		t.Fatalf("owner PATCH desktop settings = %d %s", code, raw)
	}

	// 3. Reject javascript: / data: / credentialed URLs and invalid hex colors.
	for _, badURL := range []string{"javascript:alert(1)", "data:text/html,hi", "file:///etc/passwd", "https://user:pass@example.com"} {
		if code, _ := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
			"desktop_pinned_apps": []map[string]string{
				{"id": "evil", "label": "Evil", "url": badURL, "icon": "globe"},
			},
		}); code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad pinned URL %q, got %d", badURL, code)
		}
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
		"desktop_prefs": map[string]any{"wallpaper_color": "red; background:url(x)"},
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid hex color, got %d", code)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
		"ui_shell_mode": "root_shell",
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid ui_shell_mode, got %d", code)
	}

	// 4. Owner gets structured Cloud Drives Capabilities & Storage Volume Overview + Forecast.
	cCap, rawCap := e.do(t, e.owner, "", http.MethodGet, "/api/v1/drives/capabilities", nil)
	if cCap != http.StatusOK {
		t.Fatalf("GET /api/v1/drives/capabilities = %d %s", cCap, rawCap)
	}
	var capResp struct {
		NativeCloudReady bool     `json:"native_cloud_ready"`
		NativeProviders  []string `json:"native_providers"`
	}
	if err := json.Unmarshal(rawCap, &capResp); err != nil || !capResp.NativeCloudReady || len(capResp.NativeProviders) == 0 {
		t.Fatalf("unexpected capabilities payload: %s (err=%v)", rawCap, err)
	}

	cOv, rawOv := e.do(t, e.owner, "", http.MethodGet, "/api/v1/drives/overview", nil)
	if cOv != http.StatusOK {
		t.Fatalf("GET /api/v1/drives/overview = %d %s", cOv, rawOv)
	}
	var ovResp struct {
		Volumes []struct {
			ID      string  `json:"id"`
			Mounted bool    `json:"mounted"`
			TotalGB float64 `json:"total_gb"`
		} `json:"volumes"`
		Forecast struct {
			WindowDays int `json:"window_days"`
		} `json:"forecast"`
	}
	if err := json.Unmarshal(rawOv, &ovResp); err != nil || len(ovResp.Volumes) == 0 || ovResp.Forecast.WindowDays != 30 {
		t.Fatalf("unexpected drives overview payload: %s (err=%v)", rawOv, err)
	}

	// 5. Owner gets System Pulse telemetry + live active watchers ("who is watching right now").
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := e.dbm.Main.Exec(
		`INSERT INTO watch_progress (user_id, root_id, rel_path, media_type, position_s, duration_s, completed, updated_at)
		 VALUES (2, '', 'movies/Arrival (2016)/Arrival (2016).mkv', 'movie', 1800, 6960, 0, ?)`,
		now,
	); err != nil {
		t.Fatalf("seed watch_progress: %v", err)
	}
	cPulse, rawPulse := e.do(t, e.owner, "", http.MethodGet, "/api/v1/system/pulse", nil)
	if cPulse != http.StatusOK {
		t.Fatalf("GET /api/v1/system/pulse = %d %s", cPulse, rawPulse)
	}
	var pulseResp struct {
		Goroutines     int `json:"goroutines"`
		LiveWatchers   int `json:"live_watchers"`
		ActiveWatchers []struct {
			Username    string  `json:"username"`
			Title       string  `json:"title"`
			ProgressPct float64 `json:"progress_pct"`
			LiveNow     bool    `json:"live_now"`
		} `json:"active_watchers"`
	}
	if err := json.Unmarshal(rawPulse, &pulseResp); err != nil || pulseResp.Goroutines <= 0 || pulseResp.LiveWatchers != 1 || len(pulseResp.ActiveWatchers) != 1 {
		t.Fatalf("unexpected system pulse payload: %s (err=%v)", rawPulse, err)
	}
	if pulseResp.ActiveWatchers[0].Title != "Arrival (2016)" || !pulseResp.ActiveWatchers[0].LiveNow {
		t.Fatalf("unexpected active watcher entry: %+v", pulseResp.ActiveWatchers[0])
	}

	// 6. Setup-time desktop_locked_off cannot be bypassed by resetting setup_completed=false via PATCH.
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
		"desktop_locked_off": true,
		"setup_completed":    true,
	}); code != http.StatusOK {
		t.Fatalf("lock desktop off = %d %s", code, raw)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{
		"setup_completed": false,
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 reverting setup_completed=false, got %d", code)
	}
	// The setup page cannot be opened again, so neither answer may send the owner there.
	for _, patch := range []map[string]any{{"desktop_locked_off": false}, {"ui_shell_mode": "desktop"}} {
		code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", patch)
		if code != http.StatusForbidden {
			t.Fatalf("PATCH %v after setup = %d, want 403", patch, code)
		}
		if !strings.Contains(string(raw), "cannot be turned on again") || strings.Contains(string(raw), "re-run setup") {
			t.Errorf("PATCH %v answered %s", patch, raw)
		}
	}
}
