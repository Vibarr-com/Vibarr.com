package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
	"github.com/vibarr/vibarr/internal/db"
)

var testPasskeyRP = PasskeyRelyingParty{ID: testPasskeyRPID, Origin: testPasskeyOrigin}

func anyPasskeyOrigin(string) bool { return true }

type passkeyFixture struct {
	t      *testing.T
	ctx    context.Context
	svc    *Service
	dbm    *db.Manager
	owner  *User
	member *User
	kid    *User
	tokens map[int64]string
}

func newPasskeyFixture(t *testing.T) *passkeyFixture {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	f := &passkeyFixture{t: t, ctx: context.Background(), svc: NewService(dbm, 168), dbm: dbm, tokens: map[int64]string{}}
	if f.owner, err = f.svc.CreateOwner(f.ctx, "owner", "owner-password-1"); err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	f.member = f.addUser("alice", "member")
	f.kid = f.addUser("kiddo", "kid")
	return f
}

func (f *passkeyFixture) addUser(name, role string) *User {
	f.t.Helper()
	h, err := f.svc.CreateHouseholdUser(f.ctx, CreateUserInput{Username: name, Password: name + "-password-1", Role: role})
	if err != nil {
		f.t.Fatalf("CreateHouseholdUser %s: %v", name, err)
	}
	return &User{ID: h.ID, Username: h.Username, Role: h.Role, AuthMethod: "session", Scopes: ScopesForRole(h.Role)}
}

// session returns a signed-in session token for the user, creating it on first use.
func (f *passkeyFixture) session(u *User) string {
	f.t.Helper()
	if tok, ok := f.tokens[u.ID]; ok {
		return tok
	}
	tok, err := f.svc.CreateSession(f.ctx, u.ID)
	if err != nil {
		f.t.Fatalf("CreateSession: %v", err)
	}
	f.tokens[u.ID] = tok
	return tok
}

func passkeyResponse(t testing.TB, cred pt.Credential) PasskeyCredentialResponse {
	t.Helper()
	raw, _ := json.Marshal(cred.JSON())
	var resp PasskeyCredentialResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("credential JSON: %v", err)
	}
	return resp
}

func fromB64URL(t testing.TB, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64url %q: %v", s, err)
	}
	return b
}

// register runs a complete registration for the user at rp with the given authenticator.
func (f *passkeyFixture) register(u *User, a *pt.Authenticator, rp PasskeyRelyingParty, name string) (Passkey, error) {
	f.t.Helper()
	opts, err := f.svc.BeginPasskeyRegistration(f.ctx, u, f.session(u), rp)
	if err != nil {
		return Passkey{}, err
	}
	a.UserHandle = fromB64URL(f.t, opts.PublicKey.User.ID)
	cred := a.Register(rp.ID, rp.Origin, fromB64URL(f.t, opts.PublicKey.Challenge))
	return f.svc.FinishPasskeyRegistration(f.ctx, u, f.session(u), opts.Ceremony, name, anyPasskeyOrigin, passkeyResponse(f.t, cred))
}

func (f *passkeyFixture) mustRegister(u *User, a *pt.Authenticator, name string) Passkey {
	f.t.Helper()
	pk, err := f.register(u, a, testPasskeyRP, name)
	if err != nil {
		f.t.Fatalf("register %q for %s: %v", name, u.Username, err)
	}
	return pk
}

// signIn runs a complete passkey sign-in at rp from a browser holding browserSecret.
func (f *passkeyFixture) signIn(a *pt.Authenticator, rp PasskeyRelyingParty) (*PasskeyLogin, error) {
	f.t.Helper()
	opts, err := f.svc.BeginPasskeyLogin("192.0.2.1", "browser-secret", rp)
	if err != nil {
		f.t.Fatalf("BeginPasskeyLogin: %v", err)
	}
	cred := a.Assert(rp.ID, rp.Origin, fromB64URL(f.t, opts.PublicKey.Challenge))
	return f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-secret", anyPasskeyOrigin, passkeyResponse(f.t, cred))
}

func TestPasskeyRegisterThenSignInWithoutNamingTheAccount(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		f := newPasskeyFixture(t)
		a := pt.New(t, alg)
		a.SignCount = 3
		pk := f.mustRegister(f.member, a, "  Laptop\x00  ")
		if pk.Name != "Laptop" || pk.RPID != testPasskeyRPID || pk.Origin != testPasskeyOrigin || pk.Algorithm != PasskeyAlgorithmName(alg) ||
			pk.UserID != f.member.ID || pk.CreatedAt == "" || pk.LastUsedAt != "" {
			t.Fatalf("stored passkey = %+v", pk)
		}

		a.SignCount = 4
		login, err := f.signIn(a, testPasskeyRP)
		if err != nil {
			t.Fatalf("passkey sign-in: %v", err)
		}
		if login.User.ID != f.member.ID || login.User.Username != "alice" || login.User.Role != "member" || login.User.AuthMethod != "session" || login.Passkey.ID != pk.ID {
			t.Fatalf("signed in as %+v with %+v", login.User, login.Passkey)
		}
		list, err := f.svc.ListPasskeys(f.ctx, f.member.ID)
		if err != nil || len(list) != 1 || list[0].LastUsedAt == "" {
			t.Fatalf("after sign-in list = %+v err=%v, want last-used time", list, err)
		}
		var count int64
		_ = f.dbm.Main.QueryRow("SELECT sign_count FROM passkeys WHERE id = ?", pk.ID).Scan(&count)
		if count != 4 {
			t.Fatalf("stored counter = %d, want 4", count)
		}
		if other, _ := f.svc.ListPasskeys(f.ctx, f.owner.ID); len(other) != 0 {
			t.Fatalf("owner sees the member's passkeys: %+v", other)
		}
	})
}

