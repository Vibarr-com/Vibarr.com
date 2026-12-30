package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

// PasskeyRelyingParty is the address a passkey ceremony runs at. The caller resolves it from the
// addresses the owner configured; it is never taken from a request header on its own.
type PasskeyRelyingParty struct {
	ID     string // relying-party ID: the host name of Origin, never an IP address
	Origin string // scheme://host[:port] exactly as a browser reports it
}

type passkeyDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type passkeyParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// PasskeyCreationOptions is sent to the browser to create a passkey. PublicKey follows the JSON
// form of PublicKeyCredentialCreationOptions with binary members in base64url.
type PasskeyCreationOptions struct {
	Ceremony  string `json:"ceremony"`
	PublicKey struct {
		RP struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"rp"`
		User struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"user"`
		Challenge              string              `json:"challenge"`
		PubKeyCredParams       []passkeyParam      `json:"pubKeyCredParams"`
		Timeout                int64               `json:"timeout"`
		ExcludeCredentials     []passkeyDescriptor `json:"excludeCredentials"`
		AuthenticatorSelection struct {
			ResidentKey        string `json:"residentKey"`
			RequireResidentKey bool   `json:"requireResidentKey"`
			UserVerification   string `json:"userVerification"`
		} `json:"authenticatorSelection"`
		Attestation string `json:"attestation"`
	} `json:"publicKey"`
}

// PasskeyRequestOptions is sent to the browser to sign in with a passkey. The allow list is empty
// so the browser offers the discoverable passkeys it holds for this address.
type PasskeyRequestOptions struct {
	Ceremony  string `json:"ceremony"`
	PublicKey struct {
		Challenge        string              `json:"challenge"`
		Timeout          int64               `json:"timeout"`
		RPID             string              `json:"rpId"`
		AllowCredentials []passkeyDescriptor `json:"allowCredentials"`
		UserVerification string              `json:"userVerification"`
	} `json:"publicKey"`
}

// PasskeyCredentialResponse is the browser's answer to either ceremony, in the JSON form of
// PublicKeyCredential with binary members in base64url.
type PasskeyCredentialResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AttestationObject string `json:"attestationObject"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"userHandle"`
	} `json:"response"`
}

// PasskeyLogin is the outcome of a passkey sign-in attempt that reached a stored passkey.
type PasskeyLogin struct {
	User    *User
	Passkey Passkey
}

const passkeyTimeoutMillis = int64(PasskeyCeremonyTTL / time.Millisecond)

func passkeyBinding(secret string) string {
	if secret == "" {
		return ""
	}
	return sha256Hex("passkey-ceremony:" + secret)
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// decodeB64URL decodes an unpadded base64url member no longer than maxBytes once decoded. The
// length is checked on the text first so nothing oversized is ever decoded.
func decodeB64URL(s string, maxBytes int) ([]byte, error) {
	if len(s) > base64.RawURLEncoding.EncodedLen(maxBytes) {
		return nil, ErrPasskeyTooLarge
	}
	out, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, errPasskeyResponse
	}
	return out, nil
}

// PasskeyCredentialKey returns a short stable label for the credential a response names, for rate
// limiting. It is the same whether or not that credential exists. ok is false when the response
// does not carry a well-formed credential ID.
func PasskeyCredentialKey(resp PasskeyCredentialResponse) (key string, ok bool) {
	id, err := decodeB64URL(resp.RawID, passkeyMaxCredentialIDBytes)
	if err != nil || len(id) < passkeyMinCredentialIDBytes {
		return "", false
	}
	sum := sha256.Sum256(id)
	return "passkey:" + b64url(sum[:16]), true
}

// credentialID returns the credential ID a response names after checking that its two spellings
// agree and that its length is within the specification's bounds.
func (resp PasskeyCredentialResponse) credentialID() ([]byte, error) {
	if resp.Type != "public-key" {
		return nil, errPasskeyResponse
	}
	id, err := decodeB64URL(resp.RawID, passkeyMaxCredentialIDBytes)
	if err != nil {
		return nil, err
	}
	if len(id) < passkeyMinCredentialIDBytes {
		return nil, ErrPasskeyCredentialID
	}
	if resp.ID != resp.RawID {
		return nil, errPasskeyResponse
	}
	return id, nil
}

