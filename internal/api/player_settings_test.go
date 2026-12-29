package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestPlayerAutoFullscreenSettingDefaultAndVisibility(t *testing.T) {
	h := newExchangeHarness(t, "fsowner", "OwnerPass123!")

	// Default is true for owner.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET settings owner = %d", resp.StatusCode)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if v, ok := got["player_auto_fullscreen"].(bool); !ok || !v {
		t.Fatalf("expected default player_auto_fullscreen=true, got %#v", got["player_auto_fullscreen"])
	}

	// Non-owner member also receives player_auto_fullscreen in portal allowlist.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "fsmember", "password": "MemberPass123!", "role": "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d", resp.StatusCode)
	}
	mLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "fsmember", "password": "MemberPass123!",
	})
	var memCookie *http.Cookie
	for _, c := range mLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			memCookie = c
		}
	}

	resp, raw = h.doJSON(t, memCookie, http.MethodGet, "/api/v1/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET settings member = %d", resp.StatusCode)
	}
	got = map[string]any{}
	_ = json.Unmarshal(raw, &got)
	if v, ok := got["player_auto_fullscreen"].(bool); !ok || !v {
		t.Fatalf("member should see player_auto_fullscreen=true, got %#v", got["player_auto_fullscreen"])
	}

	// Owner can turn it off, and both owner & member immediately see false.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"player_auto_fullscreen": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH player_auto_fullscreen=false = %d", resp.StatusCode)
	}
	resp, raw = h.doJSON(t, memCookie, http.MethodGet, "/api/v1/settings", nil)
	got = map[string]any{}
	_ = json.Unmarshal(raw, &got)
	if v, ok := got["player_auto_fullscreen"].(bool); !ok || v {
		t.Fatalf("expected member to see player_auto_fullscreen=false, got %#v", got["player_auto_fullscreen"])
	}
}
