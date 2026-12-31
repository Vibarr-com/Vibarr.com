package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestOwnerResetFileLockedAfterSetup(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json",
		bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("owner setup: err=%v resp=%v", err, resp)
	}
	cookies := resp.Cookies()
	resp.Body.Close()

	doReq := func(method, body string) (int, map[string]any) {
		var rdr *strings.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		} else {
			rdr = strings.NewReader("")
		}
		req, _ := http.NewRequest(method, ts.URL+"/api/v1/settings", rdr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s /api/v1/settings: %v", method, err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}

	// Default is false before setup completes.
	code, got := doReq(http.MethodGet, "")
	if code != http.StatusOK || got["owner_reset_file_enabled"] != false {
		t.Fatalf("GET settings default owner_reset_file_enabled = %d %#v, want 200 false", code, got["owner_reset_file_enabled"])
	}

	// Before setup_completed is true, owner_reset_file_enabled can be configured.
	code, got = doReq(http.MethodPatch, `{"owner_reset_file_enabled":true}`)
	if code != http.StatusOK || got["owner_reset_file_enabled"] != true {
		t.Fatalf("PATCH owner_reset_file_enabled before setup complete = %d %#v, want 200 true", code, got)
	}

	// Finish setup with owner_reset_file_enabled=false and setup_completed=true in one call.
	code, got = doReq(http.MethodPatch, `{"owner_reset_file_enabled":false,"setup_completed":true}`)
	if code != http.StatusOK || got["owner_reset_file_enabled"] != false || got["setup_completed"] != true {
		t.Fatalf("PATCH finish setup = %d %#v, want 200 false/true", code, got)
	}

	// After setup_completed is true, changing owner_reset_file_enabled is permanently forbidden.
	for _, body := range []string{`{"owner_reset_file_enabled":true}`, `{"owner_reset_file_enabled":false}`} {
		code, got = doReq(http.MethodPatch, body)
		if code != http.StatusForbidden {
			t.Fatalf("PATCH %s after setup = %d %#v, want 403", body, code, got)
		}
	}

	// Verify the stored value stayed false.
	code, got = doReq(http.MethodGet, "")
	if code != http.StatusOK || got["owner_reset_file_enabled"] != false {
		t.Fatalf("GET settings after refused PATCH = %d %#v, want 200 false", code, got["owner_reset_file_enabled"])
	}
}