// BeginPasskeyRegistration issues the challenge for creating a passkey on the signed-in account.
// sessionToken ties the challenge to the browser session that asked for it.
func (s *Service) BeginPasskeyRegistration(ctx context.Context, user *User, sessionToken string, rp PasskeyRelyingParty) (*PasskeyCreationOptions, error) {
	if user == nil || user.Role == "kid" || user.AuthMethod != "session" || sessionToken == "" {
		return nil, ErrPasskeyNotAllowed
	}
	var handle []byte
	exclude := []passkeyDescriptor{}
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE user_id = ?", user.ID).Scan(&count); err != nil {
			return err
		}
		if count >= PasskeyMaxPerUser {
			return ErrPasskeyLimit
		}
		var err error
		if handle, err = passkeyUserHandle(ctx, tx, user.ID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT credential_id FROM passkeys WHERE user_id = ? AND rp_id = ? ORDER BY id ASC", user.ID, rp.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id []byte
			if err := rows.Scan(&id); err != nil {
				return err
			}
			exclude = append(exclude, passkeyDescriptor{Type: "public-key", ID: b64url(id)})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	ceremony, challenge, err := s.passkeyCeremonies.issue(passkeyCeremony{
		purpose: passkeyPurposeRegister,
		rpID:    rp.ID,
		origin:  rp.Origin,
		userID:  user.ID,
		binding: passkeyBinding(sessionToken),
		client:  "user:" + user.Username,
	})
	if err != nil {
		return nil, err
	}
	opts := &PasskeyCreationOptions{Ceremony: ceremony}
	pk := &opts.PublicKey
	pk.RP.ID = rp.ID
	pk.RP.Name = "Vibarr"
	pk.User.ID = b64url(handle)
	pk.User.Name = user.Username
	pk.User.DisplayName = user.Username
	pk.Challenge = b64url(challenge)
	for _, alg := range passkeyAlgorithms {
		pk.PubKeyCredParams = append(pk.PubKeyCredParams, passkeyParam{Type: "public-key", Alg: alg})
	}
	pk.Timeout = passkeyTimeoutMillis
	pk.ExcludeCredentials = exclude
	pk.AuthenticatorSelection.ResidentKey = "required"
	pk.AuthenticatorSelection.RequireResidentKey = true
	pk.AuthenticatorSelection.UserVerification = "required"
	pk.Attestation = "none"
	return opts, nil
}

// FinishPasskeyRegistration verifies the browser's answer and stores the new passkey.
// originAllowed is asked again at this point, so an address the owner removed while the browser
// prompt was open is refused.
func (s *Service) FinishPasskeyRegistration(ctx context.Context, user *User, sessionToken, ceremonyID, name string, originAllowed func(string) bool, resp PasskeyCredentialResponse) (Passkey, error) {
	if user == nil || user.Role == "kid" || user.AuthMethod != "session" {
		return Passkey{}, ErrPasskeyNotAllowed
	}
	ceremony, err := s.passkeyCeremonies.take(ceremonyID, passkeyPurposeRegister, passkeyBinding(sessionToken))
	if err != nil || ceremony.userID != user.ID {
		return Passkey{}, ErrPasskeyCeremony
	}
	if originAllowed == nil || !originAllowed(ceremony.origin) {
		return Passkey{}, ErrPasskeyOrigin
	}
	namedID, err := resp.credentialID()
	if err != nil {
		return Passkey{}, err
	}
	clientData, err := decodeB64URL(resp.Response.ClientDataJSON, passkeyMaxClientDataBytes)
	if err != nil {
		return Passkey{}, err
	}
	attestation, err := decodeB64URL(resp.Response.AttestationObject, passkeyMaxAttestationBytes)
	if err != nil {
		return Passkey{}, err
	}
	reg, err := verifyPasskeyRegistration(
		passkeyExpectation{challenge: ceremony.challenge, origin: ceremony.origin, rpID: ceremony.rpID}, clientData, attestation)
	if err != nil {
		return Passkey{}, err
	}
	if subtle.ConstantTimeCompare(namedID, reg.credentialID) != 1 {
		return Passkey{}, errPasskeyResponse
	}
	name = cleanPasskeyName(name)
	if name == "" {
		name = "Passkey"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var out Passkey
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var role string
		var disabled int
		if err := tx.QueryRowContext(ctx, "SELECT role, disabled FROM users WHERE id = ?", user.ID).Scan(&role, &disabled); err != nil || disabled != 0 || role == "kid" {
			return ErrPasskeyNotAllowed
		}
		var count, taken int
		if err := tx.QueryRowContext(ctx,
			"SELECT (SELECT COUNT(*) FROM passkeys WHERE user_id = ?), (SELECT COUNT(*) FROM passkeys WHERE credential_id = ?)",
			user.ID, reg.credentialID,
		).Scan(&count, &taken); err != nil {
			return err
		}
		if taken > 0 {
			return ErrPasskeyDuplicate
		}
		if count >= PasskeyMaxPerUser {
			return ErrPasskeyLimit
		}
		if _, err := passkeyUserHandle(ctx, tx, user.ID); err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO passkeys (user_id, credential_id, public_key, algorithm, sign_count, backup_eligible, backed_up, rp_id, origin, name, created_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
			user.ID, reg.credentialID, reg.publicKey, reg.algorithm, int64(reg.signCount), boolInt(reg.backupEligible), boolInt(reg.backedUp),
			ceremony.rpID, ceremony.origin, name, now,
		).Scan(&id); err != nil {
			return err
		}
		out, err = scanPasskey(tx.QueryRowContext(ctx,
			"SELECT "+passkeyColumns+" FROM passkeys p JOIN users u ON u.id = p.user_id WHERE p.id = ?", id))
		return err
	})
	return out, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// BeginPasskeyLogin issues the challenge for a passkey sign-in. browserSecret is a random value
