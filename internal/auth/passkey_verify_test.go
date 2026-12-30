package auth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
)

const (
	testPasskeyRPID   = "media.example.test"
	testPasskeyOrigin = "https://media.example.test"
)

var passkeyTestAlgorithms = []struct {
	name string
	alg  int64
}{
	{"ES256", pt.ES256},
	{"EdDSA", pt.EdDSA},
	{"RS256", pt.RS256},
}

func newPasskeyExpectation(t testing.TB) passkeyExpectation {
	return passkeyExpectation{challenge: pt.Random(t, 32), origin: testPasskeyOrigin, rpID: testPasskeyRPID}
}

// forEachPasskeyAlgorithm runs fn once per supported signature algorithm.
func forEachPasskeyAlgorithm(t *testing.T, fn func(t *testing.T, alg int64)) {
	for _, a := range passkeyTestAlgorithms {
		t.Run(a.name, func(t *testing.T) { fn(t, a.alg) })
	}
}

func clientData(typ string, exp passkeyExpectation, change func(m map[string]any)) []byte {
	m := map[string]any{
		"type":        typ,
		"challenge":   base64.RawURLEncoding.EncodeToString(exp.challenge),
		"origin":      exp.origin,
		"crossOrigin": false,
	}
	if change != nil {
		change(m)
	}
	return pt.ClientDataWith(m)
}

func TestPasskeyRegistrationAcceptsEverySupportedAlgorithm(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		exp := newPasskeyExpectation(t)
		cred := a.Register(exp.rpID, exp.origin, exp.challenge)
		reg, err := verifyPasskeyRegistration(exp, cred.ClientDataJSON, cred.AttestationObject)
		if err != nil {
			t.Fatalf("valid registration refused: %v", err)
		}
		if !bytes.Equal(reg.credentialID, a.CredentialID) || !bytes.Equal(reg.publicKey, a.COSEKey()) || reg.algorithm != alg {
			t.Fatalf("registration = id %x alg %d, want id %x alg %d", reg.credentialID, reg.algorithm, a.CredentialID, alg)
		}
		if reg.backupEligible || reg.backedUp || reg.signCount != 0 {
			t.Fatalf("device-bound passkey recorded as eligible=%v backedUp=%v count=%d", reg.backupEligible, reg.backedUp, reg.signCount)
		}
	})
}

func TestPasskeyRegistrationClientDataChecks(t *testing.T) {
	cases := []struct {
		name   string
		change func(m map[string]any)
		want   error
	}{
		{"sign-in type on a registration", func(m map[string]any) { m["type"] = "webauthn.get" }, ErrPasskeyType},
		{"empty type", func(m map[string]any) { m["type"] = "" }, ErrPasskeyType},
		{"type missing", func(m map[string]any) { delete(m, "type") }, ErrPasskeyType},
		{"type under a differently cased name", func(m map[string]any) { m["Type"] = m["type"]; delete(m, "type") }, ErrPasskeyType},
		{"type is not a string", func(m map[string]any) { m["type"] = 7 }, ErrPasskeyClientData},
		{"another challenge", func(m map[string]any) { m["challenge"] = base64.RawURLEncoding.EncodeToString(make([]byte, 32)) }, ErrPasskeyChallenge},
		{"challenge truncated", func(m map[string]any) { m["challenge"] = m["challenge"].(string)[:20] }, ErrPasskeyChallenge},
		{"challenge with padding", func(m map[string]any) { m["challenge"] = m["challenge"].(string) + "=" }, ErrPasskeyChallenge},
		{"challenge in standard base64", func(m map[string]any) { m["challenge"] = "++//" + m["challenge"].(string)[4:] }, ErrPasskeyChallenge},
		{"challenge missing", func(m map[string]any) { delete(m, "challenge") }, ErrPasskeyChallenge},
		{"origin with http scheme", func(m map[string]any) { m["origin"] = "http://media.example.test" }, ErrPasskeyOrigin},
		{"origin with another port", func(m map[string]any) { m["origin"] = "https://media.example.test:8443" }, ErrPasskeyOrigin},
		{"origin with explicit default port", func(m map[string]any) { m["origin"] = "https://media.example.test:443" }, ErrPasskeyOrigin},
		{"origin with trailing slash", func(m map[string]any) { m["origin"] = "https://media.example.test/" }, ErrPasskeyOrigin},
		{"origin in upper case", func(m map[string]any) { m["origin"] = "https://MEDIA.example.test" }, ErrPasskeyOrigin},
		{"origin of a subdomain", func(m map[string]any) { m["origin"] = "https://a.media.example.test" }, ErrPasskeyOrigin},
		{"origin of the parent domain", func(m map[string]any) { m["origin"] = "https://example.test" }, ErrPasskeyOrigin},
		{"origin with the expected one as prefix", func(m map[string]any) { m["origin"] = "https://media.example.test.attacker.test" }, ErrPasskeyOrigin},
		{"origin missing", func(m map[string]any) { delete(m, "origin") }, ErrPasskeyOrigin},
		{"cross-origin flag set", func(m map[string]any) { m["crossOrigin"] = true }, ErrPasskeyCrossOrigin},
		{"top origin present", func(m map[string]any) { m["topOrigin"] = "https://attacker.test" }, ErrPasskeyCrossOrigin},
		{"cross-origin flag is not a boolean", func(m map[string]any) { m["crossOrigin"] = "false" }, ErrPasskeyClientData},
		{"token binding present", func(m map[string]any) { m["tokenBinding"] = map[string]any{"status": "present", "id": "AAAA"} }, ErrPasskeyTokenBinding},
		{"token binding without a status", func(m map[string]any) { m["tokenBinding"] = map[string]any{} }, ErrPasskeyClientData},
	}
	a := pt.New(t, pt.ES256)
	for _, tc := range cases {
		exp := newPasskeyExpectation(t)
		cred := a.Register(exp.rpID, exp.origin, exp.challenge)
		_, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, tc.change), cred.AttestationObject)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	accepted := map[string]func(m map[string]any){
		"cross-origin flag absent":         func(m map[string]any) { delete(m, "crossOrigin") },
		"token binding supported but idle": func(m map[string]any) { m["tokenBinding"] = map[string]any{"status": "supported"} },
		"unknown member":                   func(m map[string]any) { m["other_keys_can_be_added_here"] = "do not compare against a template" },
	}
	for name, change := range accepted {
		exp := newPasskeyExpectation(t)
		cred := a.Register(exp.rpID, exp.origin, exp.challenge)
		if _, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, change), cred.AttestationObject); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

