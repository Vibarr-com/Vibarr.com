package api_test

import (
	"net/http"
	"testing"
)

func TestSeasonSearchAndGrabRoutesEnforceOwnerRBAC(t *testing.T) {
	h := newAccountHousehold(t)

	// Member, kid, and anonymous must never be allowed to search or grab season packs.
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		want   int
	}{
		{"anon", nil, http.StatusUnauthorized},
		{"member", h.member, http.StatusForbidden},
		{"kid", h.kid, http.StatusForbidden},
	} {
		if st, _ := h.do(tc.cookie, http.MethodPost, "/api/v1/tv/1/seasons/1/search", `{}`); st != tc.want {
			t.Fatalf("%s POST season search = %d, want %d", tc.name, st, tc.want)
		}
		if st, _ := h.do(tc.cookie, http.MethodPost, "/api/v1/tv/1/seasons/1/grab", `{"candidate_id":"x"}`); st != tc.want {
			t.Fatalf("%s POST season grab = %d, want %d", tc.name, st, tc.want)
		}
	}

	// Owner gets 404 for nonexistent series (proving route is registered and past RBAC).
	if st, _ := h.do(h.owner, http.MethodPost, "/api/v1/tv/99999/seasons/1/search", `{}`); st != http.StatusNotFound {
		t.Fatalf("owner POST season search nonexistent = %d, want 404", st)
	}
	if st, _ := h.do(h.owner, http.MethodPost, "/api/v1/tv/99999/seasons/0/search", `{}`); st != http.StatusBadRequest {
		t.Fatalf("owner POST season 0 search = %d, want 400", st)
	}
}