func TestPasskeyOptionsAskForVerifiedDiscoverableCredentialsWithoutAttestation(t *testing.T) {
	f := newPasskeyFixture(t)
	opts, err := f.svc.BeginPasskeyRegistration(f.ctx, f.owner, f.session(f.owner), testPasskeyRP)
	if err != nil {
		t.Fatalf("BeginPasskeyRegistration: %v", err)
	}
	pk := opts.PublicKey
	if pk.Attestation != "none" || pk.AuthenticatorSelection.ResidentKey != "required" || !pk.AuthenticatorSelection.RequireResidentKey ||
		pk.AuthenticatorSelection.UserVerification != "required" || pk.RP.ID != testPasskeyRPID || pk.User.Name != "owner" {
		t.Fatalf("creation options = %+v", pk)
	}
	var algs []int64
	for _, p := range pk.PubKeyCredParams {
		algs = append(algs, p.Alg)
	}
	if fmt.Sprint(algs) != "[-7 -8 -257]" {
		t.Fatalf("offered algorithms = %v, want ES256, EdDSA, RS256", algs)
	}
	if n := len(fromB64URL(t, pk.Challenge)); n < 32 {
		t.Fatalf("registration challenge is %d bytes, want at least 32", n)
	}
	if handle := fromB64URL(t, pk.User.ID); len(handle) != 32 || bytes.Contains(handle, []byte("owner")) {
		t.Fatalf("user handle = %x, want 32 random bytes", handle)
	}

	req, err := f.svc.BeginPasskeyLogin("192.0.2.1", "browser-secret", testPasskeyRP)
	if err != nil {
		t.Fatalf("BeginPasskeyLogin: %v", err)
	}
	if req.PublicKey.UserVerification != "required" || req.PublicKey.RPID != testPasskeyRPID || len(req.PublicKey.AllowCredentials) != 0 {
		t.Fatalf("request options = %+v", req.PublicKey)
	}
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		again, _ := f.svc.BeginPasskeyLogin(fmt.Sprintf("192.0.2.%d", i), "browser-secret", testPasskeyRP)
		if n := len(fromB64URL(t, again.PublicKey.Challenge)); n < 32 {
			t.Fatalf("sign-in challenge is %d bytes, want at least 32", n)
		}
		if seen[again.PublicKey.Challenge] || seen[again.Ceremony] {
			t.Fatalf("challenge or ceremony ID repeated")
		}
		seen[again.PublicKey.Challenge], seen[again.Ceremony] = true, true
	}
}

func TestPasskeyChallengeIsSingleUseShortLivedAndBoundToItsBrowser(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	f.mustRegister(f.member, a, "Phone")
	begin := func(secret string) *PasskeyRequestOptions {
		opts, err := f.svc.BeginPasskeyLogin("192.0.2.1", secret, testPasskeyRP)
		if err != nil {
			t.Fatalf("BeginPasskeyLogin: %v", err)
		}
		return opts
	}
	answer := func(opts *PasskeyRequestOptions) PasskeyCredentialResponse {
		return passkeyResponse(t, a.Assert(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
	}

	opts := begin("browser-one")
	resp := answer(opts)
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-one", anyPasskeyOrigin, resp); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-one", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("replay of a used challenge: err = %v, want %v", err, ErrPasskeyCeremony)
	}

	opts = begin("browser-one")
	bad := answer(opts)
	bad.Response.Signature = bad.Response.Signature[:10]
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-one", anyPasskeyOrigin, bad); err == nil {
		t.Fatalf("bad signature accepted")
	}
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-one", anyPasskeyOrigin, answer(opts)); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("challenge still usable after a failed attempt: err = %v", err)
	}

	opts = begin("browser-one")
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-two", anyPasskeyOrigin, answer(opts)); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("challenge used from another browser: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	opts = begin("browser-one")
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "", anyPasskeyOrigin, answer(opts)); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("challenge used without the browser secret: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, "no-such-ceremony", "browser-one", anyPasskeyOrigin, answer(opts)); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("unknown ceremony: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	if _, err := f.svc.BeginPasskeyLogin("192.0.2.1", "", testPasskeyRP); err == nil {
		t.Fatalf("challenge issued without a browser secret")
	}

	now := time.Now()
	f.svc.passkeyCeremonies.nowFunc = func() time.Time { return now }
	opts = begin("browser-one")
	now = now.Add(PasskeyCeremonyTTL - time.Second)
	fresh := begin("browser-one")
	now = now.Add(time.Second)
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-one", anyPasskeyOrigin, answer(opts)); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("expired challenge: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, fresh.Ceremony, "browser-one", anyPasskeyOrigin, answer(fresh)); err != nil {
		t.Fatalf("challenge one second inside its lifetime refused: %v", err)
	}
	if PasskeyCeremonyTTL > 10*time.Minute {
		t.Fatalf("challenge lifetime %v is not short", PasskeyCeremonyTTL)
	}
}

