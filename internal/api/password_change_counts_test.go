package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestPasswordChangeReportsActiveAPIKeysCount(t *testing.T) {
	srv, authSvc, _, ownerC, _, _, ownerID := setupMCPRBACServer(t)
	h := srv.Handler()
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	const addr = "203.0.113.66:5000"

	if _, _, err := authSvc.CreateAPIKey(context.Background(), ownerID, "k1", []string{auth.ScopeRead}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := authSvc.CreateAPIKey(context.Background(), ownerID, "k2", []string{auth.ScopeWrite}); err != nil {
		t.Fatal(err)
	}

	rr := doAs(h, http.MethodPost, "/api/v1/auth/password",
		`{"current_password":"ownerpass123","new_password":"NewOwnerPass!987"}`,
		addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("password change = %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Changed                 bool `json:"changed"`
		APIKeysStillActive      int  `json:"api_keys_still_active"`
		PasskeysStillRegistered int  `json:"passkeys_still_registered"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Changed {
		t.Fatalf("expected changed=true")
	}
	if resp.APIKeysStillActive != 2 {
		t.Fatalf("api_keys_still_active = %d, want 2", resp.APIKeysStillActive)
	}
	if resp.PasskeysStillRegistered != 0 {
		t.Fatalf("passkeys_still_registered = %d, want 0", resp.PasskeysStillRegistered)
	}
}