// the anonymous browser holds in a cookie; clientKey groups requests for the per-client limit.
func (s *Service) BeginPasskeyLogin(clientKey, browserSecret string, rp PasskeyRelyingParty) (*PasskeyRequestOptions, error) {
	if browserSecret == "" {
		return nil, ErrPasskeyCeremony
	}
	ceremony, challenge, err := s.passkeyCeremonies.issue(passkeyCeremony{
		purpose: passkeyPurposeLogin,
		rpID:    rp.ID,
		origin:  rp.Origin,
		binding: passkeyBinding(browserSecret),
		client:  "client:" + normalizeCeremonyClient(clientKey),
	})
	if err != nil {
		return nil, err
	}
	opts := &PasskeyRequestOptions{Ceremony: ceremony}
	opts.PublicKey.Challenge = b64url(challenge)
	opts.PublicKey.Timeout = passkeyTimeoutMillis
	opts.PublicKey.RPID = rp.ID
	opts.PublicKey.AllowCredentials = []passkeyDescriptor{}
	opts.PublicKey.UserVerification = "required"
	return opts, nil
}

var (
	passkeyDecoyOnce sync.Once
	passkeyDecoyKey  *ecdsa.PublicKey
)

// burnPasskeyVerification spends one signature check on a throwaway key, so an attempt that
// names an unknown credential takes about as long as one that names a real one.
func burnPasskeyVerification(clientData, authData, signature []byte) {
	passkeyDecoyOnce.Do(func() {
		if key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err == nil {
			passkeyDecoyKey = &key.PublicKey
		}
	})
	if passkeyDecoyKey == nil {
		return
	}
	clientDataHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte(nil), authData...), clientDataHash[:]...))
	_ = ecdsa.VerifyASN1(passkeyDecoyKey, digest[:], signature)
}