func TestPasskeyClientDataMustBeOneUnambiguousJSONObject(t *testing.T) {
	exp := newPasskeyExpectation(t)
	challenge := base64.RawURLEncoding.EncodeToString(exp.challenge)
	good := `{"type":"webauthn.get","challenge":"` + challenge + `","origin":"` + exp.origin + `","crossOrigin":false}`
	if cd, err := parsePasskeyClientData([]byte(good)); err != nil || cd.check("webauthn.get", exp) != nil {
		t.Fatalf("well-formed client data refused: %v", err)
	}
	for name, raw := range map[string]string{
		"empty":                     "",
		"not an object":             `["webauthn.get"]`,
		"duplicate type member":     `{"type":"webauthn.create","type":"webauthn.get","challenge":"` + challenge + `","origin":"` + exp.origin + `"}`,
		"duplicate origin member":   `{"type":"webauthn.get","challenge":"` + challenge + `","origin":"https://attacker.test","origin":"` + exp.origin + `"}`,
		"second object after it":    good + `{}`,
		"text after it":             good + `x`,
		"unterminated":              good[:len(good)-1],
		"invalid UTF-8":             strings.Replace(good, "webauthn.get", "webauthn.get\xff", 1),
		"byte order mark first":     "\xef\xbb\xbf" + good,
		"null origin":               strings.Replace(good, `"`+exp.origin+`"`, "null", 1),
		"challenge is an array":     strings.Replace(good, `"`+challenge+`"`, `["`+challenge+`"]`, 1),
		"cross-origin flag is null": strings.Replace(good, "false", "null", 1),
	} {
		cd, err := parsePasskeyClientData([]byte(raw))
		if err == nil {
			err = cd.check("webauthn.get", exp)
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPasskeyRegistrationAuthenticatorDataChecks(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		attested := a.AttestedCredentialData()
		base := pt.FlagUserPresent | pt.FlagUserVerified | pt.FlagAttestedData
		emptyExtensions := pt.CBORMap()
		cases := []struct {
			name     string
			authData func(rp string) []byte
			want     error
		}{
			{"hash of another relying party", func(string) []byte { return pt.AuthData("attacker.test", base, 0, attested, nil) }, ErrPasskeyRelyingParty},
			{"hash of the parent domain", func(string) []byte { return pt.AuthData("example.test", base, 0, attested, nil) }, ErrPasskeyRelyingParty},
			{"user not present", func(rp string) []byte { return pt.AuthData(rp, base&^pt.FlagUserPresent, 0, attested, nil) }, ErrPasskeyUserPresent},
			{"user not verified", func(rp string) []byte { return pt.AuthData(rp, base&^pt.FlagUserVerified, 0, attested, nil) }, ErrPasskeyUserVerified},
			{"backed up but not backup eligible", func(rp string) []byte { return pt.AuthData(rp, base|pt.FlagBackedUp, 0, attested, nil) }, ErrPasskeyBackupFlags},
			{"no attested credential data", func(rp string) []byte { return pt.AuthData(rp, base&^pt.FlagAttestedData, 0, nil, nil) }, ErrPasskeyAuthData},
			{"attested flag without the data", func(rp string) []byte { return pt.AuthData(rp, base, 0, nil, nil) }, ErrPasskeyAuthData},
			{"shorter than the fixed header", func(rp string) []byte { return pt.AuthData(rp, base, 0, nil, nil)[:36] }, ErrPasskeyAuthData},
			{"credential ID cut short", func(rp string) []byte { return pt.AuthData(rp, base, 0, attested[:30], nil) }, ErrPasskeyAuthData},
			{"byte after the public key", func(rp string) []byte { return pt.AuthData(rp, base, 0, attested, []byte{0x00}) }, ErrPasskeyAuthData},
			{"extension flag without extensions", func(rp string) []byte { return pt.AuthData(rp, base|pt.FlagExtensions, 0, attested, nil) }, ErrPasskeyAuthData},
			{"extensions that are not a map", func(rp string) []byte { return pt.AuthData(rp, base|pt.FlagExtensions, 0, attested, pt.CBORArray()) }, ErrPasskeyAuthData},
			{"byte after the extensions", func(rp string) []byte {
				return pt.AuthData(rp, base|pt.FlagExtensions, 0, attested, append(emptyExtensions, 0x00))
			}, ErrPasskeyAuthData},
			{"extensions without the extension flag", func(rp string) []byte { return pt.AuthData(rp, base, 0, attested, emptyExtensions) }, ErrPasskeyAuthData},
			{"15-byte credential ID", func(rp string) []byte {
				return pt.AuthData(rp, base, 0, pt.AttestedCredentialData(make([]byte, 15), a.COSEKey()), nil)
			}, ErrPasskeyCredentialID},
			{"1024-byte credential ID", func(rp string) []byte {
				return pt.AuthData(rp, base, 0, pt.AttestedCredentialData(make([]byte, 1024), a.COSEKey()), nil)
			}, ErrPasskeyCredentialID},
		}
		for _, tc := range cases {
			exp := newPasskeyExpectation(t)
			_, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, nil), pt.AttestationObject("none", tc.authData(exp.rpID)))
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
			}
		}

		exp := newPasskeyExpectation(t)
		for _, size := range []int{16, 1023} {
			authData := pt.AuthData(exp.rpID, base, 0, pt.AttestedCredentialData(pt.Random(t, size), a.COSEKey()), nil)
			reg, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, nil), pt.AttestationObject("none", authData))
			if err != nil || len(reg.credentialID) != size {
				t.Errorf("%d-byte credential ID: %v", size, err)
			}
		}
		withExtensions := pt.AuthData(exp.rpID, base|pt.FlagExtensions, 0, attested, pt.CBORMap(pt.CBORText("credProps"), pt.CBORMap(pt.CBORText("rk"), []byte{0xf5})))
		if _, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, nil), pt.AttestationObject("none", withExtensions)); err != nil {
			t.Errorf("registration with an extension map refused: %v", err)
		}
	})
}

