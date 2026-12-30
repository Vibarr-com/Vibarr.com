package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// SetupTOTP creates a new Base32 TOTP secret (RFC 6238) and holds it in memory for 10 minutes
// pending verification so re-opening 2FA setup never overwrites a live secret or locks the user out.
func (s *Service) SetupTOTP(ctx context.Context, userID int64, username string) (secret string, otpauthURI string, err error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	secret = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf)

	s.pendingTOTPMu.Lock()
	if s.pendingTOTP == nil {
		s.pendingTOTP = map[int64]pendingTOTPEntry{}
	}
	// Sweep abandoned setups so the pending map only ever holds live 10-minute windows.
	now := time.Now()
	for id, ent := range s.pendingTOTP {
		if !now.Before(ent.expiresAt) {
			delete(s.pendingTOTP, id)
		}
	}
	s.pendingTOTP[userID] = pendingTOTPEntry{secret: secret, expiresAt: now.Add(10 * time.Minute)}
	s.pendingTOTPMu.Unlock()

	label := url.PathEscape("Vibarr:" + username)
	otpauthURI = fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=Vibarr&algorithm=SHA1&digits=6&period=30", label, secret)
	return secret, otpauthURI, nil
}

// ConfirmCurrentTOTP checks code against the user's active authenticator. It passes when the
// user has none and fails when one is active and the code is missing, wrong or already used.
func (s *Service) ConfirmCurrentTOTP(ctx context.Context, userID int64, code string) error {
	var stored sql.NullString
	var enabled int
	if err := s.db.Main.QueryRowContext(ctx, "SELECT totp_secret, totp_enabled FROM users WHERE id = ?", userID).Scan(&stored, &enabled); err != nil {
		return err
	}
	if enabled == 0 {
		return nil
	}
	secret := s.db.MustDecryptSecret("users.totp_secret", stored.String)
	if secret == "" || !s.acceptTOTP(userID, secret, code, time.Now().UTC()) {
		return errors.New("two-factor authentication is already on: enter the current 6-digit code to replace the authenticator")
	}
	return nil
}

// VerifyAndEnableTOTP checks a 6-digit TOTP code against the pending (or legacy stored) secret,
// persists it atomically, enables 2FA, and revokes any other active sessions for that user.
func (s *Service) VerifyAndEnableTOTP(ctx context.Context, userID int64, code string, keepSessionToken ...string) error {
	keepToken := ""
	if len(keepSessionToken) > 0 {
		keepToken = keepSessionToken[0]
	}
	var secret string
	s.pendingTOTPMu.Lock()
	if ent, ok := s.pendingTOTP[userID]; ok {
		if time.Now().Before(ent.expiresAt) {
			secret = ent.secret
		} else {
			delete(s.pendingTOTP, userID)
		}
	}
	s.pendingTOTPMu.Unlock()

	if secret == "" {
		// Backwards-compatible fallback if a pre-upgrade DB already had a pending totp_secret.
		var stored sql.NullString
		if err := s.db.Main.QueryRowContext(ctx, "SELECT totp_secret FROM users WHERE id = ?", userID).Scan(&stored); err == nil && stored.Valid {
			secret = s.db.MustDecryptSecret("users.totp_secret", stored.String)
		}
	}
	if secret == "" {
		return errors.New("2FA setup has not been started or has expired — click Setup 2FA again")
	}
	if !s.acceptTOTP(userID, secret, code, time.Now().UTC()) {
		return errors.New("invalid 6-digit authenticator code")
	}
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE users SET totp_secret = ?, totp_enabled = 1, recovery_key_hash = '' WHERE id = ?", s.db.EncryptSecret("users.totp_secret", secret), userID); err != nil {
			return err
		}
		_, err := deleteOtherSessionsTx(ctx, tx, userID, keepToken)
		return err
	}); err != nil {
		return err
	}
	s.pendingTOTPMu.Lock()
	delete(s.pendingTOTP, userID)
	s.pendingTOTPMu.Unlock()
	return nil
}

// ErrTOTPNotEnabled is returned when disabling 2FA on an account that does not have it enabled.
var ErrTOTPNotEnabled = errors.New("two-factor authentication is not enabled")

