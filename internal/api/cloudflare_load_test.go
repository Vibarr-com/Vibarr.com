package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCloudflareLoadFromDBFailClosedOnInvalidRow(t *testing.T) {
	ctx := context.Background()
	f := newCloudflareFixture(t)

	// Unknown future setup mode + one bad identity entry must NOT turn protection off.
	raw := `{
		"setup": "future_edge_v2",
		"public_host": "vibarr.example.com",
		"team_name": "` + testAccessTeam + `",
		"audience": "` + testAccessAudience + `",
		"require_access_token": true,
		"only_via_cloudflare": true,
		"identity_login": true,
		"identity_map": [
			{"email": "not-an-email", "user_id": 1, "username": "owner"},
			{"email": "owner@example.com", "user_id": 1, "username": "owner"}
		]
	}`
	if err := f.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, '2026-01-01T00:00:00Z')
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json
		`, hostingNamespace, cloudflareSettingsKey, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f.s.cloudflare.reset()
	f.s.cloudflare.loadFromDB(ctx, f.s.db.Main)
	got := f.s.cloudflare.config()

	if got.Setup != cfSetupProxied {
		t.Errorf("unknown setup fell back to %q, want %q", got.Setup, cfSetupProxied)
	}
	if !got.RequireAccessToken || !got.OnlyViaCloudflare {
		t.Errorf("protection flags must stay enabled: require_access_token=%v only_via_cloudflare=%v", got.RequireAccessToken, got.OnlyViaCloudflare)
	}
	if got.TeamName != testAccessTeam || got.Audience != testAccessAudience || got.PublicHost != "vibarr.example.com" {
		t.Errorf("valid fields not preserved: team=%q aud=%q host=%q", got.TeamName, got.Audience, got.PublicHost)
	}
	if len(got.IdentityMap) != 1 || got.IdentityMap[0].Email != "owner@example.com" {
		t.Errorf("expected valid identity entry preserved, got %+v", got.IdentityMap)
	}

	// Non-Cloudflare public request must still be blocked by the gate.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/cloudflare", nil)
	req.RemoteAddr = cfPublicClient
	if reason := f.s.cloudflare.admit(req, nil); reason != "not_through_cloudflare" {
		t.Fatalf("admit() for non-Cloudflare peer = %q, want not_through_cloudflare", reason)
	}

	// Invalid team_name with require_access_token=true must still fail closed.
	badTeamRaw := `{
		"setup": "tunnel_docker",
		"public_host": "vibarr.example.com",
		"team_name": "bad team!!",
		"audience": "` + testAccessAudience + `",
		"require_access_token": true
	}`
	if err := f.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE settings SET value_json = ? WHERE namespace = ? AND key = ?
		`, badTeamRaw, hostingNamespace, cloudflareSettingsKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.s.cloudflare.reset()
	f.s.cloudflare.loadFromDB(ctx, f.s.db.Main)
	if !f.s.cloudflare.config().RequireAccessToken {
		t.Fatal("require_access_token must stay true when team_name fails validation")
	}
	if reason := f.s.cloudflare.admit(req, nil); reason != "token_keys_unavailable" {
		t.Fatalf("admit() with unconfigured verifier = %q, want token_keys_unavailable", reason)
	}

	// HTTP PATCH must still strictly reject unknown setup choices.
	rec := f.patch(`{"setup":"future_edge_v2"}`, cfLoopback, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with unknown setup returned %d, want 400", rec.Code)
	}
}