func TestPasskeyRegistrationRecordsBackupFlagsAndCounter(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		a.Flags |= pt.FlagBackupEligible | pt.FlagBackedUp
		a.SignCount = 41
		exp := newPasskeyExpectation(t)
		cred := a.Register(exp.rpID, exp.origin, exp.challenge)
		reg, err := verifyPasskeyRegistration(exp, cred.ClientDataJSON, cred.AttestationObject)
		if err != nil || !reg.backupEligible || !reg.backedUp || reg.signCount != 41 {
			t.Fatalf("synced passkey: reg=%+v err=%v, want eligible, backed up, count 41", reg, err)
		}
		a.Flags &^= pt.FlagBackedUp
		cred = a.Register(exp.rpID, exp.origin, exp.challenge)
		reg, err = verifyPasskeyRegistration(exp, cred.ClientDataJSON, cred.AttestationObject)
		if err != nil || !reg.backupEligible || reg.backedUp {
			t.Fatalf("eligible but not yet backed up: reg=%+v err=%v", reg, err)
		}
	})
}

func TestPasskeyAttestationObjectShapeIsChecked(t *testing.T) {
	a := pt.New(t, pt.ES256)
	exp := newPasskeyExpectation(t)
	authData := pt.AuthData(exp.rpID, a.Flags|pt.FlagAttestedData, 0, a.AttestedCredentialData(), nil)
	cd := clientData("webauthn.create", exp, nil)
	text, bin, m := pt.CBORText, pt.CBORBytes, pt.CBORMap
	rejected := map[string][]byte{
		"not CBOR":                          []byte("attestation"),
		"an array":                          pt.CBORArray(text("none"), m(), bin(authData)),
		"authData missing":                  m(text("fmt"), text("none"), text("attStmt"), m()),
		"attStmt missing":                   m(text("fmt"), text("none"), text("authData"), bin(authData)),
		"fmt missing":                       m(text("attStmt"), m(), text("authData"), bin(authData)),
		"unknown fourth member":             m(text("fmt"), text("none"), text("attStmt"), m(), text("authData"), bin(authData), text("extra"), text("x")),
		"authData repeated":                 m(text("fmt"), text("none"), text("authData"), bin(authData), text("authData"), bin(authData)),
		"fmt is a byte string":              m(text("fmt"), bin([]byte("none")), text("attStmt"), m(), text("authData"), bin(authData)),
		"attStmt is an array":               m(text("fmt"), text("none"), text("attStmt"), pt.CBORArray(), text("authData"), bin(authData)),
		"authData is text":                  m(text("fmt"), text("none"), text("attStmt"), m(), text("authData"), text("x")),
		"statement on the none format":      m(text("fmt"), text("none"), text("attStmt"), m(text("sig"), bin([]byte{1})), text("authData"), bin(authData)),
		"byte after the object":             append(pt.AttestationObject("none", authData), 0x00),
		"tagged authData":                   m(text("fmt"), text("none"), text("attStmt"), m(), text("authData"), append([]byte{0xc0}, bin(authData)...)),
		"statement nested beyond the limit": m(text("fmt"), text("packed"), text("attStmt"), m(text("x5c"), append(bytes.Repeat([]byte{0x81}, 12), 0x00)), text("authData"), bin(authData)),
	}
	for name, obj := range rejected {
		if _, err := verifyPasskeyRegistration(exp, cd, obj); !errors.Is(err, ErrPasskeyAttestation) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrPasskeyAttestation)
		}
	}

	// Statements of other formats are carried but never evaluated, in any member order.
	packed := m(
		text("authData"), bin(authData),
		text("fmt"), text("packed"),
		text("attStmt"), m(text("alg"), pt.CBORInt(-7), text("sig"), bin(pt.Random(t, 70)), text("x5c"), pt.CBORArray(bin(pt.Random(t, 600)))),
	)
	if _, err := verifyPasskeyRegistration(exp, cd, packed); err != nil {
		t.Errorf("packed-format attestation object refused: %v", err)
	}
}