// DisableTOTP verifies both the current password and a fresh 6-digit authenticator code before
// turning off 2FA, clearing the secret and recovery key, and revoking other active sessions.
// Password is checked first so a wrong password never consumes a valid TOTP time-step.
func (s *Service) DisableTOTP(ctx context.Context, userID int64, password, code string, keepSessionToken ...string) error {
	keepToken := ""
	if len(keepSessionToken) > 0 {
		keepToken = keepSessionToken[0]
	}
	var hash string
	var stored sql.NullString
	var enabled, disabled int
	if err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT password_hash, totp_secret, totp_enabled, disabled FROM users WHERE id = ?",
		userID,
	).Scan(&hash, &stored, &enabled, &disabled); err != nil || disabled != 0 {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return ErrPasskeyReconfirm
	}
	if enabled == 0 {
		return ErrTOTPNotEnabled
	}
	if password == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return errors.New("current password and a fresh 6-digit authenticator code are required to disable 2FA")
	}
	plainSecret := s.db.MustDecryptSecret("users.totp_secret", stored.String)
	if plainSecret == "" || !s.acceptTOTP(userID, plainSecret, strings.TrimSpace(code), time.Now().UTC()) {
		return errors.New("current password and a fresh 6-digit authenticator code are required to disable 2FA")
	}
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE users SET totp_enabled = 0, totp_secret = '', recovery_key_hash = '' WHERE id = ?", userID); err != nil {
			return err
		}
		_, err := deleteOtherSessionsTx(ctx, tx, userID, keepToken)
		return err
	}); err != nil {
		return err
	}
	s.pendingTOTPMu.Lock()
	delete(s.pendingTOTP, userID)
	s.pendingTOTPMu.Unlock()
	return nil
}

var recoveryWords = []string{
	"amber", "anchor", "atlas", "aurora", "beacon", "breeze", "canyon", "cedar",
	"citadel", "cobalt", "comet", "compass", "coral", "crest", "crown", "crystal",
	"delta", "drift", "eagle", "ember", "falcon", "fjord", "forge", "frost",
	"glacier", "golden", "granite", "harbor", "haven", "horizon", "ivory", "jasper",
	"lantern", "laurel", "mariner", "meadow", "meridian", "meteor", "monarch", "nebula",
	"noble", "obsidian", "onyx", "oracle", "orbit", "osprey", "phoenix", "pioneer",
	"prism", "quartz", "raven", "redwood", "ridge", "saber", "sapphire", "sentinel",
	"sierra", "silver", "solstice", "spark", "spire", "starlight", "summit", "tempest",
	"timber", "titan", "trident", "tundra", "valiant", "vanguard", "velvet", "vertex",
	"voyager", "warden", "willow", "zephyr",
}

// GenerateRecoveryKey creates a one-time human-readable recovery key (stored as bcrypt hash).
func (s *Service) GenerateRecoveryKey(ctx context.Context, userID int64) (string, error) {
	wordMax := big.NewInt(int64(len(recoveryWords)))
	parts := make([]string, 6)
	for i := range parts {
		n, err := rand.Int(rand.Reader, wordMax)
		if err != nil {
			return "", err
		}
		parts[i] = recoveryWords[n.Int64()]
	}
	numN, err := rand.Int(rand.Reader, big.NewInt(90))
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s-%d", strings.Join(parts, "-"), numN.Int64()+10)

	hash, err := bcrypt.GenerateFromPassword([]byte(key), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET recovery_key_hash = ? WHERE id = ?", string(hash), userID)
		return err
	})
	return key, err
}

