package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestPublicIPCoolOffBucketsIPv6By64(t *testing.T) {
	c := newPublicIPCoolOff()
	c.SetPolicy(ExternalCoolOffPolicy{
		Enabled:        true,
		MaxRequestsMin: 2,
		CoolOffSeconds: 60,
	})
	// Two hits from one IPv6 address in 2001:db8:abcd:1::/64, then a 3rd from a rotated host ID in the same /64 -> blocked.
	if ok, _ := c.Check("2001:db8:abcd:1::10", 2); !ok {
		t.Fatalf("first IPv6 hit should be allowed")
	}
	if ok, _ := c.Check("2001:db8:abcd:1::20", 2); !ok {
		t.Fatalf("second IPv6 hit in same /64 should be allowed")
	}
	if ok, retryAfter := c.Check("2001:db8:abcd:1::9999", 2); ok || retryAfter <= 0 {
		t.Fatalf("third IPv6 hit in same /64 must trigger cool-off, got ok=%v retryAfter=%d", ok, retryAfter)
	}
}

func TestHandleListOnDemandSourcesEnforcesUserPermission(t *testing.T) {
	srv := newInternalTestServer(t)
	h := srv.Handler()
	if _, err := srv.auth.CreateOwner(context.Background(), "admin", "SuperSecret123!"); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	member, err := srv.auth.CreateHouseholdUser(context.Background(), auth.CreateUserInput{
		Username:          "guest1",
		Password:          "GuestPassword123!",
		Role:              "member",
		CanStreamOnDemand: false,
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	tok, err := srv.auth.CreateSession(context.Background(), member.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/ondemand/sources?media_type=movie&title_id=1", nil)
	req.AddCookie(&http.Cookie{Name: "vibarr_session", Value: tok})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 listing ondemand sources without can_stream_ondemand, got %d: %s", rec.Code, rec.Body.String())
	}
}