func TestPasskeyOversizedInputsAreRefusedBeforeParsing(t *testing.T) {
	a := pt.New(t, pt.ES256)
	exp := newPasskeyExpectation(t)
	cred := a.Register(exp.rpID, exp.origin, exp.challenge)
	bigClientData := clientData("webauthn.create", exp, func(m map[string]any) { m["padding"] = strings.Repeat("x", passkeyMaxClientDataBytes) })
	if _, err := verifyPasskeyRegistration(exp, bigClientData, cred.AttestationObject); !errors.Is(err, ErrPasskeyTooLarge) {
		t.Errorf("oversized client data: err = %v, want %v", err, ErrPasskeyTooLarge)
	}
	if _, err := verifyPasskeyRegistration(exp, cred.ClientDataJSON, make([]byte, passkeyMaxAttestationBytes+1)); !errors.Is(err, ErrPasskeyTooLarge) {
		t.Errorf("oversized attestation object: err = %v, want %v", err, ErrPasskeyTooLarge)
	}
	hugeKey := pt.CBORMap(pt.CBORInt(1), pt.CBORInt(3), pt.CBORInt(3), pt.CBORInt(pt.RS256), pt.CBORInt(-1), pt.CBORBytes(make([]byte, 2000)), pt.CBORInt(-2), pt.CBORBytes([]byte{1, 0, 1}))
	authData := pt.AuthData(exp.rpID, a.Flags|pt.FlagAttestedData, 0, pt.AttestedCredentialData(a.CredentialID, hugeKey), nil)
	if _, err := verifyPasskeyRegistration(exp, cred.ClientDataJSON, pt.AttestationObject("none", authData)); !errors.Is(err, ErrPasskeyKey) {
		t.Errorf("oversized public key: err = %v, want %v", err, ErrPasskeyKey)
	}
	padded := append(pt.AuthData(exp.rpID, a.Flags|pt.FlagAttestedData, 0, pt.AttestedCredentialData(a.CredentialID, a.COSEKey()), nil), make([]byte, passkeyMaxRegistrationAuthData)...)
	if _, err := verifyPasskeyRegistration(exp, cred.ClientDataJSON, pt.AttestationObject("none", padded)); !errors.Is(err, ErrPasskeyTooLarge) {
		t.Errorf("oversized authenticator data inside a small attestation object: err = %v, want %v", err, ErrPasskeyTooLarge)
	}

	rec := passkeyRecord{publicKey: a.COSEKey()}
	a.UserHandle = pt.Random(t, 32)
	got := a.Assert(exp.rpID, exp.origin, exp.challenge)
	if _, err := verifyPasskeyAssertion(exp, rec, got.ClientDataJSON, got.AuthenticatorData, make([]byte, passkeyMaxSignatureBytes+1)); !errors.Is(err, ErrPasskeyTooLarge) {
		t.Errorf("oversized signature: err = %v, want %v", err, ErrPasskeyTooLarge)
	}
	if _, err := verifyPasskeyAssertion(exp, rec, got.ClientDataJSON, make([]byte, passkeyMaxAssertionAuthData+1), got.Signature); !errors.Is(err, ErrPasskeyTooLarge) {
		t.Errorf("oversized authenticator data: err = %v, want %v", err, ErrPasskeyTooLarge)
	}
}