// AuthenticateWithTOTP verifies username, password, and optional 2FA code (or one-time recovery key) if enabled.
// Password is always verified via bcrypt before evaluating hard account expiration to prevent username enumeration.
func (s *Service) AuthenticateWithTOTP(ctx context.Context, username, password, totpCode string) (*User, bool, error) {
	var u User
	var hash, pinHash string
	var secret, recoveryHash sql.NullString
	var totpEnabled, disabled, autoApprove, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id, username, password_hash, role, weekly_quota, quota_period, max_streams, expires_at, grace_days, renewal_requested_at, renewal_note, pin_hash, curfew_json, prefs_json, auto_approve, max_rating, totp_secret, totp_enabled, disabled, recovery_key_hash, can_stream_ondemand, can_download, can_view_photos, ondemand_vpn_warn_dismissed FROM users WHERE LOWER(username) = LOWER(?) ORDER BY id ASC LIMIT 1",
		strings.TrimSpace(username),
	).Scan(&u.ID, &u.Username, &hash, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &autoApprove, &u.MaxRating, &secret, &totpEnabled, &disabled, &recoveryHash, &canStream, &canDownload, &canViewPhotos, &vpnDismiss)
	if err != nil || disabled != 0 {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return nil, false, ErrInvalidCreds
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, false, ErrInvalidCreds
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(u.Role, u.ExpiresAt, s.EffectiveGraceDays(ctx, u.GraceDays), time.Now().UTC())
	if hardExp {
		return nil, false, &AccountExpiredError{ExpiresAt: u.ExpiresAt, GraceEndsAt: graceEnd}
	}
	u.InGrace = inGrace
	u.GraceEndsAt = graceEnd
	u.HasPIN = strings.TrimSpace(pinHash) != ""
	u.QuotaPeriod = NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = ClampMaxStreams(u.MaxStreams)
	u.CanStreamOnDemand = u.Role == "owner" || canStream != 0
	u.CanDownload = u.Role == "owner" || canDownload != 0
	u.CanViewPhotos = u.Role == "owner" || canViewPhotos != 0
	u.OnDemandVPNWarnDismissed = vpnDismiss != 0
	if totpEnabled != 0 {
		plainSecret := ""
		if secret.Valid && secret.String != "" {
			plainSecret = s.db.MustDecryptSecret("users.totp_secret", secret.String)
		}
		cleanCode := strings.TrimSpace(totpCode)
		if cleanCode == "" {
			return nil, true, errors.New("2FA code required")
		}
		if plainSecret == "" || !s.acceptTOTP(u.ID, plainSecret, cleanCode, time.Now().UTC()) {
			// Accept one-time recovery key if the user lost their authenticator device; burn key & disable 2FA on use.
			recovered := false
			if recoveryHash.Valid && recoveryHash.String != "" &&
				bcrypt.CompareHashAndPassword([]byte(recoveryHash.String), []byte(strings.ToLower(cleanCode))) == nil {
				if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
					res, uerr := tx.ExecContext(ctx,
						"UPDATE users SET totp_enabled = 0, totp_secret = '', recovery_key_hash = '' WHERE id = ? AND recovery_key_hash = ?",
						u.ID, recoveryHash.String,
					)
					if uerr != nil {
						return uerr
					}
					if n, _ := res.RowsAffected(); n == 0 {
						return errors.New("recovery key already used")
					}
					_, serr := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", u.ID)
					return serr
				}); werr == nil {
					recovered = true
					u.RecoveredWithKey = true
				}
			}
			if !recovered {
				return nil, true, errors.New("invalid 2FA code")
			}
		}
	}
	u.AutoApprove = autoApprove != 0 && u.Role != "kid"
	u.TOTPEnabled = totpEnabled != 0 && !u.RecoveredWithKey
	u.AuthMethod = "session"
	u.Scopes = ScopesForRole(u.Role)
	return &u, false, nil
}

// maxUsedTOTPEntries bounds the replay-tracking map; stale entries are swept once it is exceeded.
const maxUsedTOTPEntries = 4096

// acceptTOTP validates code for userID and enforces RFC 6238 §5.2 single use: a code is only
// accepted when its time-step is newer than the last step accepted for that user, so the same
// (or an older) code can never be replayed within its ±30s validity window.
func (s *Service) acceptTOTP(userID int64, secret, code string, now time.Time) bool {
	step, ok := matchTOTPStep(secret, code, now)
	if !ok {
		return false
	}
	s.usedTOTPMu.Lock()
	defer s.usedTOTPMu.Unlock()
	if s.usedTOTP == nil {
		s.usedTOTP = map[int64]usedTOTPEntry{}
	}
	if last, seen := s.usedTOTP[userID]; seen && last.secret == secret && step <= last.step {
		return false
	}
	if len(s.usedTOTP) >= maxUsedTOTPEntries {
		// Entries older than the ±1 skew window can no longer block anything; drop them.
		cutoff := now.Unix()/30 - 2
		for id, st := range s.usedTOTP {
			if st.step < cutoff {
				delete(s.usedTOTP, id)
			}
		}
	}
	s.usedTOTP[userID] = usedTOTPEntry{step: step, secret: secret}
	return true
}

// ValidateTOTP validates a 6-digit RFC 6238 TOTP code with ±1 step (30s) clock-skew tolerance.
// It is stateless; login and 2FA enrolment go through acceptTOTP, which also blocks replays.
func ValidateTOTP(secret, code string, now time.Time) bool {
	_, ok := matchTOTPStep(secret, code, now)
	return ok
}

// matchTOTPStep returns the 30-second time-step the code matches within ±1 step of now.
func matchTOTPStep(secret, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(strings.ReplaceAll(code, " ", ""))
	if len(code) != 6 {
		return 0, false
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return 0, false
	}
	step := now.Unix() / 30
	matched, found := int64(0), false
	// Check every candidate step (no early return) so timing does not reveal which step matched.
	for _, offset := range []int64{-1, 0, 1} {
		if subtle.ConstantTimeCompare([]byte(ComputeTOTP(key, step+offset)), []byte(code)) == 1 && !found {
			matched, found = step+offset, true
		}
	}
	return matched, found
}

// ComputeTOTP computes a 6-digit TOTP code for a given key and 30-second counter.
func ComputeTOTP(key []byte, counter int64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	binCode := (int(sum[offset]&0x7f) << 24) |
		(int(sum[offset+1]&0xff) << 16) |
		(int(sum[offset+2]&0xff) << 8) |
		int(sum[offset+3]&0xff)
	return fmt.Sprintf("%06d", binCode%1_000_000)
}
