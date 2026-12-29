package api_test

import (
	"net/http"
	"testing"
)

func TestOnDemandEndpointsRejectRevokedMemberAndDisabledMode(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")

	// Create a member with on-demand permission enabled.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username":            "streammember",
		"password":            "MemberPass123!",
		"role":                "member",
		"can_stream_ondemand": true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d %s", resp.StatusCode, string(raw))
	}
	memberID := int64(decodeMap(t, raw)["id"].(float64))

	loginResp, loginRaw := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "streammember",
		"password": "MemberPass123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d %s", loginResp.StatusCode, string(loginRaw))
	}
	var memberCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			memberCookie = c
			break
		}
	}
	if memberCookie == nil {
		t.Fatal("missing member session cookie")
	}

	// Revoke can_stream_ondemand via PATCH /api/v1/users/{id}.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/users/"+itoa64(memberID), map[string]any{
		"can_stream_ondemand": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke can_stream_ondemand = %d %s", resp.StatusCode, string(raw))
	}

	// Keepalive, seek, failover, direct stream, and fMP4 must all refuse with 403 (not 404).
	for _, tc := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodPost, "/api/v1/ondemand/sessions/nonexistent/keepalive", map[string]any{}},
		{http.MethodPost, "/api/v1/ondemand/sessions/nonexistent/seek", map[string]any{"start_s": 10}},
		{http.MethodPost, "/api/v1/ondemand/sessions/nonexistent/failover", map[string]any{}},
		{http.MethodGet, "/api/v1/ondemand/sessions/nonexistent/stream", nil},
		{http.MethodGet, "/api/v1/ondemand/sessions/nonexistent/fmp4", nil},
	} {
		r, b := h.doJSON(t, memberCookie, tc.method, tc.path, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s after revocation = %d (%s), want 403", tc.method, tc.path, r.StatusCode, string(b))
		}
	}

	// Switching delivery_mode to download must also reject owner session endpoints with 409.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"delivery_mode": "download",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode=download = %d %s", resp.StatusCode, string(raw))
	}
	r, b := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/sessions/nonexistent/keepalive", map[string]any{})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("keepalive when delivery_mode=download = %d (%s), want 409", r.StatusCode, string(b))
	}
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