func TestPasskeyPublicKeyParsing(t *testing.T) {
	i, b, m := pt.CBORInt, pt.CBORBytes, pt.CBORMap
	for _, a := range passkeyTestAlgorithms {
		key, err := parseCOSEPublicKey(pt.New(t, a.alg).COSEKey())
		if err != nil || key.alg != a.alg {
			t.Fatalf("%s key: %v", a.name, err)
		}
	}

	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecPub, _ := ecKey.PublicKey.ECDH()
	x, y := ecPub.Bytes()[1:33], ecPub.Bytes()[33:65]
	offCurve := append([]byte(nil), y...)
	offCurve[31] ^= 0x01
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384Pub, _ := p384.PublicKey.ECDH()
	edX := pt.Random(t, 32)
	smallRSA, _ := rsa.GenerateKey(rand.Reader, 1024)
	rsaN := pt.New(t, pt.RS256).COSEKey()
	rsaParsed, _ := decodeCBOR(rsaN, true)
	n, _ := coseBytes(rsaParsed, coseLabelParam)
	evenN := append([]byte(nil), n...)
	evenN[len(evenN)-1] &^= 0x01
	e65537 := []byte{1, 0, 1}

	cases := []struct {
		name string
		key  []byte
		want error
	}{
		{"empty", nil, errCOSEMalformed},
		{"not a map", pt.CBORArray(i(1), i(2)), errCOSEMalformed},
		{"no key type", m(i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEMalformed},
		{"no algorithm", m(i(1), i(2), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEMalformed},
		{"P-256 without y", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x)), errCOSEMalformed},
		{"P-256 point off the curve", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(offCurve)), errCOSEMalformed},
		{"P-256 point at infinity", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(make([]byte, 32)), i(-3), b(make([]byte, 32))), errCOSEMalformed},
		{"P-256 compressed point", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), []byte{0xf5}), errCOSEMalformed},
		{"P-256 with a 31-byte coordinate", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x[:31]), i(-3), b(y)), errCOSEMalformed},
		{"P-256 with an optional key ID", m(i(1), i(2), i(2), b([]byte("kid")), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEMalformed},
		{"P-256 labels out of canonical order", m(i(3), i(-7), i(1), i(2), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEMalformed},
		{"P-256 with a repeated label", m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-2), b(y)), errCOSEMalformed},
		{"P-256 with a non-shortest integer", m(i(1), []byte{0x18, 0x02}, i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEMalformed},
		{"P-256 followed by another item", append(m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(y)), 0x00), errCOSEMalformed},
		{"ES256 on P-384", m(i(1), i(2), i(3), i(-7), i(-1), i(2), i(-2), b(p384Pub.Bytes()[1:49]), i(-3), b(p384Pub.Bytes()[49:97])), errCOSEUnsupported},
		{"ES384", m(i(1), i(2), i(3), i(-35), i(-1), i(2), i(-2), b(p384Pub.Bytes()[1:49]), i(-3), b(p384Pub.Bytes()[49:97])), errCOSEUnsupported},
		{"ES256K", m(i(1), i(2), i(3), i(-47), i(-1), i(8), i(-2), b(x), i(-3), b(y)), errCOSEUnsupported},
		{"EC key type with the EdDSA algorithm", m(i(1), i(2), i(3), i(-8), i(-1), i(1), i(-2), b(x), i(-3), b(y)), errCOSEUnsupported},
		{"Ed25519 with a 31-byte key", m(i(1), i(1), i(3), i(-8), i(-1), i(6), i(-2), b(edX[:31])), errCOSEMalformed},
		{"Ed25519 with a stray y", m(i(1), i(1), i(3), i(-8), i(-1), i(6), i(-2), b(edX), i(-3), b(edX)), errCOSEMalformed},
		{"EdDSA on Ed448", m(i(1), i(1), i(3), i(-8), i(-1), i(7), i(-2), b(pt.Random(t, 57))), errCOSEUnsupported},
		{"octet key type with the ES256 algorithm", m(i(1), i(1), i(3), i(-7), i(-1), i(6), i(-2), b(edX)), errCOSEUnsupported},
		{"RSA with a 1024-bit modulus", m(i(1), i(3), i(3), i(-257), i(-1), b(smallRSA.N.Bytes()), i(-2), b(e65537)), errCOSEMalformed},
		{"RSA with an 8192-bit modulus", m(i(1), i(3), i(3), i(-257), i(-1), b(append([]byte{0x80}, make([]byte, 1023)...)), i(-2), b(e65537)), errCOSEMalformed},
		{"RSA with an even modulus", m(i(1), i(3), i(3), i(-257), i(-1), b(evenN), i(-2), b(e65537)), errCOSEMalformed},
		{"RSA modulus with a leading zero", m(i(1), i(3), i(3), i(-257), i(-1), b(append([]byte{0}, n...)), i(-2), b(e65537)), errCOSEMalformed},
		{"RSA with exponent 3", m(i(1), i(3), i(3), i(-257), i(-1), b(n), i(-2), b([]byte{3})), errCOSEMalformed},
		{"RSA with an even exponent", m(i(1), i(3), i(3), i(-257), i(-1), b(n), i(-2), b([]byte{1, 0, 2})), errCOSEMalformed},
		{"RSA with a five-byte exponent", m(i(1), i(3), i(3), i(-257), i(-1), b(n), i(-2), b([]byte{1, 0, 0, 0, 1})), errCOSEMalformed},
		{"RSA exponent with a leading zero", m(i(1), i(3), i(3), i(-257), i(-1), b(n), i(-2), b([]byte{0, 1, 0, 1})), errCOSEMalformed},
		{"RSA without an exponent", m(i(1), i(3), i(3), i(-257), i(-1), b(n)), errCOSEMalformed},
		{"RSA with PSS", m(i(1), i(3), i(3), i(-37), i(-1), b(n), i(-2), b(e65537)), errCOSEUnsupported},
		{"RSA with SHA-1", m(i(1), i(3), i(3), i(-65535), i(-1), b(n), i(-2), b(e65537)), errCOSEUnsupported},
		{"symmetric key type", m(i(1), i(4), i(3), i(5), i(-1), b(edX)), errCOSEUnsupported},
	}
	for _, tc := range cases {
		if _, err := parseCOSEPublicKey(tc.key); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	// The same refusals reach a registration as a key or algorithm error.
	a := pt.New(t, pt.ES256)
	exp := newPasskeyExpectation(t)
	for name, tc := range map[string]struct {
		key  []byte
		want error
	}{
		"unsupported algorithm": {m(i(1), i(2), i(3), i(-35), i(-1), i(2), i(-2), b(p384Pub.Bytes()[1:49]), i(-3), b(p384Pub.Bytes()[49:97])), ErrPasskeyAlgorithm},
		"malformed key":         {m(i(1), i(2), i(3), i(-7), i(-1), i(1), i(-2), b(x), i(-3), b(offCurve)), ErrPasskeyKey},
		"non-canonical key":     {m(i(3), i(-7), i(1), i(2), i(-1), i(1), i(-2), b(x), i(-3), b(y)), ErrPasskeyKey},
	} {
		authData := pt.AuthData(exp.rpID, a.Flags|pt.FlagAttestedData, 0, pt.AttestedCredentialData(a.CredentialID, tc.key), nil)
		if _, err := verifyPasskeyRegistration(exp, clientData("webauthn.create", exp, nil), pt.AttestationObject("none", authData)); !errors.Is(err, tc.want) {
			t.Errorf("registration with %s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestPasskeyAssertionAcceptsEverySupportedAlgorithm(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		exp := newPasskeyExpectation(t)
		got := a.Assert(exp.rpID, exp.origin, exp.challenge)
		res, err := verifyPasskeyAssertion(exp, passkeyRecord{publicKey: a.COSEKey()}, got.ClientDataJSON, got.AuthenticatorData, got.Signature)
		if err != nil || res.signCount != 0 || res.backedUp {
			t.Fatalf("valid assertion: res=%+v err=%v", res, err)
		}
	})
}

func TestPasskeyAssertionChecks(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		other := pt.New(t, alg)
		if alg == pt.RS256 {
			// RS256 test authenticators share one key, so "another key" needs a different kind.
			other = pt.New(t, pt.ES256)
		}
		rec := passkeyRecord{publicKey: a.COSEKey()}
		flags := pt.FlagUserPresent | pt.FlagUserVerified
		type assertion = pt.Credential
		cases := []struct {
			name string
			make func(exp passkeyExpectation) assertion
			want error
		}{
			{"registration type on a sign-in", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags, 0, nil, nil), clientData("webauthn.create", exp, nil))
			}, ErrPasskeyType},
			{"another challenge", func(exp passkeyExpectation) assertion {
				return a.Assert(exp.rpID, exp.origin, pt.Random(t, 32))
			}, ErrPasskeyChallenge},
			{"challenge differing in one bit", func(exp passkeyExpectation) assertion {
				flipped := append([]byte(nil), exp.challenge...)
				flipped[31] ^= 0x01
				return a.Assert(exp.rpID, exp.origin, flipped)
			}, ErrPasskeyChallenge},
			{"another origin", func(exp passkeyExpectation) assertion {
				return a.Assert(exp.rpID, "https://attacker.test", exp.challenge)
			}, ErrPasskeyOrigin},
			{"same host on another port", func(exp passkeyExpectation) assertion {
				return a.Assert(exp.rpID, exp.origin+":8443", exp.challenge)
			}, ErrPasskeyOrigin},
			{"same host over http", func(exp passkeyExpectation) assertion {
				return a.Assert(exp.rpID, "http://"+exp.rpID, exp.challenge)
			}, ErrPasskeyOrigin},
			{"cross-origin flag set", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags, 0, nil, nil), clientData("webauthn.get", exp, func(m map[string]any) { m["crossOrigin"] = true }))
			}, ErrPasskeyCrossOrigin},
			{"hash of another relying party", func(exp passkeyExpectation) assertion {
				return a.Assert("attacker.test", exp.origin, exp.challenge)
			}, ErrPasskeyRelyingParty},
			{"user not present", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, pt.FlagUserVerified, 0, nil, nil), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyUserPresent},
			{"user not verified", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, pt.FlagUserPresent, 0, nil, nil), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyUserVerified},
			{"backed up but not backup eligible", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags|pt.FlagBackedUp, 0, nil, nil), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyBackupFlags},
			{"backup eligibility changed since registration", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags|pt.FlagBackupEligible, 0, nil, nil), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyBackupFlags},
			{"attested credential data in a sign-in", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags|pt.FlagAttestedData, 0, a.AttestedCredentialData(), nil), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyAuthData},
			{"byte after the authenticator data", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags, 0, nil, []byte{0x00}), clientData("webauthn.get", exp, nil))
			}, ErrPasskeyAuthData},
			{"authenticator data cut short", func(exp passkeyExpectation) assertion {
				return a.AssertWith(pt.AuthData(exp.rpID, flags, 0, nil, nil)[:36], clientData("webauthn.get", exp, nil))
			}, ErrPasskeyAuthData},
			{"signature by another key", func(exp passkeyExpectation) assertion {
				return other.Assert(exp.rpID, exp.origin, exp.challenge)
			}, ErrPasskeySignature},
			{"signature with one bit flipped", func(exp passkeyExpectation) assertion {
				got := a.Assert(exp.rpID, exp.origin, exp.challenge)
				got.Signature[len(got.Signature)-1] ^= 0x01
				return got
			}, ErrPasskeySignature},
			{"empty signature", func(exp passkeyExpectation) assertion {
				got := a.Assert(exp.rpID, exp.origin, exp.challenge)
				got.Signature = nil
				return got
			}, ErrPasskeySignature},
			{"signature followed by a byte", func(exp passkeyExpectation) assertion {
				got := a.Assert(exp.rpID, exp.origin, exp.challenge)
				got.Signature = append(got.Signature, 0x00)
				return got
			}, ErrPasskeySignature},
			{"counter changed after signing", func(exp passkeyExpectation) assertion {
				got := a.Assert(exp.rpID, exp.origin, exp.challenge)
				got.AuthenticatorData[36] ^= 0x01
				return got
			}, ErrPasskeySignature},
			{"flags changed after signing", func(exp passkeyExpectation) assertion {
				got := a.AssertWith(pt.AuthData(exp.rpID, pt.FlagUserPresent, 0, nil, nil), clientData("webauthn.get", exp, nil))
				got.AuthenticatorData[32] |= pt.FlagUserVerified
				return got
			}, ErrPasskeySignature},
			{"client data re-serialized after signing", func(exp passkeyExpectation) assertion {
				got := a.Assert(exp.rpID, exp.origin, exp.challenge)
				got.ClientDataJSON = append(got.ClientDataJSON, ' ')
				return got
			}, ErrPasskeySignature},
		}
		for _, tc := range cases {
			exp := newPasskeyExpectation(t)
			got := tc.make(exp)
			_, err := verifyPasskeyAssertion(exp, rec, got.ClientDataJSON, got.AuthenticatorData, got.Signature)
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
			}
		}

		exp := newPasskeyExpectation(t)
		withExtensions := a.AssertWith(pt.AuthData(exp.rpID, flags|pt.FlagExtensions, 0, nil, pt.CBORMap()), clientData("webauthn.get", exp, nil))
		if _, err := verifyPasskeyAssertion(exp, rec, withExtensions.ClientDataJSON, withExtensions.AuthenticatorData, withExtensions.Signature); err != nil {
			t.Errorf("assertion with an extension map refused: %v", err)
		}
	})
}

