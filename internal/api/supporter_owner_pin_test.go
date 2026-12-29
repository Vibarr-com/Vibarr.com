package api

import (
	"net/http"
	"testing"
	"time"
)

func TestOwnerPINIsRemovedAfterRepeatedWrongGuesses(t *testing.T) {
	env := newSupporterTestEnv(t)
	st, _, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("enroll = %d", st)
	}
	hh := findCookieByName(cookies, HouseholdEnrollCookieName)
	if hh == nil {
		t.Fatal("missing household cookie")
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "7391", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
		t.Fatalf("set owner PIN = %d", st)
	}

	now := time.Now()
	prev := householdPINLimiter.nowFunc
	householdPINLimiter.nowFunc = func() time.Time { return now }
	t.Cleanup(func() { householdPINLimiter.nowFunc = prev })

	for i := 0; i < ownerPINMaxFailures; i++ {
		st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
			"user_id": env.ownerID, "pin": "0000",
		}, []*http.Cookie{hh})
		if st == http.StatusTooManyRequests {
			now = now.Add(16 * time.Minute)
			i--
			continue
		}
		if st != http.StatusUnauthorized {
			t.Fatalf("wrong PIN try %d = %d, want 401", i+1, st)
		}
	}
	now = now.Add(16 * time.Minute)

	var pinHash string
	if err := env.srv.db.Main.QueryRow("SELECT pin_hash FROM users WHERE id = ?", env.ownerID).Scan(&pinHash); err != nil {
		t.Fatal(err)
	}
	if pinHash != "" {
		t.Fatal("owner PIN is still set after repeated wrong guesses")
	}
	st, _, swCookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID, "pin": "7391",
	}, []*http.Cookie{hh})
	if st != http.StatusForbidden {
		t.Fatalf("switch with the old PIN = %d, want 403", st)
	}
	if c := findCookieByName(swCookies, "vibarr_session"); c != nil && c.Value != "" {
		t.Fatal("a session was issued after the PIN was removed")
	}

	var events int
	if err := env.srv.db.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'auth.owner_pin_removed'").Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("owner_pin_removed events = %d, want 1", events)
	}
}

func TestOwnerPINFailureCountResetsOnCorrectPIN(t *testing.T) {
	env := newSupporterTestEnv(t)
	_, _, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie})
	hh := findCookieByName(cookies, HouseholdEnrollCookieName)
	if hh == nil {
		t.Fatal("missing household cookie")
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "7391", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
		t.Fatalf("set owner PIN = %d", st)
	}
	now := time.Now()
	prev := householdPINLimiter.nowFunc
	householdPINLimiter.nowFunc = func() time.Time { return now }
	t.Cleanup(func() { householdPINLimiter.nowFunc = prev })

	for visit := 0; visit < 4; visit++ {
		for i := 0; i < 3; i++ {
			if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
				"user_id": env.ownerID, "pin": "0000",
			}, []*http.Cookie{hh}); st != http.StatusUnauthorized {
				t.Fatalf("wrong PIN = %d, want 401", st)
			}
		}
		if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
			"user_id": env.ownerID, "pin": "7391",
		}, []*http.Cookie{hh}); st != http.StatusOK {
			t.Fatalf("visit %d: correct PIN = %d, want 200", visit, st)
		}
		now = now.Add(16 * time.Minute)
	}
}