func TestPasskeyRegistrationChallengeBelongsToOneAccountSessionAndPurpose(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	begin := func() (*PasskeyCreationOptions, PasskeyCredentialResponse) {
		opts, err := f.svc.BeginPasskeyRegistration(f.ctx, f.member, f.session(f.member), testPasskeyRP)
		if err != nil {
			t.Fatalf("BeginPasskeyRegistration: %v", err)
		}
		return opts, passkeyResponse(t, a.Register(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
	}

	opts, resp := begin()
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.owner, f.session(f.owner), opts.Ceremony, "x", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("another account finishing the ceremony: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	opts, resp = begin()
	otherSession, _ := f.svc.CreateSession(f.ctx, f.member.ID)
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, otherSession, opts.Ceremony, "x", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("another session of the same account finishing the ceremony: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	opts, resp = begin()
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, f.session(f.member), anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("registration challenge used to sign in: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	login, _ := f.svc.BeginPasskeyLogin("192.0.2.1", f.session(f.member), testPasskeyRP)
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), login.Ceremony, "x", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("sign-in challenge used to register: err = %v, want %v", err, ErrPasskeyCeremony)
	}
	opts, resp = begin()
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), opts.Ceremony, "x", func(string) bool { return false }, resp); !errors.Is(err, ErrPasskeyOrigin) {
		t.Fatalf("address removed while the prompt was open: err = %v, want %v", err, ErrPasskeyOrigin)
	}
	opts, resp = begin()
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), opts.Ceremony, "x", anyPasskeyOrigin, resp); err != nil {
		t.Fatalf("legitimate finish refused: %v", err)
	}
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), opts.Ceremony, "x", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("registration challenge replayed: err = %v, want %v", err, ErrPasskeyCeremony)
	}
}

func TestPasskeyChallengeStoreNeverGrowsPastItsCaps(t *testing.T) {
	var st passkeyCeremonyStore
	now := time.Now()
	st.nowFunc = func() time.Time { return now }
	size := func() int {
		st.mu.Lock()
		defer st.mu.Unlock()
		return len(st.entries)
	}

	var first, last string
	for i := 0; i < maxPasskeyCeremonies; i++ {
		id, _, err := st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: fmt.Sprintf("client-%d", i)})
		if err != nil {
			t.Fatalf("issue %d: %v", i, err)
		}
		if i == 0 {
			first = id
		}
		last = id
	}
	// Once full, additional distinct clients must be rejected with ErrPasskeyBusy rather than evicting earlier users.
	for i := 0; i < 10; i++ {
		if _, _, err := st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: fmt.Sprintf("overflow-%d", i)}); !errors.Is(err, ErrPasskeyBusy) {
			t.Fatalf("overflow issue %d: err = %v, want %v", i, err, ErrPasskeyBusy)
		}
	}
	if n := size(); n != maxPasskeyCeremonies {
		t.Fatalf("store holds %d challenges after cap reached, want %d", n, maxPasskeyCeremonies)
	}
	if _, err := st.take(first, passkeyPurposeLogin, "b"); err != nil {
		t.Fatalf("oldest challenge should survive an overflow flood: %v", err)
	}
	if _, err := st.take(last, passkeyPurposeLogin, "b"); err != nil {
		t.Fatalf("newest challenge should remain valid: %v", err)
	}

	now = now.Add(PasskeyCeremonyTTL)
	var mine []string
	for i := 0; i < maxPasskeyCeremoniesPerClient+5; i++ {
		id, _, _ := st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: "one-client"})
		mine = append(mine, id)
	}
	if n := size(); n != maxPasskeyCeremoniesPerClient {
		t.Fatalf("store holds %d challenges for one client (expired ones swept), cap is %d", n, maxPasskeyCeremoniesPerClient)
	}
	if _, err := st.take(mine[0], passkeyPurposeLogin, "b"); !errors.Is(err, ErrPasskeyCeremony) {
		t.Fatalf("a client's oldest challenge survived its own flood")
	}
	if _, err := st.take(mine[len(mine)-1], passkeyPurposeLogin, "b"); err != nil {
		t.Fatalf("a client's newest challenge was evicted: %v", err)
	}
	// One client flooding does not push out another client's challenge.
	other, _, _ := st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: "other-client"})
	for i := 0; i < 100; i++ {
		_, _, _ = st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: "one-client"})
	}
	if _, err := st.take(other, passkeyPurposeLogin, "b"); err != nil {
		t.Fatalf("another client's challenge was evicted by a flood: %v", err)
	}
}