func TestPasskeySignatureFormatsAreNotInterchangeable(t *testing.T) {
	exp := newPasskeyExpectation(t)
	for _, signer := range passkeyTestAlgorithms {
		got := pt.New(t, signer.alg).Assert(exp.rpID, exp.origin, exp.challenge)
		for _, holder := range passkeyTestAlgorithms {
			if holder.alg == signer.alg {
				continue
			}
			rec := passkeyRecord{publicKey: pt.New(t, holder.alg).COSEKey()}
			if _, err := verifyPasskeyAssertion(exp, rec, got.ClientDataJSON, got.AuthenticatorData, got.Signature); !errors.Is(err, ErrPasskeySignature) {
				t.Errorf("%s signature against a %s key: err = %v, want %v", signer.name, holder.name, err, ErrPasskeySignature)
			}
		}
	}
	// A stored key that no longer parses fails closed.
	got := pt.New(t, pt.ES256).Assert(exp.rpID, exp.origin, exp.challenge)
	if _, err := verifyPasskeyAssertion(exp, passkeyRecord{publicKey: []byte{0xa0}}, got.ClientDataJSON, got.AuthenticatorData, got.Signature); !errors.Is(err, ErrPasskeyKey) {
		t.Errorf("unparseable stored key: err = %v, want %v", err, ErrPasskeyKey)
	}
}

