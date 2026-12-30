package auth

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// Verification of passkey ceremonies: the registration procedure of W3C Web Authentication
// section 7.1 and the authentication procedure of section 7.2. Attestation statements are not
// verified (the "none" conveyance is requested); everything else in those procedures is.

// PasskeyError says why a passkey ceremony was refused. The reason is for the activity log and for
// the person who is signed in; an anonymous sign-in attempt must get one uniform answer instead.
type PasskeyError struct{ Reason string }

func (e *PasskeyError) Error() string { return e.Reason }

var (
	ErrPasskeyTooLarge     = &PasskeyError{"passkey response is too large"}
	ErrPasskeyClientData   = &PasskeyError{"passkey client data is malformed"}
	ErrPasskeyType         = &PasskeyError{"passkey response is for a different kind of ceremony"}
	ErrPasskeyChallenge    = &PasskeyError{"passkey challenge does not match"}
	ErrPasskeyOrigin       = &PasskeyError{"passkey was used from an address that is not allowed"}
	ErrPasskeyCrossOrigin  = &PasskeyError{"passkey was used from inside a page of another site"}
	ErrPasskeyTokenBinding = &PasskeyError{"passkey response is bound to a connection that cannot be checked"}
	ErrPasskeyAttestation  = &PasskeyError{"passkey attestation object is malformed"}
	ErrPasskeyAuthData     = &PasskeyError{"passkey authenticator data is malformed"}
	ErrPasskeyRelyingParty = &PasskeyError{"passkey belongs to a different address"}
	ErrPasskeyUserPresent  = &PasskeyError{"passkey did not confirm that a person was present"}
	ErrPasskeyUserVerified = &PasskeyError{"passkey did not verify the person (fingerprint, face or PIN)"}
	ErrPasskeyBackupFlags  = &PasskeyError{"passkey reported inconsistent backup flags"}
	ErrPasskeyCredentialID = &PasskeyError{"passkey identifier has an invalid length"}
	ErrPasskeyKey          = &PasskeyError{errCOSEMalformed.Error()}
	ErrPasskeyAlgorithm    = &PasskeyError{errCOSEUnsupported.Error()}
	ErrPasskeySignature    = &PasskeyError{"passkey signature is not valid"}
	ErrPasskeyCounter      = &PasskeyError{"passkey signature counter went backwards; the passkey may have been copied"}
)

const (
	passkeyMaxClientDataBytes           = 4096
	passkeyMaxAttestationBytes          = 32 << 10
	passkeyMaxRegistrationAuthData      = 4096
	passkeyMaxAssertionAuthData         = 1024
	passkeyMaxSignatureBytes            = 1024
	passkeyMinCredentialIDBytes         = 16
	passkeyMaxCredentialIDBytes         = 1023
	passkeyAuthDataFixedBytes           = 37
	passkeyAttestedHeaderBytes          = 18
	passkeyFlagUserPresent         byte = 0x01
	passkeyFlagUserVerified        byte = 0x04
	passkeyFlagBackupEligible      byte = 0x08
	passkeyFlagBackedUp            byte = 0x10
	passkeyFlagAttestedData        byte = 0x40
	passkeyFlagExtensions          byte = 0x80
)

// passkeyExpectation is what the server fixed when it issued the challenge.
type passkeyExpectation struct {
	challenge []byte
	origin    string
	rpID      string
}

// passkeyClientData is the part of CollectedClientData (section 5.8.1) the procedures inspect.
type passkeyClientData struct {
	typ          string
	challenge    string
	origin       string
	crossOrigin  bool
	hasTopOrigin bool
	tokenBinding string
}

// parsePasskeyClientData reads clientDataJSON with exact member names and no duplicate members,
// so two readers can never disagree about what it says. Unknown members are allowed: the
// specification reserves the right to add more.
func parsePasskeyClientData(raw []byte) (*passkeyClientData, error) {
	if len(raw) == 0 || !utf8.Valid(raw) {
		return nil, ErrPasskeyClientData
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, ErrPasskeyClientData
	}
	cd := &passkeyClientData{}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, ErrPasskeyClientData
		}
		name, ok := tok.(string)
		if !ok || seen[name] {
			return nil, ErrPasskeyClientData
		}
		seen[name] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, ErrPasskeyClientData
		}
		switch name {
		case "type":
			cd.typ, ok = jsonStringValue(value)
		case "challenge":
			cd.challenge, ok = jsonStringValue(value)
		case "origin":
			cd.origin, ok = jsonStringValue(value)
		case "crossOrigin":
			switch string(value) {
			case "true":
				cd.crossOrigin = true
			case "false":
			default:
				ok = false
			}
		case "topOrigin":
			cd.hasTopOrigin = true
		case "tokenBinding":
			var binding struct {
				Status string `json:"status"`
			}
			ok = json.Unmarshal(value, &binding) == nil && binding.Status != ""
			cd.tokenBinding = binding.Status
		}
		if !ok {
			return nil, ErrPasskeyClientData
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, ErrPasskeyClientData
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrPasskeyClientData
	}
	return cd, nil
}