func TestPasskeyCredentialIDIsUniqueAcrossAllAccounts(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	f.mustRegister(f.member, a, "Key")
	if _, err := f.register(f.owner, a, testPasskeyRP, "Same key"); !errors.Is(err, ErrPasskeyDuplicate) {
		t.Fatalf("second account registering the same credential: err = %v, want %v", err, ErrPasskeyDuplicate)
	}
	if _, err := f.register(f.member, a, testPasskeyRP, "Again"); !errors.Is(err, ErrPasskeyDuplicate) {
		t.Fatalf("same account registering the same credential twice: err = %v, want %v", err, ErrPasskeyDuplicate)
	}
	// Even at another address the credential ID stays taken.
	elsewhere := PasskeyRelyingParty{ID: "localhost", Origin: "http://localhost:9705"}
	if _, err := f.register(f.owner, a, elsewhere, "Elsewhere"); !errors.Is(err, ErrPasskeyDuplicate) {
		t.Fatalf("same credential at another address: err = %v, want %v", err, ErrPasskeyDuplicate)
	}
	var n int
	_ = f.dbm.Main.QueryRow("SELECT COUNT(*) FROM passkeys").Scan(&n)
	if n != 1 {
		t.Fatalf("%d passkeys stored, want 1", n)
	}
}

func TestPasskeyExcludeListCoversTheAccountsPasskeysAtThatAddressOnly(t *testing.T) {
	f := newPasskeyFixture(t)
	here, elsewhere := pt.New(t, pt.ES256), pt.New(t, pt.EdDSA)
	theirs := pt.New(t, pt.ES256)
	f.mustRegister(f.member, here, "Here")
	if _, err := f.register(f.member, elsewhere, PasskeyRelyingParty{ID: "localhost", Origin: "http://localhost:9705"}, "Elsewhere"); err != nil {
		t.Fatalf("register elsewhere: %v", err)
	}
	f.mustRegister(f.owner, theirs, "Owner's")

	opts, err := f.svc.BeginPasskeyRegistration(f.ctx, f.member, f.session(f.member), testPasskeyRP)
	if err != nil {
		t.Fatalf("BeginPasskeyRegistration: %v", err)
	}
	ex := opts.PublicKey.ExcludeCredentials
	if len(ex) != 1 || ex[0].Type != "public-key" || !bytes.Equal(fromB64URL(t, ex[0].ID), here.CredentialID) {
		t.Fatalf("exclude list = %+v, want only the member's passkey at this address", ex)
	}
}

func TestPasskeyUserHandleIsStableAndMustMatchAtSignIn(t *testing.T) {
	f := newPasskeyFixture(t)
	a, b := pt.New(t, pt.ES256), pt.New(t, pt.ES256)
	ownerKey := pt.New(t, pt.ES256)
	first := f.mustRegister(f.member, a, "A")
	f.mustRegister(f.member, b, "B")
	f.mustRegister(f.owner, ownerKey, "O")
	if !bytes.Equal(a.UserHandle, b.UserHandle) || bytes.Equal(a.UserHandle, ownerKey.UserHandle) {
		t.Fatalf("user handles: member %x / %x, owner %x", a.UserHandle, b.UserHandle, ownerKey.UserHandle)
	}

	memberHandle := a.UserHandle
	a.UserHandle = nil
	if _, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyUserHandle) {
		t.Fatalf("sign-in without a user handle: err = %v, want %v", err, errPasskeyUserHandle)
	}
	a.UserHandle = ownerKey.UserHandle
	if _, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyUserHandle) {
		t.Fatalf("sign-in naming another account's handle: err = %v, want %v", err, errPasskeyUserHandle)
	}
	a.UserHandle = memberHandle
	if login, err := f.signIn(a, testPasskeyRP); err != nil || login.User.ID != f.member.ID {
		t.Fatalf("sign-in with the right handle: %v", err)
	}

	// Removing every passkey keeps the handle, so a new passkey replaces the old one on the
	// authenticator instead of sitting next to it.
	if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, first.ID); err != nil {
		t.Fatalf("DeletePasskey: %v", err)
	}
	list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID)
	for _, pk := range list {
		if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, pk.ID); err != nil {
			t.Fatalf("DeletePasskey: %v", err)
		}
	}
	c := pt.New(t, pt.ES256)
	f.mustRegister(f.member, c, "C")
	if !bytes.Equal(c.UserHandle, memberHandle) {
		t.Fatalf("user handle changed after removing all passkeys")
	}
}

func TestPasskeySignInRefusedForUnknownDisabledDeletedAndKidAccounts(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	f.mustRegister(f.member, a, "Key")

	stranger := pt.New(t, pt.ES256)
	stranger.UserHandle = a.UserHandle
	if login, err := f.signIn(stranger, testPasskeyRP); !errors.Is(err, errPasskeyUnknown) || login != nil {
		t.Fatalf("unregistered credential: login=%v err=%v, want %v", login, err, errPasskeyUnknown)
	}

	disabled := true
	if err := f.svc.UpdateHouseholdUser(f.ctx, f.member.ID, UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if login, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyAccountClosed) || login != nil {
		t.Fatalf("disabled account: login=%v err=%v, want %v", login, err, errPasskeyAccountClosed)
	}
	enabled := false
	_ = f.svc.UpdateHouseholdUser(f.ctx, f.member.ID, UpdateUserInput{Disabled: &enabled})
	if _, err := f.signIn(a, testPasskeyRP); err != nil {
		t.Fatalf("re-enabled account: %v", err)
	}

	kidRole := "kid"
	if err := f.svc.UpdateHouseholdUser(f.ctx, f.member.ID, UpdateUserInput{Role: &kidRole}); err != nil {
		t.Fatalf("demote: %v", err)
	}
	if _, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyAccountClosed) {
		t.Fatalf("account turned into a Kid profile: err = %v, want %v", err, errPasskeyAccountClosed)
	}

	if err := f.svc.DeleteHouseholdUser(f.ctx, f.member.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyUnknown) {
		t.Fatalf("deleted account: err = %v, want %v", err, errPasskeyUnknown)
	}
	var passkeys, handles int
	_ = f.dbm.Main.QueryRow("SELECT (SELECT COUNT(*) FROM passkeys), (SELECT COUNT(*) FROM passkey_users)").Scan(&passkeys, &handles)
	if passkeys != 0 || handles != 0 {
		t.Fatalf("after deleting the account %d passkeys and %d handles remain", passkeys, handles)
	}
}

