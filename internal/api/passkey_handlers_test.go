package api_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
	"github.com/vibarr/vibarr/internal/db"
)

const (
	pkOrigin = "https://media.example.test"
	pkRPID   = "media.example.test"
)

type passkeyAPI struct {
	t       *testing.T
	h       http.Handler
	srv     *api.Server
	authSvc *auth.Service
	dbm     *db.Manager
	owner   *http.Cookie
	member  *http.Cookie
	kid     *http.Cookie
}

func newPasskeyAPI(t *testing.T) *passkeyAPI {
	t.Helper()
	t.Setenv("VIBARR_TRUSTED_ORIGINS", pkOrigin)
	srv, authSvc, dbm, ownerC, memberC, kidC, _ := setupMCPRBACServer(t)
	return &passkeyAPI{t: t, h: srv.Handler(), srv: srv, authSvc: authSvc, dbm: dbm, owner: ownerC, member: memberC, kid: kidC}
}

// do sends a request the way a browser on origin would.
func (p *passkeyAPI) do(method, path, origin string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	p.t.Helper()
	var rdr *strings.Reader
	switch b := body.(type) {
	case nil:
		rdr = strings.NewReader("")
	case string:
		rdr = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rdr = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
		req.Host = strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, req)
	return rec
}

func decodePasskeyBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response %d %q is not JSON: %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func unb64(t *testing.T, v any) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(v.(string))
	if err != nil {
		t.Fatalf("base64url: %v", err)
	}
	return b
}

// register creates a passkey for the session over HTTP and returns the stored description.
func (p *passkeyAPI) register(session *http.Cookie, password, origin, rpID string, a *pt.Authenticator, name string) map[string]any {
	p.t.Helper()
	begin := p.do("POST", "/api/v1/auth/passkeys/register/begin", origin, map[string]string{"password": password}, session)
	if begin.Code != http.StatusOK {
		p.t.Fatalf("register/begin = %d %s", begin.Code, begin.Body.String())
	}
	opts := decodePasskeyBody(p.t, begin)
	pk := opts["publicKey"].(map[string]any)
	a.UserHandle = unb64(p.t, pk["user"].(map[string]any)["id"])
	cred := a.Register(rpID, origin, unb64(p.t, pk["challenge"]))
	finish := p.do("POST", "/api/v1/auth/passkeys/register/finish", origin,
		map[string]any{"ceremony": opts["ceremony"], "name": name, "credential": cred.JSON()}, session)
	if finish.Code != http.StatusCreated {
		p.t.Fatalf("register/finish = %d %s", finish.Code, finish.Body.String())
	}
	return decodePasskeyBody(p.t, finish)
}

// signIn runs a passkey sign-in over HTTP; change may alter the assertion before it is sent.
func (p *passkeyAPI) signIn(origin, rpID string, a *pt.Authenticator, change func(c *pt.Credential)) *httptest.ResponseRecorder {
	p.t.Helper()
	begin := p.do("POST", "/api/v1/auth/passkeys/login/begin", origin, nil)
	if begin.Code != http.StatusOK {
		p.t.Fatalf("login/begin = %d %s", begin.Code, begin.Body.String())
	}
	opts := decodePasskeyBody(p.t, begin)
	cred := a.Assert(rpID, origin, unb64(p.t, opts["publicKey"].(map[string]any)["challenge"]))
	if change != nil {
		change(&cred)
	}
	return p.do("POST", "/api/v1/auth/passkeys/login/finish", origin,
		map[string]any{"ceremony": opts["ceremony"], "credential": cred.JSON()}, cookieNamed(begin, "vibarr_passkey"))
}

func (p *passkeyAPI) events(prefix string) []string {
	p.t.Helper()
	rows, err := p.dbm.Activity.Query("SELECT type || ' ' || level || ' ' || data_json FROM events WHERE type LIKE ? ORDER BY id", prefix+"%")
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		_ = rows.Scan(&line)
		out = append(out, line)
	}
	return out
}

