package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vibarr/vibarr/internal/db"
)

// PasskeyMaxPerUser bounds how many passkeys one account may hold.
const PasskeyMaxPerUser = 20

const (
	passkeyNameMaxRunes   = 64
	passkeyUserHandleSize = 32
)

var (
	ErrPasskeyNotAllowed    = errors.New("passkeys are not available for this account")
	ErrPasskeyLimit         = errors.New("this account already has the maximum number of passkeys")
	ErrPasskeyDuplicate     = errors.New("this passkey is already registered")
	ErrPasskeyNotFound      = errors.New("passkey not found")
	ErrPasskeyNameRequired  = errors.New("passkey name is required")
	ErrPasskeyOnlySignIn    = errors.New("this passkey is the only way to sign in to the account and cannot be removed")
	ErrPasskeyReconfirm     = errors.New("current password or authenticator code is not correct")
	errPasskeyUnknown       = &PasskeyError{"passkey is not registered"}
	errPasskeyUserHandle    = &PasskeyError{"passkey does not belong to the account it names"}
	errPasskeyAccountClosed = &PasskeyError{"account is disabled or may not use passkeys"}
	errPasskeyFlagged       = &PasskeyError{"passkey is blocked because it may have been copied"}
	errPasskeyResponse      = &PasskeyError{"passkey response is malformed"}
)

// Passkey describes a stored passkey. It never carries the credential ID or the public key.
type Passkey struct {
	ID             int64  `json:"id"`
	UserID         int64  `json:"user_id"`
	Username       string `json:"username,omitempty"`
	Name           string `json:"name"`
	RPID           string `json:"rp_id"`
	Origin         string `json:"origin"`
	Algorithm      string `json:"algorithm"`
	BackupEligible bool   `json:"backup_eligible"`
	BackedUp       bool   `json:"backed_up"`
	CloneWarning   bool   `json:"clone_warning"`
	CreatedAt      string `json:"created_at"`
	LastUsedAt     string `json:"last_used_at"`
}

// PasskeyOriginCount says how many passkeys were created at one address.
type PasskeyOriginCount struct {
	Origin string `json:"origin"`
	Count  int    `json:"count"`
}

const passkeyColumns = "p.id, p.user_id, u.username, p.name, p.rp_id, p.origin, p.algorithm, p.backup_eligible, p.backed_up, p.clone_warning, p.created_at, p.last_used_at"

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPasskey(row rowScanner) (Passkey, error) {
	var p Passkey
	var alg int64
	var eligible, backedUp, warned int
	if err := row.Scan(&p.ID, &p.UserID, &p.Username, &p.Name, &p.RPID, &p.Origin, &alg, &eligible, &backedUp, &warned, &p.CreatedAt, &p.LastUsedAt); err != nil {
		return Passkey{}, err
	}
	p.Algorithm = PasskeyAlgorithmName(alg)
	p.BackupEligible = eligible != 0
	p.BackedUp = backedUp != 0
	p.CloneWarning = warned != 0
	return p, nil
}

func (s *Service) queryPasskeys(ctx context.Context, where string, args ...any) ([]Passkey, error) {
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT "+passkeyColumns+" FROM passkeys p JOIN users u ON u.id = p.user_id "+where+" ORDER BY p.id ASC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPasskeys returns one account's passkeys, oldest first.
func (s *Service) ListPasskeys(ctx context.Context, userID int64) ([]Passkey, error) {
	return s.queryPasskeys(ctx, "WHERE p.user_id = ?", userID)
}

// PasskeyPresence reports whether any passkey exists for the relying-party ID, and whether any
// exists at all.
func (s *Service) PasskeyPresence(ctx context.Context, rpID string) (here bool, anywhere bool, err error) {
	var hereCount, total int
	err = s.db.Main.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(CASE WHEN rp_id = ? THEN 1 ELSE 0 END), 0), COUNT(*) FROM passkeys", rpID,
	).Scan(&hereCount, &total)
	return hereCount > 0, total > 0, err
}