func TestPasskeySignatureCounterRules(t *testing.T) {
	forEachPasskeyAlgorithm(t, func(t *testing.T, alg int64) {
		a := pt.New(t, alg)
		cases := []struct {
			stored, presented uint32
			want              error
		}{
			{0, 0, nil},
			{0, 1, nil},
			{5, 6, nil},
			{5, 4000000000, nil},
			{5, 5, ErrPasskeyCounter},
			{5, 4, ErrPasskeyCounter},
			{5, 0, ErrPasskeyCounter},
			{4294967295, 0, ErrPasskeyCounter},
		}
		for _, tc := range cases {
			exp := newPasskeyExpectation(t)
			a.SignCount = tc.presented
			got := a.Assert(exp.rpID, exp.origin, exp.challenge)
			res, err := verifyPasskeyAssertion(exp, passkeyRecord{publicKey: a.COSEKey(), signCount: tc.stored}, got.ClientDataJSON, got.AuthenticatorData, got.Signature)
			if !errors.Is(err, tc.want) {
				t.Errorf("stored %d, presented %d: err = %v, want %v", tc.stored, tc.presented, err, tc.want)
			}
			if tc.want == nil && (res == nil || res.signCount != tc.presented) {
				t.Errorf("stored %d, presented %d: reported %+v", tc.stored, tc.presented, res)
			}
		}

		// Without the private key nobody can make a passkey look copied: a backwards counter under
		// a bad signature is a signature failure.
		exp := newPasskeyExpectation(t)
		a.SignCount = 1
		got := a.Assert(exp.rpID, exp.origin, exp.challenge)
		got.Signature[0] ^= 0xff
		if _, err := verifyPasskeyAssertion(exp, passkeyRecord{publicKey: a.COSEKey(), signCount: 9}, got.ClientDataJSON, got.AuthenticatorData, got.Signature); !errors.Is(err, ErrPasskeySignature) {
			t.Errorf("backwards counter under a bad signature: err = %v, want %v", err, ErrPasskeySignature)
		}
	})
}

