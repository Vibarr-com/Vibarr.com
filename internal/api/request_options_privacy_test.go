package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestOptionsHideOwnerPolicyFromHousehold(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	do := func(method, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/requests/options", strings.NewReader(body))
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodPatch, `{"default_weekly_quota":9,"auto_approve_members":true,"allow_tv_episodes":false}`, ownerCookie); rec.Code != http.StatusOK {
		t.Fatalf("owner PATCH = %d %s", rec.Code, rec.Body.String())
	}
	owner := do(http.MethodGet, "", ownerCookie).Body.String()
	private := []string{"override_rules", "auto_approve_members", "default_movie_profile", "default_weekly_quota", "add_4k_slot_on_approve", "auto_add_on_approve"}
	for _, key := range private {
		if !strings.Contains(owner, key) {
			t.Fatalf("owner options lost %q: %s", key, owner)
		}
	}
	for name, c := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		rec := do(http.MethodGet, "", c)
		for _, key := range private {
			if strings.Contains(rec.Body.String(), key) {
				t.Errorf("%s can read %q: %s", name, key, rec.Body.String())
			}
		}
		var scopes struct {
			Episodes *bool `json:"allow_tv_episodes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &scopes); err != nil || scopes.Episodes == nil || *scopes.Episodes {
			t.Errorf("%s should still see the allowed request sizes: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