func TestPasskeyRegisterSignInRenameRemoveOverHTTP(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)

	wrong := p.do("POST", "/api/v1/auth/passkeys/register/begin", pkOrigin, map[string]string{"password": "not-the-password"}, p.member)
	if wrong.Code != http.StatusForbidden || decodePasskeyBody(t, wrong)["code"] != "reconfirm_failed" {
		t.Fatalf("register/begin with a wrong password = %d %s, want 403 reconfirm_failed", wrong.Code, wrong.Body.String())
	}
	none := p.do("POST", "/api/v1/auth/passkeys/register/begin", pkOrigin, map[string]string{}, p.member)
	if none.Code != http.StatusForbidden {
		t.Fatalf("register/begin without re-confirming = %d, want 403", none.Code)
	}

	stored := p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Laptop")
	if stored["name"] != "Laptop" || stored["origin"] != pkOrigin || stored["algorithm"] != "ES256" || stored["usable_here"] != true {
		t.Fatalf("stored passkey = %v", stored)
	}
	for _, leaked := range []string{"credential_id", "public_key", "user_handle", base64.RawURLEncoding.EncodeToString(a.CredentialID)} {
		list := p.do("GET", "/api/v1/auth/passkeys?origin="+pkOrigin, "", nil, p.member)
		if strings.Contains(list.Body.String(), leaked) {
			t.Fatalf("passkey list exposes %q: %s", leaked, list.Body.String())
		}
	}
	if list := decodePasskeyBody(t, p.do("GET", "/api/v1/auth/passkeys", "", nil, p.owner)); len(list["items"].([]any)) != 0 {
		t.Fatalf("owner's own list shows another account's passkey: %v", list)
	}

	rec := p.signIn(pkOrigin, pkRPID, a, nil)
	if rec.Code != http.StatusOK || decodePasskeyBody(t, rec)["username"] != "alice" {
		t.Fatalf("passkey sign-in = %d %s", rec.Code, rec.Body.String())
	}
	session := cookieNamed(rec, auth.SessionCookieName)
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("passkey sign-in session cookie = %+v, want the same attributes as password sign-in", session)
	}
	if me := p.do("GET", "/api/v1/auth/me", "", nil, session); me.Code != http.StatusOK || decodePasskeyBody(t, me)["username"] != "alice" {
		t.Fatalf("session from a passkey sign-in = %d %s", me.Code, me.Body.String())
	}

	id := int(stored["id"].(float64))
	path := "/api/v1/auth/passkeys/" + jsonNumber(float64(id))
	if other := p.do("PATCH", path, pkOrigin, map[string]string{"name": "Mine now"}, p.owner); other.Code != http.StatusNotFound {
		t.Fatalf("rename of another account's passkey = %d, want 404", other.Code)
	}
	if other := p.do("DELETE", path, pkOrigin, nil, p.owner); other.Code != http.StatusNotFound {
		t.Fatalf("removal of another account's passkey = %d, want 404", other.Code)
	}
	if ren := p.do("PATCH", path, pkOrigin, map[string]string{"name": "Work laptop"}, p.member); ren.Code != http.StatusOK || decodePasskeyBody(t, ren)["name"] != "Work laptop" {
		t.Fatalf("rename = %d %s", ren.Code, ren.Body.String())
	}
	if del := p.do("DELETE", path, pkOrigin, nil, p.member); del.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", del.Code, del.Body.String())
	}
	if rec := p.signIn(pkOrigin, pkRPID, a, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("sign-in with a removed passkey = %d, want 401", rec.Code)
	}
	if login := p.do("POST", "/api/v1/auth/login", pkOrigin, map[string]string{"username": "alice", "password": "memberpass123"}); login.Code != http.StatusOK {
		t.Fatalf("password sign-in after removing the last passkey = %d", login.Code)
	}

	log := strings.Join(p.events("auth.passkey"), "\n")
	for _, want := range []string{"auth.passkey_added info", "auth.passkey_used info", "auth.passkey_removed info", `"passkey":"Work laptop"`, `"username":"alice"`} {
		if !strings.Contains(log, want) {
			t.Errorf("activity log lacks %q:\n%s", want, log)
		}
	}
	for _, secret := range []string{base64.RawURLEncoding.EncodeToString(a.CredentialID), "public_key", "challenge", "signature"} {
		if strings.Contains(log, secret) {
			t.Errorf("activity log contains %q:\n%s", secret, log)
		}
	}
}

