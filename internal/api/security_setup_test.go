package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// Once an owner exists, the public setup endpoint must refuse at once, before validating input or
// spending a bcrypt hash on an anonymous caller.
func TestSetupRefusedBeforeAnyWorkOnceOwnerExists(t *testing.T) {
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, body := range []string{
		`{"username":"x","password":"short"}`,
		`{"username":"attacker","password":"long-enough-password"}`,
		`{"username":"attacker","password":"long-enough-password","workspace_profile":{"download_mode":"nonsense"}}`,
		`not json`,
	} {
		rec := doAs(h, http.MethodPost, "/api/v1/auth/setup", body, "", nil, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "already completed") {
			t.Errorf("setup after owner exists with %q = %d %s, want 403 already completed", body, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
}