// FinishPasskeyLogin verifies a passkey sign-in. A returned *PasskeyLogin with a nil error is a
// successful sign-in: the person was verified by their device, so no further factor is needed.
// With ErrPasskeyCounter the login is also returned, to name the passkey that was just blocked.
// ErrPasskeyCeremony means the challenge was missing or stale; every other error must be reported
// to the caller's client as one and the same failure.
func (s *Service) FinishPasskeyLogin(ctx context.Context, ceremonyID, browserSecret string, originAllowed func(string) bool, resp PasskeyCredentialResponse) (*PasskeyLogin, error) {
	ceremony, err := s.passkeyCeremonies.take(ceremonyID, passkeyPurposeLogin, passkeyBinding(browserSecret))
	if err != nil {
		return nil, ErrPasskeyCeremony
	}
	if originAllowed == nil || !originAllowed(ceremony.origin) {
		return nil, ErrPasskeyOrigin
	}
	credentialID, err := resp.credentialID()
	if err != nil {
		return nil, err
	}
	clientData, err := decodeB64URL(resp.Response.ClientDataJSON, passkeyMaxClientDataBytes)
	if err != nil {
		return nil, err
	}
	authData, err := decodeB64URL(resp.Response.AuthenticatorData, passkeyMaxAssertionAuthData)
	if err != nil {
		return nil, err
	}
	signature, err := decodeB64URL(resp.Response.Signature, passkeyMaxSignatureBytes)
	if err != nil {
		return nil, err
	}
	userHandle, err := decodeB64URL(resp.Response.UserHandle, 64)
	if err != nil {
		return nil, err
	}

	var (
		pk             Passkey
		role           string
		expiresAt      string
		graceDays      int
		publicKey      []byte
		storedHandle   []byte
		signCount      int64
		disabled       int
		backupEligible int
	)
	err = s.db.Main.QueryRowContext(ctx,
		"SELECT p.id, p.user_id, u.username, u.role, u.disabled, u.expires_at, u.grace_days, p.name, p.rp_id, p.origin, p.public_key, p.sign_count, p.backup_eligible, p.clone_warning, h.user_handle "+
			"FROM passkeys p JOIN users u ON u.id = p.user_id JOIN passkey_users h ON h.user_id = p.user_id WHERE p.credential_id = ?",
		credentialID,
	).Scan(&pk.ID, &pk.UserID, &pk.Username, &role, &disabled, &expiresAt, &graceDays, &pk.Name, &pk.RPID, &pk.Origin, &publicKey, &signCount, &backupEligible, &pk.CloneWarning, &storedHandle)
	if err != nil {
		burnPasskeyVerification(clientData, authData, signature)
		return nil, errPasskeyUnknown
	}

	assertion, verifyErr := verifyPasskeyAssertion(
		passkeyExpectation{challenge: ceremony.challenge, origin: ceremony.origin, rpID: ceremony.rpID},
		passkeyRecord{publicKey: publicKey, signCount: uint32(signCount), backupEligible: backupEligible != 0},
		clientData, authData, signature)
	if verifyErr != nil && !errors.Is(verifyErr, ErrPasskeyCounter) {
		return nil, verifyErr
	}
	// From here on the signature is known to be valid for the stored key.
	if pk.RPID != ceremony.rpID {
		return nil, ErrPasskeyRelyingParty
	}
	// The sign-in names no account, so the passkey itself must: the user handle it returns has
	// to be the handle of the account that owns the credential.
	if len(userHandle) == 0 || subtle.ConstantTimeCompare(userHandle, storedHandle) != 1 {
		return nil, errPasskeyUserHandle
	}
	nowTime := time.Now().UTC()
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(role, expiresAt, s.EffectiveGraceDays(ctx, graceDays), nowTime)
	if disabled != 0 || role == "kid" || hardExp {
		return nil, errPasskeyAccountClosed
	}
	if pk.CloneWarning {
		return nil, errPasskeyFlagged
	}
	login := &PasskeyLogin{
		User: &User{
			ID:          pk.UserID,
			Username:    pk.Username,
			Role:        role,
			ExpiresAt:   expiresAt,
			GraceDays:   graceDays,
			InGrace:     inGrace,
			GraceEndsAt: graceEnd,
			AuthMethod:  "session",
			Scopes:      ScopesForRole(role),
		},
		Passkey: pk,
	}
	now := nowTime.Format(time.RFC3339Nano)
	defaultGrace := s.EffectiveGraceDays(ctx, -1)
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if verifyErr != nil {
			_, err := tx.ExecContext(ctx, "UPDATE passkeys SET clone_warning = 1 WHERE id = ?", pk.ID)
			return err
		}
		// Re-read the counter inside the write so two sign-ins racing on the same passkey are
		// judged one after the other.
		var current int64
		var stillRole string
		var stillDisabled, stillGrace int
		var stillExpires string
		if err := tx.QueryRowContext(ctx,
			"SELECT p.sign_count, u.role, u.disabled, u.expires_at, u.grace_days FROM passkeys p JOIN users u ON u.id = p.user_id WHERE p.id = ?", pk.ID,
		).Scan(&current, &stillRole, &stillDisabled, &stillExpires, &stillGrace); err != nil || stillDisabled != 0 || stillRole == "kid" {
			return errPasskeyAccountClosed
		}
		effGrace := defaultGrace
		if stillGrace >= 0 {
			effGrace = clampGraceDays(stillGrace)
		}
		stillHardExp, stillInGrace, stillGraceEnd := EvaluateAccountExpiry(stillRole, stillExpires, effGrace, nowTime)
		if stillHardExp {
			return errPasskeyAccountClosed
		}
		login.User.Role = stillRole
		login.User.ExpiresAt = stillExpires
		login.User.GraceDays = stillGrace
		login.User.InGrace = stillInGrace
		login.User.GraceEndsAt = stillGraceEnd
		login.User.Scopes = ScopesForRole(stillRole)
		if (assertion.signCount != 0 || current != 0) && int64(assertion.signCount) <= current {
			verifyErr = ErrPasskeyCounter
			_, err := tx.ExecContext(ctx, "UPDATE passkeys SET clone_warning = 1 WHERE id = ?", pk.ID)
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE passkeys SET sign_count = ?, backed_up = ?, last_used_at = ? WHERE id = ?",
			int64(assertion.signCount), boolInt(assertion.backedUp), now, pk.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if verifyErr != nil {
		login.Passkey.CloneWarning = true
		return login, verifyErr
	}
	return login, nil
}