func TestPasskeySignInSkipsTheAuthenticatorCodeButPasswordSignInStillAsksForIt(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.EdDSA)
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Phone")
	if err := p.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE users SET totp_enabled = 1, totp_secret = ? WHERE username = 'alice'", p.dbm.EncryptSecret("users.totp_secret", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pw := p.do("POST", "/api/v1/auth/login", pkOrigin, map[string]string{"username": "alice", "password": "memberpass123"})
	if pw.Code != http.StatusUnauthorized || decodePasskeyBody(t, pw)["requires_2fa"] != true {
		t.Fatalf("password sign-in with two-factor on = %d %s, want the code prompt", pw.Code, pw.Body.String())
	}
	rec := p.signIn(pkOrigin, pkRPID, a, nil)
	if rec.Code != http.StatusOK || cookieNamed(rec, auth.SessionCookieName) == nil {
		t.Fatalf("verified passkey sign-in with two-factor on = %d %s, want a session without a code", rec.Code, rec.Body.String())
	}
	unverified := p.signIn(pkOrigin, pkRPID, a, func(c *pt.Credential) {
		a.Flags = pt.FlagUserPresent
		*c = a.AssertWith(pt.AuthData(pkRPID, a.Flags, 0, nil, nil), c.ClientDataJSON)
	})
	if unverified.Code != http.StatusUnauthorized || cookieNamed(unverified, auth.SessionCookieName) != nil {
		t.Fatalf("passkey sign-in without user verification = %d, want 401 and no session", unverified.Code)
	}
}

