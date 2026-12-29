package api

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testAccessTeam     = "hometeam"
	testAccessAudience = "4c1f6a2d9b3e8f70a5d4c3b2a1908f7e6d5c4b3a29180f7e6d5c4b3a2918070f"
)

var (
	accessTestKeysOnce sync.Once
	accessTestKeyA     *rsa.PrivateKey
	accessTestKeyB     *rsa.PrivateKey
	accessTestKeyWeak  *rsa.PrivateKey
)

func accessTestKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	accessTestKeysOnce.Do(func() {
		var err error
		if accessTestKeyA, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if accessTestKeyB, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if accessTestKeyWeak, err = rsa.GenerateKey(rand.Reader, 1024); err != nil {
			panic(err)
		}
	})
	return accessTestKeyA, accessTestKeyB, accessTestKeyWeak
}

// fakeAccessCerts stands in for a team's published signing-key endpoint.
type fakeAccessCerts struct {
	srv  *httptest.Server
	mu   sync.Mutex
	keys map[string]*rsa.PublicKey
	body []byte
	down bool
	hits atomic.Int64
}

func newFakeAccessCerts(t *testing.T) *fakeAccessCerts {
	t.Helper()
	f := &fakeAccessCerts{keys: map[string]*rsa.PublicKey{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if f.body != nil {
			_, _ = w.Write(f.body)
			return
		}
		type jwk struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Alg string `json:"alg"`
			Use string `json:"use"`
			E   string `json:"e"`
			N   string `json:"n"`
		}
		out := struct {
			Keys []jwk `json:"keys"`
		}{}
		for kid, pub := range f.keys {
			out.Keys = append(out.Keys, jwk{
				Kid: kid, Kty: "RSA", Alg: "RS256", Use: "sig",
				E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
				N: base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAccessCerts) setKey(kid string, pub *rsa.PublicKey) {
	f.mu.Lock()
	f.keys[kid] = pub
	f.mu.Unlock()
}

func (f *fakeAccessCerts) dropKey(kid string) {
	f.mu.Lock()
	delete(f.keys, kid)
	f.mu.Unlock()
}

func (f *fakeAccessCerts) setDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

func (f *fakeAccessCerts) setBody(b []byte) {
	f.mu.Lock()
	f.body = b
	f.mu.Unlock()
}

// testClock is a movable time source for the verifier.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestAccessVerifier(t *testing.T, f *fakeAccessCerts) (*accessVerifier, *testClock) {
	t.Helper()
	clock := &testClock{t: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	v := newAccessVerifier(testAccessTeam, testAccessAudience, f.srv.Client(), f.srv.URL)
	v.now = clock.now
	return v, clock
}

func b64json(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// signAccessToken builds an RS256 token the way the sign-in service would.
func signAccessToken(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	signingInput := b64json(t, map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"}) + "." + b64json(t, claims)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func accessClaimsAt(now time.Time, email string) map[string]any {
	return map[string]any{
		"aud":   []string{testAccessAudience},
		"email": email,
		"exp":   now.Add(time.Hour).Unix(),
		"iat":   now.Add(-time.Minute).Unix(),
		"nbf":   now.Add(-time.Minute).Unix(),
		"iss":   "https://" + testAccessTeam + ".cloudflareaccess.com",
		"type":  "app",
		"sub":   "7335d417-61da-459d-899c-0a01c76a2f94",
	}
}

func wantAccessCode(t *testing.T, err error, code string) {
	t.Helper()
	var ae *accessError
	if !errors.As(err, &ae) {
		t.Fatalf("error = %v, want access error %q", err, code)
	}
	if ae.code != code {
		t.Fatalf("access error code = %q (%v), want %q", ae.code, err, code)
	}
}

func TestAccessTokenWithValidSignatureAndClaimsIsAccepted(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)

	claims, err := v.verify(context.Background(), signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "owner@example.com")))
	if err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if claims.Email != "owner@example.com" {
		t.Fatalf("email = %q", claims.Email)
	}

	single := accessClaimsAt(clock.now(), "owner@example.com")
	single["aud"] = testAccessAudience
	if _, err := v.verify(context.Background(), signAccessToken(t, keyA, "kid-a", single)); err != nil {
		t.Fatalf("token with a single-string audience rejected: %v", err)
	}
}

func TestAccessTokenTimeWindowIsEnforcedWithSmallSkew(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	now := clock.now()
	ctx := context.Background()

	expired := accessClaimsAt(now, "a@example.com")
	expired["exp"] = now.Add(-2 * time.Minute).Unix()
	_, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", expired))
	wantAccessCode(t, err, "expired")

	justExpired := accessClaimsAt(now, "a@example.com")
	justExpired["exp"] = now.Add(-20 * time.Second).Unix()
	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", justExpired)); err != nil {
		t.Fatalf("token expired 20s ago must pass inside the clock-skew allowance: %v", err)
	}

	future := accessClaimsAt(now, "a@example.com")
	future["nbf"] = now.Add(5 * time.Minute).Unix()
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", future))
	wantAccessCode(t, err, "not_yet")

	slightlyAhead := accessClaimsAt(now, "a@example.com")
	slightlyAhead["nbf"] = now.Add(30 * time.Second).Unix()
	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", slightlyAhead)); err != nil {
		t.Fatalf("nbf 30s ahead must pass inside the clock-skew allowance: %v", err)
	}

	noExpiry := accessClaimsAt(now, "a@example.com")
	delete(noExpiry, "exp")
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", noExpiry))
	wantAccessCode(t, err, "expired")
}

func TestAccessTokenForAnotherApplicationTeamOrIssuerIsRejected(t *testing.T) {
	keyA, keyB, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	now := clock.now()
	ctx := context.Background()

	otherApp := accessClaimsAt(now, "a@example.com")
	otherApp["aud"] = []string{strings.Repeat("ab", 32)}
	_, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", otherApp))
	wantAccessCode(t, err, "audience")

	noAud := accessClaimsAt(now, "a@example.com")
	delete(noAud, "aud")
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", noAud))
	wantAccessCode(t, err, "audience")

	otherIssuer := accessClaimsAt(now, "a@example.com")
	otherIssuer["iss"] = "https://otherteam.cloudflareaccess.com"
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", otherIssuer))
	wantAccessCode(t, err, "issuer")

	lookalike := accessClaimsAt(now, "a@example.com")
	lookalike["iss"] = "https://" + testAccessTeam + ".cloudflareaccess.com.example.com"
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", lookalike))
	wantAccessCode(t, err, "issuer")

	// A token minted by a different team: right claims, but signed with a key this team never published.
	_, err = v.verify(ctx, signAccessToken(t, keyB, "kid-a", accessClaimsAt(now, "a@example.com")))
	wantAccessCode(t, err, "signature")

	orgToken := accessClaimsAt(now, "a@example.com")
	orgToken["type"] = "org"
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", orgToken))
	wantAccessCode(t, err, "type")
}

func TestAccessTokenAlgorithmIsPinnedToRS256(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	claims := accessClaimsAt(clock.now(), "owner@example.com")
	ctx := context.Background()

	for _, alg := range []string{"none", "None", "NONE"} {
		unsigned := b64json(t, map[string]any{"alg": alg, "kid": "kid-a", "typ": "JWT"}) + "." + b64json(t, claims) + "."
		_, err := v.verify(ctx, unsigned)
		if err == nil {
			t.Fatalf("unsigned token with alg %q accepted", alg)
		}
	}

	// HMAC confusion: sign with HS256 using every common encoding of the PUBLIC key as the secret.
	der, err := x509.MarshalPKIXPublicKey(&keyA.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	for name, secret := range map[string][]byte{"der": der, "pem": pemBytes, "modulus": keyA.PublicKey.N.Bytes()} {
		signingInput := b64json(t, map[string]any{"alg": "HS256", "kid": "kid-a", "typ": "JWT"}) + "." + b64json(t, claims)
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(signingInput))
		tok := signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		_, err := v.verify(ctx, tok)
		wantAccessCode(t, err, "algorithm")
		_ = name
	}

	for _, alg := range []string{"RS384", "RS512", "PS256", "ES256", ""} {
		signingInput := b64json(t, map[string]any{"alg": alg, "kid": "kid-a"}) + "." + b64json(t, claims)
		sum := sha256.Sum256([]byte(signingInput))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, keyA, crypto.SHA256, sum[:])
		_, err := v.verify(ctx, signingInput+"."+base64.RawURLEncoding.EncodeToString(sig))
		wantAccessCode(t, err, "algorithm")
	}
}

