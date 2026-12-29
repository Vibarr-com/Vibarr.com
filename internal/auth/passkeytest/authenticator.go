// Package passkeytest is a software passkey authenticator for tests. It creates keys, builds the
// attestation objects and assertions a real authenticator would return, and exposes every part
// so a test can change one byte or one flag at a time.
package passkeytest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"sync"
	"testing"
)

// COSE algorithm identifiers the authenticator can be created with.
const (
	ES256 int64 = -7
	EdDSA int64 = -8
	RS256 int64 = -257
)

// Authenticator data flag bits.
const (
	FlagUserPresent    byte = 0x01
	FlagUserVerified   byte = 0x04
	FlagBackupEligible byte = 0x08
	FlagBackedUp       byte = 0x10
	FlagAttestedData   byte = 0x40
	FlagExtensions     byte = 0x80
)

// Authenticator holds one credential. Its exported fields may be changed between ceremonies.
type Authenticator struct {
	Alg          int64
	CredentialID []byte
	UserHandle   []byte
	SignCount    uint32
	Flags        byte

	ec  *ecdsa.PrivateKey
	rsa *rsa.PrivateKey
	ed  ed25519.PrivateKey
}

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
)

// New creates an authenticator with a fresh credential ID and a key for alg. It verifies the
// person by default (user-present and user-verified flags set).
func New(t testing.TB, alg int64) *Authenticator {
	t.Helper()
	a := &Authenticator{Alg: alg, CredentialID: Random(t, 32), Flags: FlagUserPresent | FlagUserVerified}
	var err error
	switch alg {
	case ES256:
		a.ec, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case EdDSA:
		_, a.ed, err = ed25519.GenerateKey(rand.Reader)
	case RS256:
		// One RSA key serves every RS256 authenticator: generating one per test is slow and the
		// tests tell credentials apart by ID.
		rsaOnce.Do(func() { rsaKey, err = rsa.GenerateKey(rand.Reader, 2048) })
		a.rsa = rsaKey
	default:
		t.Fatalf("passkeytest: unsupported algorithm %d", alg)
	}
	if err != nil || (alg == RS256 && a.rsa == nil) {
		t.Fatalf("passkeytest: generate key: %v", err)
	}
	return a
}

// Random returns n random bytes.
func Random(t testing.TB, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("passkeytest: random: %v", err)
	}
	return b
}

// COSEKey returns the credential public key in canonical COSE_Key form.
func (a *Authenticator) COSEKey() []byte {
	switch a.Alg {
	case ES256:
		pub, _ := a.ec.PublicKey.ECDH()
		point := pub.Bytes()
		return CBORMap(
			CBORInt(1), CBORInt(2),
			CBORInt(3), CBORInt(ES256),
			CBORInt(-1), CBORInt(1),
			CBORInt(-2), CBORBytes(point[1:33]),
			CBORInt(-3), CBORBytes(point[33:65]),
		)
	case EdDSA:
		return CBORMap(
			CBORInt(1), CBORInt(1),
			CBORInt(3), CBORInt(EdDSA),
			CBORInt(-1), CBORInt(6),
			CBORInt(-2), CBORBytes(a.ed.Public().(ed25519.PublicKey)),
		)
	default:
		e := a.rsa.PublicKey.E
		return CBORMap(
			CBORInt(1), CBORInt(3),
			CBORInt(3), CBORInt(RS256),
			CBORInt(-1), CBORBytes(a.rsa.PublicKey.N.Bytes()),
			CBORInt(-2), CBORBytes([]byte{byte(e >> 16), byte(e >> 8), byte(e)}),
		)
	}
}

// Sign signs message the way the authenticator's algorithm prescribes.
func (a *Authenticator) Sign(message []byte) []byte {
	var sig []byte
	switch a.Alg {
	case ES256:
		digest := sha256.Sum256(message)
		sig, _ = ecdsa.SignASN1(rand.Reader, a.ec, digest[:])
	case EdDSA:
		sig = ed25519.Sign(a.ed, message)
	default:
		digest := sha256.Sum256(message)
		sig, _ = rsa.SignPKCS1v15(rand.Reader, a.rsa, crypto.SHA256, digest[:])
	}
	return sig
}

// ClientDataJSON builds the client data a browser would produce for a same-origin ceremony.
func ClientDataJSON(ceremonyType string, challenge []byte, origin string) []byte {
	return ClientDataWith(map[string]any{
		"type":        ceremonyType,
		"challenge":   base64.RawURLEncoding.EncodeToString(challenge),
		"origin":      origin,
		"crossOrigin": false,
	})
}

// ClientDataWith serializes arbitrary client data members.
func ClientDataWith(members map[string]any) []byte {
	out, _ := json.Marshal(members)
	return out
}

