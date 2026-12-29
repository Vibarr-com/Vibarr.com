package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newSettingsFieldServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	return srv, tok
}

func settingsFieldDo(t *testing.T, srv *Server, tok, method, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/settings", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestPatchSettingsRejectsInvalidValuesWithField(t *testing.T) {
	srv, tok := newSettingsFieldServer(t)
	long := bytes.Repeat([]byte("x"), 65)
	cases := []struct {
		body  string
		field string
	}{
		{`{"disk_floor_gb":-5}`, "disk_floor_gb"},
		{`{"disk_floor_gb":0}`, "disk_floor_gb"},
		{`{"disk_floor_gb":"abc"}`, "disk_floor_gb"},
		{`{"disk_floor_gb":5000}`, "disk_floor_gb"},
		{`{"timezone":"Mars/Phobos"}`, "timezone"},
		{`{"timezone":""}`, "timezone"},
		{`{"timezone":7}`, "timezone"},
		{`{"instance_name":123}`, "instance_name"},
		{`{"instance_name":"` + string(long) + `"}`, "instance_name"},
		{`{"archive_timeout_min":0}`, "archive_timeout_min"},
		{`{"archive_timeout_min":2.5}`, "archive_timeout_min"},
		{`{"archive_timeout_min":3}`, "archive_timeout_min"},
		{`{"archive_timeout_min":1000}`, "archive_timeout_min"},
		{`{"daily_bandwidth_gb":-1}`, "daily_bandwidth_gb"},
		{`{"ytdlp_path":"relative/yt-dlp"}`, "ytdlp_path"},
		{`{"ytdlp_path":42}`, "ytdlp_path"},
		{`{"support_link_url":"http://example.com"}`, "support_link_url"},
		{`{"support_link_label":5}`, "support_link_label"},
		{`{"server_announcement":false}`, "server_announcement"},
	}
	for _, tc := range cases {
		code, out := settingsFieldDo(t, srv, tok, http.MethodPatch, tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d, want 400", tc.body, code)
			continue
		}
		if out["field"] != tc.field {
			t.Errorf("PATCH %s field = %v, want %s (detail %v)", tc.body, out["field"], tc.field, out["detail"])
		}
		if d, _ := out["detail"].(string); d == "" {
			t.Errorf("PATCH %s returned no message", tc.body)
		}
	}
	_, got := settingsFieldDo(t, srv, tok, http.MethodGet, "")
	if got["disk_floor_gb"] != float64(10) || got["timezone"] != "UTC" || got["instance_name"] != "Vibarr" {
		t.Fatalf("rejected values were stored: floor=%v tz=%v name=%v", got["disk_floor_gb"], got["timezone"], got["instance_name"])
	}
}

func TestPatchSettingsAcceptsAndNormalizesValidValues(t *testing.T) {
	srv, tok := newSettingsFieldServer(t)
	code, out := settingsFieldDo(t, srv, tok, http.MethodPatch,
		`{"disk_floor_gb":25,"timezone":" Europe/Paris ","instance_name":"  Family\tServer  ","archive_timeout_min":240,"daily_bandwidth_gb":150}`)
	if code != http.StatusOK {
		t.Fatalf("PATCH valid values = %d %v", code, out)
	}
	if out["disk_floor_gb"] != float64(25) || out["timezone"] != "Europe/Paris" || out["instance_name"] != "FamilyServer" {
		t.Fatalf("unexpected saved values: floor=%v tz=%v name=%q", out["disk_floor_gb"], out["timezone"], out["instance_name"])
	}
	code, out = settingsFieldDo(t, srv, tok, http.MethodPatch, `{"instance_name":"   "}`)
	if code != http.StatusOK || out["instance_name"] != "Vibarr" {
		t.Fatalf("blank instance name = %d %v, want the default name", code, out["instance_name"])
	}
}

func TestSettingsShowYtdlpPathToOwnerOnly(t *testing.T) {
	srv, tok := newSettingsFieldServer(t)
	code, out := settingsFieldDo(t, srv, tok, http.MethodPatch, `{"ytdlp_path":"/opt/tools/yt-dlp"}`)
	if code != http.StatusOK || out["ytdlp_path"] != "/opt/tools/yt-dlp" {
		t.Fatalf("owner PATCH ytdlp_path = %d %v", code, out["ytdlp_path"])
	}
	ctx := context.Background()
	for _, role := range []string{"member", "kid"} {
		u, err := srv.auth.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: role + "1", Password: "StrongPass123!", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		utok, err := srv.auth.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		code, got := settingsFieldDo(t, srv, utok, http.MethodGet, "")
		if code != http.StatusOK {
			t.Fatalf("%s GET settings = %d", role, code)
		}
		if _, leaked := got["ytdlp_path"]; leaked {
			t.Fatalf("%s must not see ytdlp_path", role)
		}
		if code, _ := settingsFieldDo(t, srv, utok, http.MethodPatch, `{"ytdlp_path":"/tmp/x"}`); code != http.StatusForbidden {
			t.Fatalf("%s PATCH ytdlp_path = %d, want 403", role, code)
		}
	}
	if code, _ := settingsFieldDo(t, srv, "", http.MethodGet, ""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET settings = %d, want 401", code)
	}
	if code, _ := settingsFieldDo(t, srv, "", http.MethodPatch, `{"ytdlp_path":"/tmp/x"}`); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("anonymous PATCH settings = %d, want 401/403", code)
	}
}