func TestAccessTokenWithTamperedPayloadIsRejected(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()

	tok := signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "member@example.com"))
	parts := strings.Split(tok, ".")
	forged := parts[0] + "." + b64json(t, accessClaimsAt(clock.now(), "owner@example.com")) + "." + parts[2]
	_, err := v.verify(ctx, forged)
	wantAccessCode(t, err, "signature")

	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sig[len(sig)-1] ^= 0x01
	_, err = v.verify(ctx, parts[0]+"."+parts[1]+"."+base64.RawURLEncoding.EncodeToString(sig))
	wantAccessCode(t, err, "signature")
}

func TestAccessTokenMalformedOrOversizedIsRejected(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()
	good := signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "owner@example.com"))
	parts := strings.Split(good, ".")

	_, err := v.verify(ctx, "")
	wantAccessCode(t, err, "missing")

	_, err = v.verify(ctx, strings.Repeat("a", maxAccessTokenBytes+1))
	wantAccessCode(t, err, "too_large")

	big := accessClaimsAt(clock.now(), "owner@example.com")
	big["padding"] = strings.Repeat("x", maxAccessTokenBytes)
	_, err = v.verify(ctx, signAccessToken(t, keyA, "kid-a", big))
	wantAccessCode(t, err, "too_large")

	malformed := []string{
		"abc",
		"a.b",
		"a.b.c.d",
		parts[0] + ".!!!not-base64!!!." + parts[2],
		"!!!." + parts[1] + "." + parts[2],
		parts[0] + "." + parts[1] + ".***",
		parts[0] + "=." + parts[1] + "." + parts[2],
		base64.RawURLEncoding.EncodeToString([]byte("not json")) + "." + parts[1] + "." + parts[2],
		parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte("[1,2,3]")) + "." + parts[2],
		" " + good,
	}
	for _, tok := range malformed {
		if _, err := v.verify(ctx, tok); err == nil {
			t.Fatalf("malformed token %q accepted", tok)
		}
	}
	if hits := certs.hits.Load(); hits > 1 {
		t.Fatalf("malformed tokens triggered %d key downloads, want at most the one for the valid kid", hits)
	}
}