// jsonStringValue decodes raw only when it is a JSON string.
func jsonStringValue(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false
	}
	return out, true
}

// check applies the client-data steps shared by both procedures: ceremony type, challenge,
// origin, and the cross-origin and Token Binding members.
func (cd *passkeyClientData) check(wantType string, exp passkeyExpectation) error {
	if cd.typ != wantType {
		return ErrPasskeyType
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(cd.challenge)
	if err != nil || len(exp.challenge) == 0 || subtle.ConstantTimeCompare(got, exp.challenge) != 1 {
		return ErrPasskeyChallenge
	}
	if exp.origin == "" || cd.origin != exp.origin {
		return ErrPasskeyOrigin
	}
	if cd.crossOrigin || cd.hasTopOrigin {
		return ErrPasskeyCrossOrigin
	}
	// Token Binding was never deployed for this server, so a response that claims to be bound to
	// one cannot be validated and is refused.
	if cd.tokenBinding == "present" {
		return ErrPasskeyTokenBinding
	}
	return nil
}

// passkeyAuthData is parsed authenticator data (section 6.1).
type passkeyAuthData struct {
	rpIDHash     []byte
	flags        byte
	signCount    uint32
	credentialID []byte
	publicKey    []byte
}

func (ad *passkeyAuthData) has(flag byte) bool { return ad.flags&flag != 0 }

// parsePasskeyAuthData splits authenticator data into its fields. Attested credential data and
// extensions are read only when their flag says they are present, and nothing may follow them.
func parsePasskeyAuthData(raw []byte) (*passkeyAuthData, error) {
	if len(raw) < passkeyAuthDataFixedBytes {
		return nil, ErrPasskeyAuthData
	}
	ad := &passkeyAuthData{
		rpIDHash:  raw[:32],
		flags:     raw[32],
		signCount: binary.BigEndian.Uint32(raw[33:37]),
	}
	rest := raw[passkeyAuthDataFixedBytes:]
	if ad.has(passkeyFlagAttestedData) {
		if len(rest) < passkeyAttestedHeaderBytes {
			return nil, ErrPasskeyAuthData
		}
		idLen := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[passkeyAttestedHeaderBytes:]
		if idLen < passkeyMinCredentialIDBytes || idLen > passkeyMaxCredentialIDBytes {
			return nil, ErrPasskeyCredentialID
		}
		if len(rest) < idLen {
			return nil, ErrPasskeyAuthData
		}
		ad.credentialID = rest[:idLen]
		rest = rest[idLen:]
		_, used, err := decodeCBORPrefix(rest, true)
		if err != nil || used > passkeyMaxPublicKeyBytes {
			return nil, ErrPasskeyKey
		}
		ad.publicKey = rest[:used]
		rest = rest[used:]
	}
	if ad.has(passkeyFlagExtensions) {
		ext, used, err := decodeCBORPrefix(rest, true)
		if err != nil || ext.kind != cborMap {
			return nil, ErrPasskeyAuthData
		}
		rest = rest[used:]
	}
	if len(rest) != 0 {
		return nil, ErrPasskeyAuthData
	}
	return ad, nil
}

// checkCommon applies the authenticator-data steps shared by both procedures: the relying-party
// ID hash, user presence, user verification, and the backup flag rule of section 6.1.3.
func (ad *passkeyAuthData) checkCommon(exp passkeyExpectation) error {
	want := sha256.Sum256([]byte(exp.rpID))
	if exp.rpID == "" || subtle.ConstantTimeCompare(ad.rpIDHash, want[:]) != 1 {
		return ErrPasskeyRelyingParty
	}
	if !ad.has(passkeyFlagUserPresent) {
		return ErrPasskeyUserPresent
	}
	if !ad.has(passkeyFlagUserVerified) {
		return ErrPasskeyUserVerified
	}
	if ad.has(passkeyFlagBackedUp) && !ad.has(passkeyFlagBackupEligible) {
		return ErrPasskeyBackupFlags
	}
	return nil
}

func coseError(err error) error {
	if err == errCOSEUnsupported {
		return ErrPasskeyAlgorithm
	}
	return ErrPasskeyKey
}

// passkeyRegistration is a verified new credential.
type passkeyRegistration struct {
	credentialID   []byte
	publicKey      []byte
	algorithm      int64
	signCount      uint32
	backupEligible bool
	backedUp       bool
}

// verifyPasskeyRegistration runs the registration procedure on an authenticator's response.
func verifyPasskeyRegistration(exp passkeyExpectation, clientDataJSON, attestationObject []byte) (*passkeyRegistration, error) {
	if len(clientDataJSON) > passkeyMaxClientDataBytes || len(attestationObject) > passkeyMaxAttestationBytes {
		return nil, ErrPasskeyTooLarge
	}
	cd, err := parsePasskeyClientData(clientDataJSON)
	if err != nil {
		return nil, err
	}
	if err := cd.check("webauthn.create", exp); err != nil {
		return nil, err
	}
	att, err := decodeCBOR(attestationObject, false)
	if err != nil || att.kind != cborMap || len(att.pairs) != 3 {
		return nil, ErrPasskeyAttestation
	}
	format, okFmt := att.textKey("fmt")
	statement, okStmt := att.textKey("attStmt")
	rawAuthData, okData := att.textKey("authData")
	if !okFmt || !okStmt || !okData || format.kind != cborText || statement.kind != cborMap || rawAuthData.kind != cborBytes {
		return nil, ErrPasskeyAttestation
	}
	if string(format.bytes) == "none" && len(statement.pairs) != 0 {
		return nil, ErrPasskeyAttestation
	}
	if len(rawAuthData.bytes) > passkeyMaxRegistrationAuthData {
		return nil, ErrPasskeyTooLarge
	}
	ad, err := parsePasskeyAuthData(rawAuthData.bytes)
	if err != nil {
		return nil, err
	}
	if !ad.has(passkeyFlagAttestedData) {
		return nil, ErrPasskeyAuthData
	}
	if err := ad.checkCommon(exp); err != nil {
		return nil, err
	}
	key, err := parseCOSEPublicKey(ad.publicKey)
	if err != nil {
		return nil, coseError(err)
	}
	return &passkeyRegistration{
		credentialID:   append([]byte(nil), ad.credentialID...),
		publicKey:      append([]byte(nil), ad.publicKey...),
		algorithm:      key.alg,
		signCount:      ad.signCount,
		backupEligible: ad.has(passkeyFlagBackupEligible),
		backedUp:       ad.has(passkeyFlagBackedUp),
	}, nil
}

// passkeyRecord is the stored state of a credential that an assertion is checked against.
type passkeyRecord struct {
	publicKey      []byte
	signCount      uint32
	backupEligible bool
}

// passkeyAssertion is the state a verified assertion reports.
type passkeyAssertion struct {
	signCount uint32
	backedUp  bool
}

// verifyPasskeyAssertion runs the authentication procedure on an authenticator's response. When
// everything including the signature is valid but the signature counter did not move forward, it
// returns ErrPasskeyCounter: only the holder of the private key can cause that outcome.
func verifyPasskeyAssertion(exp passkeyExpectation, rec passkeyRecord, clientDataJSON, authData, signature []byte) (*passkeyAssertion, error) {
	if len(clientDataJSON) > passkeyMaxClientDataBytes || len(authData) > passkeyMaxAssertionAuthData ||
		len(signature) > passkeyMaxSignatureBytes {
		return nil, ErrPasskeyTooLarge
	}
	cd, err := parsePasskeyClientData(clientDataJSON)
	if err != nil {
		return nil, err
	}
	if err := cd.check("webauthn.get", exp); err != nil {
		return nil, err
	}
	ad, err := parsePasskeyAuthData(authData)
	if err != nil {
		return nil, err
	}
	if ad.has(passkeyFlagAttestedData) {
		return nil, ErrPasskeyAuthData
	}
	if err := ad.checkCommon(exp); err != nil {
		return nil, err
	}
	if ad.has(passkeyFlagBackupEligible) != rec.backupEligible {
		return nil, ErrPasskeyBackupFlags
	}
	key, err := parseCOSEPublicKey(rec.publicKey)
	if err != nil {
		return nil, coseError(err)
	}
	clientDataHash := sha256.Sum256(clientDataJSON)
	signed := make([]byte, 0, len(authData)+len(clientDataHash))
	signed = append(signed, authData...)
	signed = append(signed, clientDataHash[:]...)
	if !key.verify(signed, signature) {
		return nil, ErrPasskeySignature
	}
	// Synced passkeys report zero forever; any other counter must strictly increase.
	if (ad.signCount != 0 || rec.signCount != 0) && ad.signCount <= rec.signCount {
		return nil, ErrPasskeyCounter
	}
	return &passkeyAssertion{signCount: ad.signCount, backedUp: ad.has(passkeyFlagBackedUp)}, nil
}