func TestPasskeyCounterGoingBackwardsBlocksAndFlagsThePasskey(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		f := newPasskeyFixture(t)
		a := pt.New(t, alg)
		a.SignCount = 10
		pk := f.mustRegister(f.member, a, "Security key")
		a.SignCount = 11
		if _, err := f.signIn(a, testPasskeyRP); err != nil {
			t.Fatalf("counter 10 -> 11: %v", err)
		}

		a.SignCount = 7
		login, err := f.signIn(a, testPasskeyRP)
		if !errors.Is(err, ErrPasskeyCounter) {
			t.Fatalf("counter 11 -> 7: err = %v, want %v", err, ErrPasskeyCounter)
		}
		if login == nil || login.Passkey.ID != pk.ID || login.User.Username != "alice" || !login.Passkey.CloneWarning {
			t.Fatalf("counter anomaly does not name the passkey: %+v", login)
		}
		list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID)
		if len(list) != 1 || !list[0].CloneWarning {
			t.Fatalf("passkey not flagged: %+v", list)
		}
		var count int64
		_ = f.dbm.Main.QueryRow("SELECT sign_count FROM passkeys WHERE id = ?", pk.ID).Scan(&count)
		if count != 11 {
			t.Fatalf("stored counter moved to %d on a refused sign-in", count)
		}

		a.SignCount = 50
		if _, err := f.signIn(a, testPasskeyRP); !errors.Is(err, errPasskeyFlagged) {
			t.Fatalf("flagged passkey with a higher counter: err = %v, want %v", err, errPasskeyFlagged)
		}

		// The account is not locked out: the passkey can be removed and a new one added.
		if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, pk.ID); err != nil {
			t.Fatalf("remove flagged passkey: %v", err)
		}
		fresh := pt.New(t, alg)
		f.mustRegister(f.member, fresh, "Replacement")
		if _, err := f.signIn(fresh, testPasskeyRP); err != nil {
			t.Fatalf("replacement passkey: %v", err)
		}
	})
}

func TestPasskeyWithZeroCounterKeepsWorking(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	a.Flags |= pt.FlagBackupEligible | pt.FlagBackedUp
	pk := f.mustRegister(f.member, a, "Synced")
	if !pk.BackupEligible || !pk.BackedUp {
		t.Fatalf("backup flags not recorded: %+v", pk)
	}
	for i := 0; i < 3; i++ {
		if _, err := f.signIn(a, testPasskeyRP); err != nil {
			t.Fatalf("zero-counter sign-in %d: %v", i+1, err)
		}
	}
	a.Flags &^= pt.FlagBackedUp
	if _, err := f.signIn(a, testPasskeyRP); err != nil {
		t.Fatalf("sign-in after backup state changed: %v", err)
	}
	list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID)
	if list[0].BackedUp || !list[0].BackupEligible || list[0].CloneWarning {
		t.Fatalf("after backup state change: %+v", list[0])
	}
}