func TestAccessUnknownKeyIDTriggersOneRateLimitedRefresh(t *testing.T) {
	keyA, keyB, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()

	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatal(err)
	}
	if got := certs.hits.Load(); got != 1 {
		t.Fatalf("first verification downloaded keys %d times, want 1", got)
	}

	clock.advance(2 * accessKeyRefreshGap)
	unknown := signAccessToken(t, keyB, "kid-unknown", accessClaimsAt(clock.now(), "a@example.com"))
	for i := 0; i < 25; i++ {
		_, err := v.verify(ctx, unknown)
		wantAccessCode(t, err, "unknown_key")
	}
	if got := certs.hits.Load(); got != 2 {
		t.Fatalf("25 tokens with an unknown key id caused %d downloads in total, want 2 (one refresh)", got)
	}

	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatalf("known key must keep working while unknown ids are being refused: %v", err)
	}
}

func TestAccessKeyRotationIsPickedUpWithoutRestart(t *testing.T) {
	keyA, keyB, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()

	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatal(err)
	}

	certs.setKey("kid-b", &keyB.PublicKey)
	clock.advance(2 * accessKeyRefreshGap)
	if _, err := v.verify(ctx, signAccessToken(t, keyB, "kid-b", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatalf("token signed with the newly published key rejected: %v", err)
	}
	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatalf("previous key must stay valid while it is still published: %v", err)
	}

	certs.dropKey("kid-a")
	clock.advance(accessKeySoftTTL + time.Minute)
	_, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com")))
	wantAccessCode(t, err, "unknown_key")
}

func TestAccessKeyEndpointDownUsesWarmCacheAndFailsClosedWhenCold(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	ctx := context.Background()

	warm, clock := newTestAccessVerifier(t, certs)
	if _, err := warm.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatal(err)
	}
	certs.setDown(true)
	clock.advance(accessKeySoftTTL + time.Minute)
	if _, err := warm.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatalf("warm cache must keep working while the key endpoint is down: %v", err)
	}
	clock.advance(accessKeyHardTTL)
	_, err := warm.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com")))
	wantAccessCode(t, err, "keys_unavailable")

	cold, coldClock := newTestAccessVerifier(t, certs)
	before := certs.hits.Load()
	for i := 0; i < 10; i++ {
		_, err = cold.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(coldClock.now(), "a@example.com")))
		wantAccessCode(t, err, "keys_unavailable")
	}
	if got := certs.hits.Load() - before; got != 1 {
		t.Fatalf("cold cache with the endpoint down tried %d downloads for 10 requests, want 1", got)
	}

	certs.setDown(false)
	coldClock.advance(2 * accessKeyRefreshGap)
	if _, err := cold.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(coldClock.now(), "a@example.com"))); err != nil {
		t.Fatalf("verification must recover once the endpoint is back: %v", err)
	}
}

