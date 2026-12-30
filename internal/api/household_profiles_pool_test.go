package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// Requests that hold one read connection while waiting for a second can block each other for good.
func TestHouseholdProfilesNeedOnlyOneReadConnection(t *testing.T) {
	env := newSupporterTestEnv(t)
	st, body, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("enroll = %d %s", st, body)
	}
	enrolled := findCookieByName(cookies, HouseholdEnrollCookieName)
	if enrolled == nil {
		t.Fatal("no enrolled-browser cookie")
	}
	if env.srv.db.MainRO == nil {
		t.Fatal("the test database has no read pool")
	}
	env.srv.db.MainRO.SetMaxOpenConns(1)

	client := &http.Client{Timeout: 3 * time.Second}
	get := func(path string, cookie *http.Cookie) []byte {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(cookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s with one read connection: %v", path, err)
		}
		defer resp.Body.Close()
		var raw json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %v", path, resp.StatusCode, err)
		}
		return raw
	}

	var out struct {
		Profiles []HouseholdProfile `json:"profiles"`
	}
	if err := json.Unmarshal(get("/api/v1/auth/household/profiles", enrolled), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Profiles) != 3 {
		t.Fatalf("profiles = %+v, want owner, member and kid", out.Profiles)
	}
	for _, p := range out.Profiles {
		if p.Role == "member" && !p.RequiresFullLogin {
			t.Error("a member without a PIN must sign in fully while a kid profile exists")
		}
	}
}