func TestPasskeyAssertionReportsBackupState(t *testing.T) {
	a := pt.New(t, pt.ES256)
	a.Flags |= pt.FlagBackupEligible | pt.FlagBackedUp
	exp := newPasskeyExpectation(t)
	got := a.Assert(exp.rpID, exp.origin, exp.challenge)
	res, err := verifyPasskeyAssertion(exp, passkeyRecord{publicKey: a.COSEKey(), backupEligible: true}, got.ClientDataJSON, got.AuthenticatorData, got.Signature)
	if err != nil || !res.backedUp {
		t.Fatalf("synced passkey sign-in: res=%+v err=%v", res, err)
	}
}

func TestPasskeySignedMessageIsAuthenticatorDataThenClientDataHash(t *testing.T) {
	a := pt.New(t, pt.EdDSA)
	exp := newPasskeyExpectation(t)
	authData := pt.AuthData(exp.rpID, a.Flags, 0, nil, nil)
	cd := clientData("webauthn.get", exp, nil)
	hash := sha256.Sum256(cd)
	rec := passkeyRecord{publicKey: a.COSEKey()}
	if _, err := verifyPasskeyAssertion(exp, rec, cd, authData, a.Sign(append(append([]byte(nil), authData...), hash[:]...))); err != nil {
		t.Fatalf("signature over authData || hash refused: %v", err)
	}
	for name, message := range map[string][]byte{
		"hash before authenticator data":     append(append([]byte(nil), hash[:]...), authData...),
		"authenticator data alone":           authData,
		"authenticator data and client data": append(append([]byte(nil), authData...), cd...),
	} {
		if _, err := verifyPasskeyAssertion(exp, rec, cd, authData, a.Sign(message)); !errors.Is(err, ErrPasskeySignature) {
			t.Errorf("signature over %s: err = %v, want %v", name, err, ErrPasskeySignature)
		}
	}
}