func TestAccessWeakOrUnusableSigningKeysAreIgnored(t *testing.T) {
	keyA, _, weak := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-weak", &weak.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()

	_, err := v.verify(ctx, signAccessToken(t, weak, "kid-weak", accessClaimsAt(clock.now(), "a@example.com")))
	wantAccessCode(t, err, "keys_unavailable")

	n := base64.RawURLEncoding.EncodeToString(keyA.PublicKey.N.Bytes())
	for name, body := range map[string]string{
		"not json":      `<html>sign in</html>`,
		"no keys":       `{"keys":[]}`,
		"wrong type":    `{"keys":[{"kid":"k","kty":"EC","alg":"ES256","crv":"P-256","x":"AA","y":"AA"}]}`,
		"wrong alg":     `{"keys":[{"kid":"k","kty":"RSA","alg":"HS256","e":"AQAB","n":"` + n + `"}]}`,
		"even exponent": `{"keys":[{"kid":"k","kty":"RSA","alg":"RS256","e":"Ag","n":"` + n + `"}]}`,
		"exponent one":  `{"keys":[{"kid":"k","kty":"RSA","alg":"RS256","e":"AQ","n":"` + n + `"}]}`,
		"oversized":     `{"keys":[],"pad":"` + strings.Repeat("x", accessCertsMaxBytes) + `"}`,
	} {
		certs.setBody([]byte(body))
		fresh, freshClock := newTestAccessVerifier(t, certs)
		tok := signAccessToken(t, keyA, "k", accessClaimsAt(freshClock.now(), "a@example.com"))
		if _, err := fresh.verify(ctx, tok); err == nil {
			t.Fatalf("key set %q produced an accepted token", name)
		}
	}
}

func TestAccessTeamNameAndAudienceInputIsForgivingButStrict(t *testing.T) {
	for in, want := range map[string]string{
		"hometeam":                                  "hometeam",
		"  HomeTeam  ":                              "hometeam",
		"hometeam.cloudflareaccess.com":             "hometeam",
		"https://hometeam.cloudflareaccess.com":     "hometeam",
		"https://hometeam.cloudflareaccess.com/":    "hometeam",
		"https://home-team2.cloudflareaccess.com/x": "home-team2",
	} {
		got, err := normalizeTeamName(in)
		if err != nil || got != want {
			t.Errorf("normalizeTeamName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "a b", "-lead", "trail-", "evil.example.com", "team.evil.example.com", "team@evil", "team/../x",
		"team#frag", "team?x=1", "127.0.0.1", "https://evil.example.com/hometeam.cloudflareaccess.com",
		"hometeam.cloudflareaccess.com.evil.example.com", "team:8443", strings.Repeat("a", 64), "tëam",
	} {
		if got, err := normalizeTeamName(bad); err == nil {
			t.Errorf("normalizeTeamName(%q) accepted as %q", bad, got)
		}
	}
	if got := accessIssuer("hometeam"); got != "https://hometeam.cloudflareaccess.com" {
		t.Fatalf("issuer = %q", got)
	}

	aud := testAccessAudience
	for _, in := range []string{aud, "  " + aud + " \n", strings.ToUpper(aud), aud[:32] + " " + aud[32:]} {
		got, err := normalizeAudience(in)
		if err != nil || got != aud {
			t.Errorf("normalizeAudience(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "xyz", aud[:20], aud + "zz", strings.Repeat("g", 64)} {
		if _, err := normalizeAudience(bad); err == nil {
			t.Errorf("normalizeAudience(%q) accepted", bad)
		}
	}
}

func TestAccessTokenHintsReadTeamAndAudienceWithoutTrustingThem(t *testing.T) {
	keyA, _, _ := accessTestKeys(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	team, auds := peekAccessToken(signAccessToken(t, keyA, "kid-a", accessClaimsAt(now, "a@example.com")))
	if team != testAccessTeam || len(auds) != 1 || auds[0] != testAccessAudience {
		t.Fatalf("hints = %q %v", team, auds)
	}
	hostile := accessClaimsAt(now, "a@example.com")
	hostile["iss"] = "https://evil.example.com/x.cloudflareaccess.com"
	hostile["aud"] = []string{"<script>alert(1)</script>"}
	team, auds = peekAccessToken(signAccessToken(t, keyA, "kid-a", hostile))
	if team != "" || len(auds) != 0 {
		t.Fatalf("hostile token produced hints %q %v", team, auds)
	}
	if team, auds := peekAccessToken("garbage"); team != "" || auds != nil {
		t.Fatalf("garbage produced hints %q %v", team, auds)
	}
}
