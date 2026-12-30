package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestHouseholdBrowserIsForgottenWhenOwnerPasswordChanges(t *testing.T) {
	cases := map[string]func(t *testing.T, env *supporterTestEnv){
		"password change": func(t *testing.T, env *supporterTestEnv) {
			if _, _, err := env.srv.auth.ChangePassword(context.Background(), env.ownerID, "OwnerPassword123!", "FreshPassword456!", ""); err != nil {
				t.Fatal(err)
			}
		},
		"offline reset": func(t *testing.T, env *supporterTestEnv) {
			if _, err := env.srv.auth.ResetOwnerAccess(context.Background(), "FreshPassword456!"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			env := newSupporterTestEnv(t)
			enroll := func(owner *http.Cookie) *http.Cookie {
				t.Helper()
				st, _, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{owner})
				hh := findCookieByName(cookies, HouseholdEnrollCookieName)
				if st != http.StatusOK || hh == nil {
					t.Fatalf("enroll = %d, cookie %v", st, hh)
				}
				return hh
			}
			enrolled := func(hh *http.Cookie) bool {
				t.Helper()
				st, raw, _ := env.doJSON(http.MethodGet, "/api/v1/auth/household/profiles", nil, []*http.Cookie{hh})
				var got struct {
					Enrolled bool `json:"enrolled"`
				}
				if err := json.Unmarshal(raw, &got); st != http.StatusOK || err != nil {
					t.Fatalf("profiles = %d, %v", st, err)
				}
				return got.Enrolled
			}

			hh := enroll(env.ownerCookie)
			if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "4826", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
				t.Fatalf("set owner PIN = %d", st)
			}
			if err := env.srv.auth.SetHouseholdPassword(context.Background(), env.memberID, "NewAlicePassword1!"); err != nil {
				t.Fatal(err)
			}
			if !enrolled(hh) {
				t.Fatal("a member's new password must not forget the household browser")
			}

			change(t, env)

			st, _, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
				"user_id": env.ownerID, "pin": "4826",
			}, []*http.Cookie{hh})
			if st != http.StatusForbidden || findCookieByName(cookies, auth.SessionCookieName) != nil {
				t.Errorf("owner switch with the old browser cookie = %d, want 403 and no session", st)
			}
			if enrolled(hh) {
				t.Error("the old browser cookie still lists the household profiles")
			}
			if !enrolled(enroll(env.login("owner", "FreshPassword456!"))) {
				t.Error("a browser enrolled after the change is not recognised")
			}
		})
	}
}