func TestPasskeyFailuresLookTheSameWhateverWentWrong(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Key")
	stranger := pt.New(t, pt.ES256)
	stranger.UserHandle = a.UserHandle

	var bodies []string
	attempts := map[string]*httptest.ResponseRecorder{
		"unknown credential": p.signIn(pkOrigin, pkRPID, stranger, nil),
		"bad signature":      p.signIn(pkOrigin, pkRPID, a, func(c *pt.Credential) { c.Signature[len(c.Signature)-1] ^= 1 }),
		"wrong user handle":  p.signIn(pkOrigin, pkRPID, a, func(c *pt.Credential) { c.UserHandle = pt.Random(t, 32) }),
		"wrong relying party": p.signIn(pkOrigin, pkRPID, a, func(c *pt.Credential) {
			*c = a.AssertWith(pt.AuthData("attacker.test", a.Flags, 0, nil, nil), c.ClientDataJSON)
		}),
	}
	for name, rec := range attempts {
		if rec.Code != http.StatusUnauthorized || cookieNamed(rec, auth.SessionCookieName) != nil {
			t.Errorf("%s = %d, want 401 and no session", name, rec.Code)
		}
		bodies = append(bodies, rec.Body.String())
	}
	for _, b := range bodies {
		if b != bodies[0] || !strings.Contains(b, "passkey_failed") {
			t.Fatalf("failure responses differ or lack the uniform code: %q", bodies)
		}
	}

	disabled := true
	var aliceID int64
	_ = p.dbm.Main.QueryRow("SELECT id FROM users WHERE username = 'alice'").Scan(&aliceID)
	if err := p.authSvc.UpdateHouseholdUser(context.Background(), aliceID, auth.UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if rec := p.signIn(pkOrigin, pkRPID, a, nil); rec.Code != http.StatusUnauthorized || rec.Body.String() != bodies[0] {
		t.Fatalf("disabled account = %d %s, want the same 401", rec.Code, rec.Body.String())
	}
}

func TestPasskeyAddressComesFromConfigurationNotFromTheRequest(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	for _, origin := range []string{"https://attacker.test", "http://media.example.test", "https://media.example.test:8443", "http://192.168.1.20:9705", "http://127.0.0.1:9705", "http://localhost:1234"} {
		req := httptest.NewRequest("POST", "/api/v1/auth/passkeys/login/begin", strings.NewReader(""))
		req.Header.Set("Origin", origin)
		req.Host = strings.SplitN(origin, "://", 2)[1]
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		p.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "passkey_unavailable") {
			t.Errorf("login/begin from %s = %d %s, want 400 passkey_unavailable", origin, rec.Code, rec.Body.String())
		}
		req = httptest.NewRequest("POST", "/api/v1/auth/passkeys/register/begin", strings.NewReader(`{"password":"memberpass123"}`))
		req.Header.Set("Origin", origin)
		req.Host = strings.SplitN(origin, "://", 2)[1]
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(p.member)
		rec = httptest.NewRecorder()
		p.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "passkey_unavailable") {
			t.Errorf("register/begin from %s = %d %s, want 400 passkey_unavailable", origin, rec.Code, rec.Body.String())
		}
	}

	// The same machine's http://localhost on the listening port works without any configuration.
	local := p.register(p.owner, "ownerpass123", "http://localhost:9705", "localhost", a, "This Mac")
	if local["rp_id"] != "localhost" || local["origin"] != "http://localhost:9705" {
		t.Fatalf("localhost passkey = %v", local)
	}
	if rec := p.signIn("http://localhost:9705", "localhost", a, nil); rec.Code != http.StatusOK {
		t.Fatalf("localhost passkey sign-in = %d %s", rec.Code, rec.Body.String())
	}
	// A passkey made for localhost is not usable at the public address, and the list says so.
	if rec := p.signIn(pkOrigin, pkRPID, a, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("localhost passkey at the public address = %d, want 401", rec.Code)
	}
	list := decodePasskeyBody(t, p.do("GET", "/api/v1/auth/passkeys?origin="+pkOrigin, "", nil, p.owner))
	item := list["items"].([]any)[0].(map[string]any)
	if item["usable_here"] != false || item["address_trusted"] != true || list["available"] != true {
		t.Fatalf("list at another address = %v", list)
	}
	elsewhere := decodePasskeyBody(t, p.do("GET", "/api/v1/auth/passkeys?origin=http://192.168.1.20:9705", "", nil, p.owner))
	if elsewhere["available"] != false {
		t.Fatalf("list at an IP address reports passkeys as available: %v", elsewhere)
	}

	status := func(origin string) map[string]any {
		return decodePasskeyBody(t, p.do("GET", "/api/v1/auth/passkeys/status?origin="+origin, "", nil))
	}
	if s := status("http://localhost:9705"); s["available"] != true || s["enrolled_here"] != true || s["enrolled"] != true {
		t.Fatalf("status at localhost = %v", s)
	}
	if s := status(pkOrigin); s["available"] != true || s["enrolled_here"] != false || s["enrolled"] != true {
		t.Fatalf("status at the public address = %v", s)
	}
	if s := status("http://192.168.1.20:9705"); s["available"] != false || s["enrolled_here"] != false || s["enrolled"] != true {
		t.Fatalf("status at an IP address = %v", s)
	}

	// Dropping the public address from the trusted origins is reported before it happens.
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, pt.New(t, pt.ES256), "Public")
	t.Setenv("VIBARR_TRUSTED_ORIGINS", "")
	patch := p.do("PATCH", "/api/v1/system/hosting", "http://localhost:9705", map[string]any{"trusted_origins": []string{pkOrigin}, "trusted_proxies": []string{"127.0.0.1/32"}}, p.owner)
	if patch.Code != http.StatusOK {
		t.Fatalf("save hosting = %d %s", patch.Code, patch.Body.String())
	}
	impact := decodePasskeyBody(t, p.do("POST", "/api/v1/auth/passkeys/address-impact", "http://localhost:9705", map[string]any{"trusted_origins": []string{"https://new.example.test"}}, p.owner))
	if impact["passkeys"] != float64(1) || impact["affected"].([]any)[0].(map[string]any)["origin"] != pkOrigin {
		t.Fatalf("address impact = %v, want the one public passkey", impact)
	}
	keep := decodePasskeyBody(t, p.do("POST", "/api/v1/auth/passkeys/address-impact", "http://localhost:9705", map[string]any{"trusted_origins": []string{pkOrigin + ":443"}}, p.owner))
	if keep["passkeys"] != float64(0) {
		t.Fatalf("address impact when the address stays trusted = %v", keep)
	}
}