func TestPasskeyOnlyWorksAtTheAddressItWasCreatedAt(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	f.mustRegister(f.member, a, "Key")

	elsewhere := PasskeyRelyingParty{ID: "other.example.test", Origin: "https://other.example.test"}
	if _, err := f.signIn(a, elsewhere); !errors.Is(err, ErrPasskeyRelyingParty) {
		t.Fatalf("passkey used at another configured address: err = %v, want %v", err, ErrPasskeyRelyingParty)
	}

	opts, _ := f.svc.BeginPasskeyLogin("192.0.2.1", "browser-secret", testPasskeyRP)
	resp := passkeyResponse(t, a.Assert(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-secret", func(string) bool { return false }, resp); !errors.Is(err, ErrPasskeyOrigin) {
		t.Fatalf("address no longer trusted: err = %v, want %v", err, ErrPasskeyOrigin)
	}
	if _, err := f.signIn(a, testPasskeyRP); err != nil {
		t.Fatalf("passkey at its own address: %v", err)
	}

	here, anywhere, err := f.svc.PasskeyPresence(f.ctx, "other.example.test")
	if err != nil || here || !anywhere {
		t.Fatalf("presence at another address = %v/%v err=%v, want false/true", here, anywhere, err)
	}
	origins, _ := f.svc.PasskeyOrigins(f.ctx)
	if len(origins) != 1 || origins[0].Origin != testPasskeyOrigin || origins[0].Count != 1 {
		t.Fatalf("origins = %+v", origins)
	}
}

func TestPasskeyMalformedResponsesAreRefused(t *testing.T) {
	f := newPasskeyFixture(t)
	a := pt.New(t, pt.ES256)
	f.mustRegister(f.member, a, "Key")
	cases := map[string]func(r *PasskeyCredentialResponse){
		"wrong credential type":            func(r *PasskeyCredentialResponse) { r.Type = "password" },
		"id and rawId disagree":            func(r *PasskeyCredentialResponse) { r.ID = base64.RawURLEncoding.EncodeToString(pt.Random(t, 32)) },
		"credential ID not base64url":      func(r *PasskeyCredentialResponse) { r.RawID = "***"; r.ID = "***" },
		"credential ID with padding":       func(r *PasskeyCredentialResponse) { r.RawID += "="; r.ID += "=" },
		"credential ID too short":          func(r *PasskeyCredentialResponse) { r.RawID = "AAAA"; r.ID = "AAAA" },
		"credential ID too long":           func(r *PasskeyCredentialResponse) { r.RawID = strings.Repeat("A", 1400); r.ID = r.RawID },
		"client data too long":             func(r *PasskeyCredentialResponse) { r.Response.ClientDataJSON = strings.Repeat("A", 6000) },
		"authenticator data too long":      func(r *PasskeyCredentialResponse) { r.Response.AuthenticatorData = strings.Repeat("A", 2000) },
		"signature too long":               func(r *PasskeyCredentialResponse) { r.Response.Signature = strings.Repeat("A", 2000) },
		"user handle too long":             func(r *PasskeyCredentialResponse) { r.Response.UserHandle = strings.Repeat("A", 100) },
		"signature not base64url":          func(r *PasskeyCredentialResponse) { r.Response.Signature = "+/+/" },
		"authenticator data missing":       func(r *PasskeyCredentialResponse) { r.Response.AuthenticatorData = "" },
		"client data missing":              func(r *PasskeyCredentialResponse) { r.Response.ClientDataJSON = "" },
		"attestation instead of a sign-in": func(r *PasskeyCredentialResponse) { r.Response.Signature = "" },
	}
	for name, change := range cases {
		opts, _ := f.svc.BeginPasskeyLogin("192.0.2.1", "browser-secret", testPasskeyRP)
		resp := passkeyResponse(t, a.Assert(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
		change(&resp)
		login, err := f.svc.FinishPasskeyLogin(f.ctx, opts.Ceremony, "browser-secret", anyPasskeyOrigin, resp)
		var pe *PasskeyError
		if login != nil || !errors.As(err, &pe) {
			t.Errorf("%s: login=%v err=%v, want a passkey error", name, login, err)
		}
	}

	short, _ := f.svc.BeginPasskeyLogin("192.0.2.1", "browser-secret", testPasskeyRP)
	shortResp := passkeyResponse(t, a.Assert(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, short.PublicKey.Challenge)))
	shortResp.RawID, shortResp.ID = "AAAA", "AAAA"
	if _, err := f.svc.FinishPasskeyLogin(f.ctx, short.Ceremony, "browser-secret", anyPasskeyOrigin, shortResp); !errors.Is(err, ErrPasskeyCredentialID) {
		t.Fatalf("credential ID below the minimum length: err = %v, want %v", err, ErrPasskeyCredentialID)
	}

	opts, _ := f.svc.BeginPasskeyRegistration(f.ctx, f.owner, f.session(f.owner), testPasskeyRP)
	b := pt.New(t, pt.ES256)
	cred := b.Register(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge))
	cred.ID = pt.Random(t, 32)
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.owner, f.session(f.owner), opts.Ceremony, "x", anyPasskeyOrigin, passkeyResponse(t, cred)); !errors.Is(err, errPasskeyResponse) {
		t.Fatalf("registration naming another credential ID than the attested one: err = %v, want %v", err, errPasskeyResponse)
	}
}

func TestPasskeyCountPerAccountIsCapped(t *testing.T) {
	f := newPasskeyFixture(t)
	for i := 0; i < PasskeyMaxPerUser-1; i++ {
		f.mustRegister(f.member, pt.New(t, pt.EdDSA), fmt.Sprintf("Key %d", i+1))
	}
	// Two prompts opened while one slot is left: only the first to finish gets it.
	begin := func() (*PasskeyCreationOptions, PasskeyCredentialResponse) {
		opts, err := f.svc.BeginPasskeyRegistration(f.ctx, f.member, f.session(f.member), testPasskeyRP)
		if err != nil {
			t.Fatalf("BeginPasskeyRegistration with a free slot: %v", err)
		}
		a := pt.New(t, pt.EdDSA)
		return opts, passkeyResponse(t, a.Register(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
	}
	firstOpts, firstResp := begin()
	secondOpts, secondResp := begin()
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), firstOpts.Ceremony, "20th", anyPasskeyOrigin, firstResp); err != nil {
		t.Fatalf("20th passkey: %v", err)
	}
	if _, err := f.svc.FinishPasskeyRegistration(f.ctx, f.member, f.session(f.member), secondOpts.Ceremony, "21st", anyPasskeyOrigin, secondResp); !errors.Is(err, ErrPasskeyLimit) {
		t.Fatalf("21st passkey: err = %v, want %v", err, ErrPasskeyLimit)
	}
	if _, err := f.svc.BeginPasskeyRegistration(f.ctx, f.member, f.session(f.member), testPasskeyRP); !errors.Is(err, ErrPasskeyLimit) {
		t.Fatalf("begin at the cap: err = %v, want %v", err, ErrPasskeyLimit)
	}
	if list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID); len(list) != PasskeyMaxPerUser {
		t.Fatalf("%d passkeys stored, cap is %d", len(list), PasskeyMaxPerUser)
	}
	// The cap is per account.
	f.mustRegister(f.owner, pt.New(t, pt.EdDSA), "Owner key")
}

