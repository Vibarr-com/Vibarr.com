package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var (
	// ErrWrongPassword is returned when the current password supplied for a change does not match.
	ErrWrongPassword = errors.New("current password is incorrect")
	// ErrSamePassword is returned when the new password equals the current one.
	ErrSamePassword = errors.New("new password must be different from the current password")
	// ErrOwnerPasswordProtected is returned when one account tries to set another owner's password.
	ErrOwnerPasswordProtected = errors.New("an owner's password can only be changed by that owner")
	// ErrNoOwner is returned when an owner reset is requested before setup created an owner.
	ErrNoOwner = errors.New("no owner account exists yet")
)

// ValidatePassword applies the same length rules used when an account is created.
func ValidatePassword(password string) error {
	if len(password) < 8 {
		return ErrWeakPassword
	}
	if len(password) > 72 {
		return ErrPasswordTooLong
	}
	return nil
}

// ChangePassword replaces a user's password after checking the current one, then signs out every
// other session and every paired TV or phone app of that user. keepToken is the caller's session,
// which stays signed in.
func (s *Service) ChangePassword(ctx context.Context, userID int64, current, next, keepToken string) (sessions, devices int64, err error) {
	if err := ValidatePassword(next); err != nil {
		return 0, 0, err
	}
	var hash string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id = ? AND disabled = 0", userID).Scan(&hash); err != nil {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(current))
		return 0, 0, ErrWrongPassword
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(current)) != nil {
		return 0, 0, ErrWrongPassword
	}
	if current == next {
		return 0, 0, ErrSamePassword
	}
	nextHash, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return 0, 0, err
	}
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?", string(nextHash), userID, hash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrWrongPassword
		}
		res, err = tx.ExecContext(ctx, "UPDATE watch_devices SET revoked_at = ? WHERE user_id = ? AND revoked_at = ''", time.Now().UTC().Format(time.RFC3339), userID)
		if err != nil {
			return err
		}
		devices, _ = res.RowsAffected()
		if err := deletePairCodesTx(ctx, tx, userID); err != nil {
			return err
		}
		sessions, err = deleteOtherSessionsTx(ctx, tx, userID, keepToken)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return sessions, devices, nil
}

// SetHouseholdPassword lets an owner give a member or kid a new password when they forgot theirs.
// Every session, passkey, API key and paired device of that user is removed and two-factor sign-in
// is switched off, so the new password alone opens the account. Owner accounts are never changed here.
func (s *Service) SetHouseholdPassword(ctx context.Context, userID int64, next string) error {
	if err := ValidatePassword(next); err != nil {
		return err
	}
	nextHash, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var role string
		if err := tx.QueryRowContext(ctx, "SELECT role FROM users WHERE id = ?", userID).Scan(&role); err != nil {
			return err
		}
		if role == "owner" {
			return ErrOwnerPasswordProtected
		}
		if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ?, totp_enabled = 0, totp_secret = '', recovery_key_hash = '' WHERE id = ?", string(nextHash), userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM passkeys WHERE user_id = ?", userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE user_id = ?", userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE watch_devices SET revoked_at = ? WHERE user_id = ? AND revoked_at = ''", time.Now().UTC().Format(time.RFC3339), userID); err != nil {
			return err
		}
		if err := deletePairCodesTx(ctx, tx, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
		return err
	})
}

// deletePairCodesTx cancels a user's pairing codes that have not been used yet, so a code started
// before the password changed cannot sign a new device in afterwards.
func deletePairCodesTx(ctx context.Context, tx *sql.Tx, userID int64) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM watch_pair_codes WHERE user_id = ?", userID)
	return err
}

// RevokeOtherSessions signs a user out everywhere except the session identified by keepToken.
func (s *Service) RevokeOtherSessions(ctx context.Context, userID int64, keepToken string) (int64, error) {
	var signedOut int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var err error
		signedOut, err = deleteOtherSessionsTx(ctx, tx, userID, keepToken)
		return err
	})
	return signedOut, err
}

func deleteOtherSessionsTx(ctx context.Context, tx *sql.Tx, userID int64, keepToken string) (int64, error) {
	keepHash := ""
	if keepToken != "" {
		keepHash = sha256Hex(keepToken)
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND token_hash != ?", userID, keepHash)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ResetOwnerAccess gives the primary owner account a new password, switches its two-factor sign-in off,
// re-enables it if it was disabled, disables any additional owner accounts, and revokes API keys,
// passkeys, profile PINs, and sessions across all owner accounts. Every browser enrolled for household profile
// switching is unenrolled. It exists for the offline recovery path only and must never be wired to a network request.
func (s *Service) ResetOwnerAccess(ctx context.Context, next string) (string, error) {
	username, _, err := s.resetOwnerAccess(ctx, next)
	return username, err
}

func (s *Service) resetOwnerAccess(ctx context.Context, next string) (string, int, error) {
	if err := ValidatePassword(next); err != nil {
		return "", 0, err
	}
	nextHash, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return "", 0, err
	}
	var username string
	var disabledOthers int
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var id int64
		// Always recover the original primary owner even if another owner account disabled it.
		err := tx.QueryRowContext(ctx,
			"SELECT id, username FROM users WHERE role = 'owner' ORDER BY id ASC LIMIT 1",
		).Scan(&id, &username)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoOwner
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE users SET password_hash = ?, totp_enabled = 0, totp_secret = '', recovery_key_hash = '', pin_hash = '', disabled = 0 WHERE id = ?",
			string(nextHash), id,
		); err != nil {
			return err
		}
		if res, err := tx.ExecContext(ctx,
			"UPDATE users SET disabled = 1, pin_hash = '' WHERE role = 'owner' AND id != ?",
			id,
		); err != nil {
			return err
		} else if n, _ := res.RowsAffected(); n > 0 {
			disabledOthers = int(n)
		}
		for _, table := range []string{"api_keys", "passkeys", "sessions", "watch_devices", "watch_pair_codes"} {
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM "+table+" WHERE user_id IN (SELECT id FROM users WHERE role = 'owner')",
			); err != nil {
				return err
			}
		}
		// Browsers enrolled for profile switching must be enrolled again by the recovered owner.
		_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE namespace = 'auth' AND key = 'household_secret'")
		return err
	})
	return username, disabledOthers, err
}

// SignInCredentialCounts reports how many API keys and passkeys a user still has, so a password
// change can tell the owner what else can still reach the account.
func (s *Service) SignInCredentialCounts(ctx context.Context, userID int64) (apiKeys, passkeys int, err error) {
	err = s.db.Main.QueryRowContext(ctx,
		"SELECT (SELECT COUNT(*) FROM api_keys WHERE user_id = ?), (SELECT COUNT(*) FROM passkeys WHERE user_id = ?)",
		userID, userID,
	).Scan(&apiKeys, &passkeys)
	return apiKeys, passkeys, err
}
