package api

import (
	"fmt"
	"net/http"
	"testing"
)

func TestExtendLeavesNeverExpiringAccountAlone(t *testing.T) {
	env := newSupporterTestEnv(t)
	if _, err := env.srv.db.Main.Exec("UPDATE users SET expires_at = '', renewal_requested_at = '2026-01-01T00:00:00Z', renewal_note = 'paid' WHERE id = ?", env.memberID); err != nil {
		t.Fatal(err)
	}
	extend := func() string {
		t.Helper()
		st, raw, _ := env.doJSON(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/extend", env.memberID), map[string]any{"days": 30}, []*http.Cookie{env.ownerCookie})
		if st != http.StatusOK {
			t.Fatalf("extend = %d %s", st, raw)
		}
		var expires, requested, note string
		if err := env.srv.db.Main.QueryRow("SELECT expires_at, renewal_requested_at, renewal_note FROM users WHERE id = ?", env.memberID).Scan(&expires, &requested, &note); err != nil {
			t.Fatal(err)
		}
		if requested != "" || note != "" {
			t.Errorf("renewal request not cleared: %q %q", requested, note)
		}
		return expires
	}
	if got := extend(); got != "" {
		t.Errorf("a member who never expires got the end date %q", got)
	}
	if _, err := env.srv.db.Main.Exec("UPDATE users SET expires_at = '2099-01-01T00:00:00Z' WHERE id = ?", env.memberID); err != nil {
		t.Fatal(err)
	}
	if got := extend(); got != "2099-01-31T00:00:00Z" {
		t.Errorf("a member with an end date was extended to %q", got)
	}
}

func TestSavingWithoutAnEndDateAnswersTheRenewalRequest(t *testing.T) {
	env := newSupporterTestEnv(t)
	save := func(body map[string]any) string {
		t.Helper()
		if _, err := env.srv.db.Main.Exec("UPDATE users SET renewal_requested_at = '2026-01-01T00:00:00Z', renewal_note = 'paid' WHERE id = ?", env.memberID); err != nil {
			t.Fatal(err)
		}
		if st, raw, _ := env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.memberID), body, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
			t.Fatalf("save %v = %d %s", body, st, raw)
		}
		var note string
		if err := env.srv.db.Main.QueryRow("SELECT renewal_requested_at || renewal_note FROM users WHERE id = ?", env.memberID).Scan(&note); err != nil {
			t.Fatal(err)
		}
		return note
	}
	if got := save(map[string]any{"expires_at": ""}); got != "" {
		t.Errorf("the request is still open after saving no end date: %q", got)
	}
	if got := save(map[string]any{"can_download": true}); got == "" {
		t.Error("a change to something else dropped the request")
	}
	if got := save(map[string]any{"expires_at": "2099-01-01"}); got == "" {
		t.Error("saving an end date dropped the request, which the extend buttons still answer")
	}
}