func TestPasskeyRemovalNeverLeavesAnAccountWithoutASignInMethod(t *testing.T) {
	f := newPasskeyFixture(t)
	a, b := pt.New(t, pt.ES256), pt.New(t, pt.ES256)
	first := f.mustRegister(f.member, a, "First")

	// With a password the last passkey can always go.
	removed, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, first.ID)
	if err != nil || removed.Name != "First" {
		t.Fatalf("removing the last passkey of an account with a password: %v", err)
	}
	if _, err := f.svc.Authenticate(f.ctx, "alice", "alice-password-1"); err != nil {
		t.Fatalf("password sign-in after removing the passkey: %v", err)
	}

	// An account without a password keeps at least one passkey.
	first = f.mustRegister(f.member, a, "First")
	second := f.mustRegister(f.member, b, "Second")
	if err := f.dbm.WriteMain(f.ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE users SET password_hash = '' WHERE id = ?", f.member.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, first.ID); err != nil {
		t.Fatalf("removing one of two passkeys: %v", err)
	}
	if _, _, err := f.svc.DeletePasskey(f.ctx, f.member.ID, second.ID); !errors.Is(err, ErrPasskeyOnlySignIn) {
		t.Fatalf("removing the only sign-in method: err = %v, want %v", err, ErrPasskeyOnlySignIn)
	}
	if list, _ := f.svc.ListPasskeys(f.ctx, f.member.ID); len(list) != 1 {
		t.Fatalf("passkey removed despite the refusal: %+v", list)
	}
}

func TestPasskeyRenameAndRemoveAreLimitedToTheOwningAccount(t *testing.T) {
	f := newPasskeyFixture(t)
	pk := f.mustRegister(f.member, pt.New(t, pt.ES256), "Mine")
	if _, err := f.svc.RenamePasskey(f.ctx, f.owner.ID, pk.ID, "Stolen"); !errors.Is(err, ErrPasskeyNotFound) {
		t.Fatalf("rename through another account: err = %v, want %v", err, ErrPasskeyNotFound)
	}
	if _, _, err := f.svc.DeletePasskey(f.ctx, f.owner.ID, pk.ID); !errors.Is(err, ErrPasskeyNotFound) {
		t.Fatalf("remove through another account: err = %v, want %v", err, ErrPasskeyNotFound)
	}
	if _, err := f.svc.RenamePasskey(f.ctx, f.member.ID, pk.ID, " \t "); !errors.Is(err, ErrPasskeyNameRequired) {
		t.Fatalf("blank name: err = %v, want %v", err, ErrPasskeyNameRequired)
	}
	renamed, err := f.svc.RenamePasskey(f.ctx, f.member.ID, pk.ID, "  Work laptop "+strings.Repeat("x", 200))
	if err != nil || !strings.HasPrefix(renamed.Name, "Work laptop x") || len([]rune(renamed.Name)) != passkeyNameMaxRunes {
		t.Fatalf("rename = %q (%d runes) err=%v", renamed.Name, len([]rune(renamed.Name)), err)
	}
	all, err := f.svc.ListPasskeys(f.ctx, f.member.ID)
	if err != nil || len(all) != 1 || all[0].Username != "alice" {
		t.Fatalf("list = %+v err=%v", all, err)
	}
	raw, _ := json.Marshal(all)
	for _, secret := range []string{"credential", "public_key", "user_handle", "sign_count"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("passkey listing exposes %q: %s", secret, raw)
		}
	}
}