func TestPasskeyRoutesEnforceRoles(t *testing.T) {
	p := newPasskeyAPI(t)
	stored := p.register(p.member, "memberpass123", pkOrigin, pkRPID, pt.New(t, pt.ES256), "Key")
	one := "/api/v1/auth/passkeys/" + jsonNumber(stored["id"])

	ctx := context.Background()
	gone, err := p.authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{Username: "former", Password: "formerpass123", Role: "member"})
	if err != nil {
		t.Fatal(err)
	}
	goneTok, _ := p.authSvc.CreateSession(ctx, gone.ID)
	disabled := true
	if err := p.authSvc.UpdateHouseholdUser(ctx, gone.ID, auth.UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	disabledC := &http.Cookie{Name: auth.SessionCookieName, Value: goneTok}
	forged := &http.Cookie{Name: auth.SessionCookieName, Value: "forged"}

	account := []struct{ method, path, body string }{
		{"GET", "/api/v1/auth/passkeys", ""},
		{"POST", "/api/v1/auth/passkeys/register/begin", `{"password":"x"}`},
		{"POST", "/api/v1/auth/passkeys/register/finish", `{}`},
		{"PATCH", one, `{"name":"x"}`},
		{"DELETE", one, ""},
	}
	for _, rt := range account {
		for who, c := range map[string]*http.Cookie{"anonymous": nil, "forged session": forged, "disabled account": disabledC} {
			if rec := p.do(rt.method, rt.path, pkOrigin, rt.body, c); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s as %s = %d, want 401", rt.method, rt.path, who, rec.Code)
			}
		}
		if rec := p.do(rt.method, rt.path, pkOrigin, rt.body, p.kid); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "passkeys_not_for_kids") {
			t.Errorf("%s %s as a Kid profile = %d %s, want 403", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
	_, key, err := p.authSvc.CreateAPIKey(ctx, 1, "admin key", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range account {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		req.Header.Set("X-Api-Key", key)
		rec := httptest.NewRecorder()
		p.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "passkeys_need_session") {
			t.Errorf("%s %s with an owner API key = %d %s, want 403", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}

	impact := `{"trusted_origins":[]}`
	for who, want := range map[string]int{"anonymous": 401, "kid": 403, "member": 403, "disabled": 401, "owner": 200} {
		c := map[string]*http.Cookie{"anonymous": nil, "kid": p.kid, "member": p.member, "disabled": disabledC, "owner": p.owner}[who]
		if rec := p.do("POST", "/api/v1/auth/passkeys/address-impact", pkOrigin, impact, c); rec.Code != want {
			t.Errorf("address-impact as %s = %d, want %d", who, rec.Code, want)
		}
	}
	// Member and owner reach their own lists; the public routes need no session.
	for who, c := range map[string]*http.Cookie{"member": p.member, "owner": p.owner} {
		if rec := p.do("GET", "/api/v1/auth/passkeys", pkOrigin, nil, c); rec.Code != http.StatusOK {
			t.Errorf("list as %s = %d, want 200", who, rec.Code)
		}
	}
	if rec := p.do("GET", "/api/v1/auth/passkeys/status?origin="+pkOrigin, "", nil); rec.Code != http.StatusOK {
		t.Errorf("status without a session = %d, want 200", rec.Code)
	}
	if rec := p.do("POST", "/api/v1/auth/passkeys/login/finish", pkOrigin, `{}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "passkey_expired") {
		t.Errorf("login/finish without a challenge = %d %s, want 400 passkey_expired", rec.Code, rec.Body.String())
	}
	// A cross-site page cannot drive the ceremony endpoints.
	req := httptest.NewRequest("POST", "/api/v1/auth/passkeys/login/begin", strings.NewReader(""))
	req.Header.Set("Origin", "https://attacker.test")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Host = pkRPID
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site login/begin = %d, want 403", rec.Code)
	}
}

func TestPasskeyFailedAttemptsAreRateLimitedLikePasswordAttempts(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Key")
	stranger := pt.New(t, pt.ES256)
	stranger.UserHandle = a.UserHandle

	for i := 0; i < 10; i++ {
		if rec := p.signIn(pkOrigin, pkRPID, stranger, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failed attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	locked := p.signIn(pkOrigin, pkRPID, stranger, nil)
	if locked.Code != http.StatusTooManyRequests || locked.Header().Get("Retry-After") == "" {
		t.Fatalf("11th failed attempt = %d, want 429 with Retry-After", locked.Code)
	}
	// The lock is the shared sign-in lock: the real passkey and the password are held back too.
	if rec := p.signIn(pkOrigin, pkRPID, a, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("valid passkey from the locked address = %d, want 429", rec.Code)
	}
	if rec := p.do("POST", "/api/v1/auth/login", pkOrigin, map[string]string{"username": "alice", "password": "memberpass123"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("password sign-in from the locked address = %d, want 429", rec.Code)
	}
}

func TestPasskeyCounterAnomalyIsLoggedForTheOwner(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	a.SignCount = 20
	stored := p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Security key")
	a.SignCount = 4
	rec := p.signIn(pkOrigin, pkRPID, a, nil)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "passkey_failed") || strings.Contains(rec.Body.String(), "counter") {
		t.Fatalf("sign-in with a counter going backwards = %d %s, want the uniform 401", rec.Code, rec.Body.String())
	}
	log := strings.Join(p.events("auth.passkey_blocked"), "\n")
	if !strings.Contains(log, "auth.passkey_blocked warn") || !strings.Contains(log, `"username":"alice"`) || !strings.Contains(log, "may have been copied") {
		t.Fatalf("counter anomaly not logged as a warning:\n%s", log)
	}
	list := decodePasskeyBody(t, p.do("GET", "/api/v1/auth/passkeys?origin="+pkOrigin, "", nil, p.member))
	item := list["items"].([]any)[0].(map[string]any)
	if item["clone_warning"] != true || item["usable_here"] != false || item["id"] != stored["id"] {
		t.Fatalf("flagged passkey in the list = %v", item)
	}
}

func TestPasskeyRequestBodiesAreCapped(t *testing.T) {
	p := newPasskeyAPI(t)
	big := `{"ceremony":"x","credential":{"id":"` + strings.Repeat("A", 20<<10) + `"}}`
	if rec := p.do("POST", "/api/v1/auth/passkeys/login/finish", pkOrigin, big); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid JSON") {
		t.Fatalf("oversized login/finish = %d %s, want 400 before any processing", rec.Code, rec.Body.String())
	}
	big = `{"ceremony":"x","name":"n","credential":{"id":"` + strings.Repeat("A", 70<<10) + `"}}`
	if rec := p.do("POST", "/api/v1/auth/passkeys/register/finish", pkOrigin, big, p.member); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid JSON") {
		t.Fatalf("oversized register/finish = %d %s, want 400 before any processing", rec.Code, rec.Body.String())
	}
}
