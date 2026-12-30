package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestPatchSettingsRejectsUnknownKeysAndInvalidBoolTypes(t *testing.T) {
	h := newAccountHousehold(t)

	// Unknown general setting keys must be rejected rather than bloating the settings table.
	st, body := h.do(h.owner, http.MethodPatch, "/api/v1/settings", `{"not_a_real_setting":"junk"}`)
	if st != http.StatusBadRequest {
		t.Fatalf("PATCH unknown key = %d %s, want 400", st, body)
	}
	_, getBody := h.do(h.owner, http.MethodGet, "/api/v1/settings", "")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(getBody), &cfg); err != nil {
		t.Fatal(err)
	}
	if _, exists := cfg["not_a_real_setting"]; exists {
		t.Fatalf("unknown key leaked into GET /api/v1/settings")
	}

	// Non-boolean value for failed_download_auto_retry must be rejected.
	st, body = h.do(h.owner, http.MethodPatch, "/api/v1/settings", `{"failed_download_auto_retry":"yes"}`)
	if st != http.StatusBadRequest || !strings.Contains(body, "boolean") {
		t.Fatalf("PATCH non-bool failed_download_auto_retry = %d %s, want 400 boolean error", st, body)
	}

	// Known keys still succeed for owner.
	st, body = h.do(h.owner, http.MethodPatch, "/api/v1/settings", `{"instance_name":"Home Cinema","failed_download_auto_retry":true}`)
	if st != http.StatusOK {
		t.Fatalf("PATCH valid keys = %d %s, want 200", st, body)
	}

	// Non-owners (member, kid) and anonymous callers remain forbidden / unauthorized.
	if st, _ := h.do(h.member, http.MethodPatch, "/api/v1/settings", `{"instance_name":"Nope"}`); st != http.StatusForbidden {
		t.Fatalf("member PATCH settings = %d, want 403", st)
	}
	if st, _ := h.do(h.kid, http.MethodPatch, "/api/v1/settings", `{"instance_name":"Nope"}`); st != http.StatusForbidden {
		t.Fatalf("kid PATCH settings = %d, want 403", st)
	}
	if st, _ := h.do(nil, http.MethodPatch, "/api/v1/settings", `{"instance_name":"Nope"}`); st != http.StatusUnauthorized {
		t.Fatalf("anon PATCH settings = %d, want 401", st)
	}
}
