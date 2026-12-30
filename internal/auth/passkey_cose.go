package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"math/big"
)

// COSE algorithm identifiers a passkey may use here (IANA COSE Algorithms registry).
const (
	PasskeyAlgES256 int64 = -7
	PasskeyAlgEdDSA int64 = -8
	PasskeyAlgRS256 int64 = -257
)

// passkeyAlgorithms is the preference order offered to the browser when a passkey is created.
var passkeyAlgorithms = []int64{PasskeyAlgES256, PasskeyAlgEdDSA, PasskeyAlgRS256}

// COSE_Key labels and values (RFC 9052 section 7, RFC 9053 section 7, RFC 8230 section 4).
const (
	coseLabelKty   = 1
	coseLabelAlg   = 3
	coseLabelParam = -1 // crv for OKP and EC2 keys, n for RSA keys
	coseLabelX     = -2 // x for OKP and EC2 keys, e for RSA keys
	coseLabelY     = -3 // y for EC2 keys

	coseKtyOKP = 1
	coseKtyEC2 = 2
	coseKtyRSA = 3

	coseCrvP256    = 1
	coseCrvEd25519 = 6

	passkeyMaxPublicKeyBytes = 1024
	rsaMinModulusBits        = 2048
	rsaMaxModulusBits        = 4096
)

var (
	errCOSEMalformed   = errors.New("passkey public key is malformed")
	errCOSEUnsupported = errors.New("passkey uses an unsupported signature algorithm (supported: ES256, EdDSA with Ed25519, RS256)")
)

// passkeyPublicKey is a parsed credential public key; exactly one of the key fields is set.
type passkeyPublicKey struct {
	alg int64
	ec  *ecdsa.PublicKey
	rsa *rsa.PublicKey
	ed  ed25519.PublicKey
}

// PasskeyAlgorithmName returns the display name of a supported COSE algorithm identifier.
func PasskeyAlgorithmName(alg int64) string {
	switch alg {
	case PasskeyAlgES256:
		return "ES256"
	case PasskeyAlgEdDSA:
		return "EdDSA"
	case PasskeyAlgRS256:
		return "RS256"
	}
	return ""
}

// parseCOSEPublicKey parses a credential public key in COSE_Key format. The Web Authentication
// specification (section 6.5.1) requires the CTAP2 canonical encoding and no optional parameters,
// so the map must hold exactly the labels its key type needs.
func parseCOSEPublicKey(raw []byte) (*passkeyPublicKey, error) {
	if len(raw) == 0 || len(raw) > passkeyMaxPublicKeyBytes {
		return nil, errCOSEMalformed
	}
	v, err := decodeCBOR(raw, true)
	if err != nil || v.kind != cborMap {
		return nil, errCOSEMalformed
	}
	kty, ok := coseInt(v, coseLabelKty)
	if !ok {
		return nil, errCOSEMalformed
	}
	alg, ok := coseInt(v, coseLabelAlg)
	if !ok {
		return nil, errCOSEMalformed
	}
	switch {
	case kty == coseKtyEC2 && alg == PasskeyAlgES256:
		return parseCOSEP256(v)
	case kty == coseKtyOKP && alg == PasskeyAlgEdDSA:
		return parseCOSEEd25519(v)
	case kty == coseKtyRSA && alg == PasskeyAlgRS256:
		return parseCOSERSA(v)
	}
	return nil, errCOSEUnsupported
}

func coseInt(v cborValue, label int64) (int64, bool) {
	item, ok := v.intKey(label)
	if !ok {
		return 0, false
	}
	return item.int64Value()
}

func coseBytes(v cborValue, label int64) ([]byte, bool) {
	item, ok := v.intKey(label)
	if !ok || item.kind != cborBytes {
		return nil, false
	}
	return item.bytes, true
}

func parseCOSEP256(v cborValue) (*passkeyPublicKey, error) {
	if len(v.pairs) != 5 {
		return nil, errCOSEMalformed
	}
	crv, ok := coseInt(v, coseLabelParam)
	if !ok {
		return nil, errCOSEMalformed
	}
	if crv != coseCrvP256 {
		return nil, errCOSEUnsupported
	}
	x, okX := coseBytes(v, coseLabelX)
	y, okY := coseBytes(v, coseLabelY)
	if !okX || !okY || len(x) != 32 || len(y) != 32 {
		return nil, errCOSEMalformed
	}
	point := make([]byte, 0, 65)
	point = append(point, 0x04)
	point = append(point, x...)
	point = append(point, y...)
	// Parsing the uncompressed point also checks that it lies on the curve.
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, errCOSEMalformed
	}
	return &passkeyPublicKey{alg: PasskeyAlgES256, ec: pub}, nil
}

func parseCOSEEd25519(v cborValue) (*passkeyPublicKey, error) {
	if len(v.pairs) != 4 {
		return nil, errCOSEMalformed
	}
	crv, ok := coseInt(v, coseLabelParam)
	if !ok {
		return nil, errCOSEMalformed
	}
	if crv != coseCrvEd25519 {
		return nil, errCOSEUnsupported
	}
	x, ok := coseBytes(v, coseLabelX)
	if !ok || len(x) != ed25519.PublicKeySize {
		return nil, errCOSEMalformed
	}
	return &passkeyPublicKey{alg: PasskeyAlgEdDSA, ed: ed25519.PublicKey(append([]byte(nil), x...))}, nil
}

func parseCOSERSA(v cborValue) (*passkeyPublicKey, error) {
	if len(v.pairs) != 4 {
		return nil, errCOSEMalformed
	}
	n, okN := coseBytes(v, coseLabelParam)
	e, okE := coseBytes(v, coseLabelX)
	// Both are unsigned big-endian integers without leading zero bytes (RFC 8230 section 4).
	if !okN || !okE || len(n) == 0 || n[0] == 0 || len(e) == 0 || len(e) > 4 || e[0] == 0 {
		return nil, errCOSEMalformed
	}
	modulus := new(big.Int).SetBytes(n)
	if bits := modulus.BitLen(); bits < rsaMinModulusBits || bits > rsaMaxModulusBits || modulus.Bit(0) == 0 {
		return nil, errCOSEMalformed
	}
	var exponent uint64
	for _, b := range e {
		exponent = exponent<<8 | uint64(b)
	}
	if exponent < 65537 || exponent > 1<<31-1 || exponent%2 == 0 {
		return nil, errCOSEMalformed
	}
	return &passkeyPublicKey{alg: PasskeyAlgRS256, rsa: &rsa.PublicKey{N: modulus, E: int(exponent)}}, nil
}

// verify checks sig over message in the signature format the Web Authentication specification
// assigns to each algorithm (section 6.5.6): an ASN.1 DER ECDSA signature for ES256, a raw 64-byte
// signature for EdDSA, and RSASSA-PKCS1-v1_5 with SHA-256 for RS256.
func (k *passkeyPublicKey) verify(message, sig []byte) bool {
	switch k.alg {
	case PasskeyAlgES256:
		digest := sha256.Sum256(message)
		return ecdsa.VerifyASN1(k.ec, digest[:], sig)
	case PasskeyAlgEdDSA:
		return len(sig) == ed25519.SignatureSize && ed25519.Verify(k.ed, message, sig)
	case PasskeyAlgRS256:
		digest := sha256.Sum256(message)
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, digest[:], sig) == nil
	}
	return false
}