func TestPasskeyRegistrationNeedsAFullMemberOrOwnerSession(t *testing.T) {
	f := newPasskeyFixture(t)
	if _, err := f.svc.BeginPasskeyRegistration(f.ctx, f.kid, f.session(f.kid), testPasskeyRP); !errors.Is(err, ErrPasskeyNotAllowed) {
		t.Fatalf("Kid profile: err = %v, want %v", err, ErrPasskeyNotAllowed)
	}
	for _, method := range []string{"api_key", "local_bypass", "proxy"} {
		u := *f.member
		u.AuthMethod = method
		if _, err := f.svc.BeginPasskeyRegistration(f.ctx, &u, f.session(f.member), testPasskeyRP); !errors.Is(err, ErrPasskeyNotAllowed) {
			t.Fatalf("%s identity: err = %v, want %v", method, err, ErrPasskeyNotAllowed)
		}
	}
	if _, err := f.svc.BeginPasskeyRegistration(f.ctx, f.member, "", testPasskeyRP); !errors.Is(err, ErrPasskeyNotAllowed) {
		t.Fatalf("no session token: err = %v, want %v", err, ErrPasskeyNotAllowed)
	}
	if _, err := f.svc.BeginPasskeyRegistration(f.ctx, nil, "x", testPasskeyRP); !errors.Is(err, ErrPasskeyNotAllowed) {
		t.Fatalf("no user: err = %v, want %v", err, ErrPasskeyNotAllowed)
	}

	// A prompt opened as a member cannot be finished after the account became a Kid profile or
	// was disabled.
	for name, change := range map[string]UpdateUserInput{
		"turned into a Kid profile": {Role: ptr("kid")},
		"disabled":                  {Disabled: ptr(true)},
	} {
		u := f.addUser("temp-"+strings.ReplaceAll(name, " ", "-")[:6], "member")
		opts, err := f.svc.BeginPasskeyRegistration(f.ctx, u, f.session(u), testPasskeyRP)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		a := pt.New(t, pt.ES256)
		resp := passkeyResponse(t, a.Register(testPasskeyRPID, testPasskeyOrigin, fromB64URL(t, opts.PublicKey.Challenge)))
		if err := f.svc.UpdateHouseholdUser(f.ctx, u.ID, change); err != nil {
			t.Fatalf("update: %v", err)
		}
		if _, err := f.svc.FinishPasskeyRegistration(f.ctx, u, f.session(u), opts.Ceremony, "x", anyPasskeyOrigin, resp); !errors.Is(err, ErrPasskeyNotAllowed) {
			t.Fatalf("finish after the account was %s: err = %v, want %v", name, err, ErrPasskeyNotAllowed)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestConfirmIdentityAcceptsOnlyTheCurrentPasswordOrAFreshCode(t *testing.T) {
	f := newPasskeyFixture(t)
	id := f.member.ID
	if err := f.svc.ConfirmIdentity(f.ctx, id, "alice-password-1", ""); err != nil {
		t.Fatalf("current password refused: %v", err)
	}
	for name, attempt := range map[string][2]string{
		"wrong password":                 {"alice-password-2", ""},
		"nothing":                        {"", ""},
		"another account's password":     {"owner-password-1", ""},
		"a code without two-factor on":   {"", "123456"},
		"wrong password and a good code": {"nope", "123456"},
	} {
		if err := f.svc.ConfirmIdentity(f.ctx, id, attempt[0], attempt[1]); !errors.Is(err, ErrPasskeyReconfirm) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrPasskeyReconfirm)
		}
	}
	if err := f.svc.ConfirmIdentity(f.ctx, 99999, "alice-password-1", ""); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Errorf("unknown account: err = %v, want %v", err, ErrPasskeyReconfirm)
	}

	secret, _, err := f.svc.SetupTOTP(f.ctx, id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	step := time.Now().Unix() / 30
	if err := f.svc.VerifyAndEnableTOTP(f.ctx, id, ComputeTOTP(key, step-1)); err != nil {
		t.Fatalf("enable two-factor: %v", err)
	}
	if err := f.svc.ConfirmIdentity(f.ctx, id, "", "000000"); !errors.Is(err, ErrPasskeyReconfirm) && ComputeTOTP(key, step) != "000000" {
		t.Errorf("wrong code: err = %v, want %v", err, ErrPasskeyReconfirm)
	}
	code := ComputeTOTP(key, step)
	if err := f.svc.ConfirmIdentity(f.ctx, id, "", code); err != nil {
		t.Fatalf("fresh authenticator code refused: %v", err)
	}
	if err := f.svc.ConfirmIdentity(f.ctx, id, "", code); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Fatalf("the same code a second time: err = %v, want %v", err, ErrPasskeyReconfirm)
	}

	disabled := true
	_ = f.svc.UpdateHouseholdUser(f.ctx, id, UpdateUserInput{Disabled: &disabled})
	if err := f.svc.ConfirmIdentity(f.ctx, id, "alice-password-1", ""); !errors.Is(err, ErrPasskeyReconfirm) {
		t.Fatalf("disabled account: err = %v, want %v", err, ErrPasskeyReconfirm)
	}
}

func TestPasskeyCredentialKeyIsTheSameForKnownAndUnknownCredentials(t *testing.T) {
	a := pt.New(t, pt.ES256)
	resp := passkeyResponse(t, a.Assert(testPasskeyRPID, testPasskeyOrigin, pt.Random(t, 32)))
	key, ok := PasskeyCredentialKey(resp)
	again, _ := PasskeyCredentialKey(resp)
	if !ok || key != again || !strings.HasPrefix(key, "passkey:") || strings.Contains(key, resp.RawID) {
		t.Fatalf("credential key = %q ok=%v", key, ok)
	}
	other, _ := PasskeyCredentialKey(passkeyResponse(t, pt.New(t, pt.ES256).Assert(testPasskeyRPID, testPasskeyOrigin, pt.Random(t, 32))))
	if other == key {
		t.Fatalf("two credentials share a key")
	}
	for _, bad := range []string{"", "AAAA", "***", strings.Repeat("A", 2000)} {
		resp.RawID = bad
		if _, ok := PasskeyCredentialKey(resp); ok {
			t.Errorf("credential key produced for malformed ID %q", bad[:min(len(bad), 8)])
		}
	}
}