// PasskeyOrigins counts stored passkeys by the address they were created at.
func (s *Service) PasskeyOrigins(ctx context.Context) ([]PasskeyOriginCount, error) {
	rows, err := s.db.Main.QueryContext(ctx, "SELECT origin, COUNT(*) FROM passkeys GROUP BY origin ORDER BY origin ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyOriginCount{}
	for rows.Next() {
		var c PasskeyOriginCount
		if err := rows.Scan(&c.Origin, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func cleanPasskeyName(raw string) string {
	return db.SanitizeText(raw, passkeyNameMaxRunes)
}

// RenamePasskey changes the display name of one of the account's passkeys.
func (s *Service) RenamePasskey(ctx context.Context, userID, passkeyID int64, name string) (Passkey, error) {
	name = cleanPasskeyName(name)
	if name == "" {
		return Passkey{}, ErrPasskeyNameRequired
	}
	var out Passkey
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE passkeys SET name = ? WHERE id = ? AND user_id = ?", name, passkeyID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrPasskeyNotFound
		}
		out, err = scanPasskey(tx.QueryRowContext(ctx,
			"SELECT "+passkeyColumns+" FROM passkeys p JOIN users u ON u.id = p.user_id WHERE p.id = ?", passkeyID))
		return err
	})
	return out, err
}

// DeletePasskey removes one of the account's passkeys and returns what was removed. Removal is
// refused only when it would leave the account with no way to sign in at all, which cannot happen
// while the account has a password. A passkey is removed when its device is no longer trusted, so
// the account's other sessions end with it; keepSessionToken is the caller's session, which stays.
func (s *Service) DeletePasskey(ctx context.Context, userID, passkeyID int64, keepSessionToken ...string) (Passkey, int64, error) {
	keepToken := ""
	if len(keepSessionToken) > 0 {
		keepToken = keepSessionToken[0]
	}
	var out Passkey
	var signedOut int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = scanPasskey(tx.QueryRowContext(ctx,
			"SELECT "+passkeyColumns+" FROM passkeys p JOIN users u ON u.id = p.user_id WHERE p.id = ? AND p.user_id = ?", passkeyID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPasskeyNotFound
		}
		if err != nil {
			return err
		}
		var passwordHash string
		var remaining int
		if err := tx.QueryRowContext(ctx,
			"SELECT password_hash, (SELECT COUNT(*) FROM passkeys WHERE user_id = users.id AND id != ?) FROM users WHERE id = ?",
			passkeyID, userID,
		).Scan(&passwordHash, &remaining); err != nil {
			return err
		}
		if remaining == 0 && strings.TrimSpace(passwordHash) == "" {
			return ErrPasskeyOnlySignIn
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM passkeys WHERE id = ? AND user_id = ?", passkeyID, userID); err != nil {
			return err
		}
		signedOut, err = deleteOtherSessionsTx(ctx, tx, userID, keepToken)
		return err
	})
	return out, signedOut, err
}

// ConfirmIdentity re-checks who is at the keyboard before a sensitive account change: the current
// password when two-factor is off, or a fresh authenticator-app code when two-factor is on.
// When two-factor is enabled, the password alone is never sufficient (if also provided, it must
// still match before consuming a TOTP step).
func (s *Service) ConfirmIdentity(ctx context.Context, userID int64, password, totpCode string) error {
	var hash string
	var secret sql.NullString
	var totpEnabled, disabled int
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT password_hash, totp_secret, totp_enabled, disabled FROM users WHERE id = ?", userID,
	).Scan(&hash, &secret, &totpEnabled, &disabled)
	if err != nil || disabled != 0 {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return ErrPasskeyReconfirm
	}
	if totpEnabled != 0 {
		if password != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
			return ErrPasskeyReconfirm
		}
		code := strings.TrimSpace(totpCode)
		if code == "" || !secret.Valid || secret.String == "" {
			return ErrPasskeyReconfirm
		}
		plain := s.db.MustDecryptSecret("users.totp_secret", secret.String)
		if plain == "" || !s.acceptTOTP(userID, plain, code, time.Now().UTC()) {
			return ErrPasskeyReconfirm
		}
		return nil
	}
	if password == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return ErrPasskeyReconfirm
	}
	return nil
}

// passkeyUserHandle returns the account's WebAuthn user handle, creating it on first use. The
// handle is random and says nothing about the account (specification section 14.6.1).
func passkeyUserHandle(ctx context.Context, tx *sql.Tx, userID int64) ([]byte, error) {
	var handle []byte
	err := tx.QueryRowContext(ctx, "SELECT user_handle FROM passkey_users WHERE user_id = ?", userID).Scan(&handle)
	if err == nil {
		return handle, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	handle = make([]byte, passkeyUserHandleSize)
	if _, err := rand.Read(handle); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO passkey_users (user_id, user_handle, created_at) VALUES (?, ?, ?)",
		userID, handle, time.Now().UTC().Format(time.RFC3339Nano))
	return handle, err
}