// AuthData assembles authenticator data. attested and extensions are appended as given; the
// caller sets the matching flags.
func AuthData(rpID string, flags byte, signCount uint32, attested, extensions []byte) []byte {
	hash := sha256.Sum256([]byte(rpID))
	out := append([]byte(nil), hash[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, signCount)
	out = append(out, attested...)
	return append(out, extensions...)
}

// AttestedCredentialData returns the AAGUID, credential ID and public key block.
func (a *Authenticator) AttestedCredentialData() []byte {
	return AttestedCredentialData(a.CredentialID, a.COSEKey())
}

// AttestedCredentialData builds the block from an arbitrary credential ID and key encoding.
func AttestedCredentialData(credentialID, coseKey []byte) []byte {
	out := make([]byte, 16)
	out = binary.BigEndian.AppendUint16(out, uint16(len(credentialID)))
	out = append(out, credentialID...)
	return append(out, coseKey...)
}

// AttestationObject wraps authenticator data in an attestation object with an empty statement.
func AttestationObject(format string, authData []byte) []byte {
	return CBORMap(
		CBORText("fmt"), CBORText(format),
		CBORText("attStmt"), CBORMap(),
		CBORText("authData"), CBORBytes(authData),
	)
}

// Credential is the raw content of a PublicKeyCredential returned by either ceremony.
type Credential struct {
	ID                []byte
	ClientDataJSON    []byte
	AttestationObject []byte
	AuthenticatorData []byte
	Signature         []byte
	UserHandle        []byte
}

// Register answers a creation request.
func (a *Authenticator) Register(rpID, origin string, challenge []byte) Credential {
	authData := AuthData(rpID, a.Flags|FlagAttestedData, a.SignCount, a.AttestedCredentialData(), nil)
	return Credential{
		ID:                a.CredentialID,
		ClientDataJSON:    ClientDataJSON("webauthn.create", challenge, origin),
		AttestationObject: AttestationObject("none", authData),
	}
}

// Assert answers a sign-in request with the current flags and signature counter.
func (a *Authenticator) Assert(rpID, origin string, challenge []byte) Credential {
	return a.AssertWith(AuthData(rpID, a.Flags, a.SignCount, nil, nil), ClientDataJSON("webauthn.get", challenge, origin))
}

// AssertWith signs the given authenticator data and client data.
func (a *Authenticator) AssertWith(authData, clientDataJSON []byte) Credential {
	hash := sha256.Sum256(clientDataJSON)
	return Credential{
		ID:                a.CredentialID,
		ClientDataJSON:    clientDataJSON,
		AuthenticatorData: authData,
		Signature:         a.Sign(append(append([]byte(nil), authData...), hash[:]...)),
		UserHandle:        a.UserHandle,
	}
}

// JSON returns the credential in the JSON form a browser sends to the server.
func (c Credential) JSON() map[string]any {
	enc := base64.RawURLEncoding.EncodeToString
	response := map[string]any{"clientDataJSON": enc(c.ClientDataJSON)}
	if c.AttestationObject != nil {
		response["attestationObject"] = enc(c.AttestationObject)
	} else {
		response["authenticatorData"] = enc(c.AuthenticatorData)
		response["signature"] = enc(c.Signature)
		response["userHandle"] = enc(c.UserHandle)
	}
	return map[string]any{"id": enc(c.ID), "rawId": enc(c.ID), "type": "public-key", "response": response}
}

// CBORHead encodes a major type and argument in the shortest form.
func CBORHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 1<<8:
		return []byte{major<<5 | 24, byte(n)}
	case n < 1<<16:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
	case n < 1<<32:
		return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
	}
	return binary.BigEndian.AppendUint64([]byte{major<<5 | 27}, n)
}

// CBORInt encodes a signed integer.
func CBORInt(n int64) []byte {
	if n < 0 {
		return CBORHead(1, uint64(-1-n))
	}
	return CBORHead(0, uint64(n))
}

// CBORBytes encodes a byte string.
func CBORBytes(b []byte) []byte { return append(CBORHead(2, uint64(len(b))), b...) }

// CBORText encodes a text string.
func CBORText(s string) []byte { return append(CBORHead(3, uint64(len(s))), s...) }

// CBORArray encodes already-encoded items as an array.
func CBORArray(items ...[]byte) []byte {
	out := CBORHead(4, uint64(len(items)))
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

// CBORMap encodes already-encoded keys and values, in the order given, as a map.
func CBORMap(keysAndValues ...[]byte) []byte {
	out := CBORHead(5, uint64(len(keysAndValues)/2))
	for _, kv := range keysAndValues {
		out = append(out, kv...)
	}
	return out
}
