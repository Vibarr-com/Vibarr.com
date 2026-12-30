package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestCastEndpointsDoNotLeakHostMediaPaths(t *testing.T) {
	h := newExchangeHarness(t, "castowner", "OwnerPass123!")

	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/player/cast-token", map[string]any{
		"path": "../../secret.mp4",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /api/v1/player/cast-token traversal = %d (%s), want 403", resp.StatusCode, string(raw))
	}
	body := string(raw)
	if strings.Contains(body, h.mediaDir) || strings.Contains(body, "lstat") || strings.Contains(body, "secret.mp4") || !strings.Contains(body, "media path not allowed") {
		t.Fatalf("cast error leaked host path or internal OS detail: %q", body)
	}
}
