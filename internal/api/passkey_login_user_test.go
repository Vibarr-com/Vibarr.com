package api_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
)

// A passkey sign-in describes the account exactly as the session it opens does.
func TestPasskeySignInAnswersWithTheSameAccountDetailsAsTheSession(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Laptop")

	rec := p.signIn(pkOrigin, pkRPID, a, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("passkey sign-in = %d %s", rec.Code, rec.Body.String())
	}
	signedIn := decodePasskeyBody(t, rec)
	me := decodePasskeyBody(t, p.do("GET", "/api/v1/auth/me", "", nil, cookieNamed(rec, auth.SessionCookieName)))
	if !reflect.DeepEqual(signedIn, me) {
		t.Fatalf("passkey sign-in answered\n%v\nbut the session says\n%v", signedIn, me)
	}
	if signedIn["weekly_quota"] != float64(3) || signedIn["max_rating"] != "PG-13" {
		t.Fatalf("member signed in with a passkey: weekly_quota = %v, max_rating = %v, want 3 and PG-13", signedIn["weekly_quota"], signedIn["max_rating"])
	}
}
