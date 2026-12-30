package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var (
	ErrInviteInvalid   = errors.New("invite invalid or expired")
	ErrUsernameTaken   = errors.New("username is already taken")
	ErrPasswordTooLong = errors.New("password must be 72 bytes or fewer")
	inviteUsernameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`)
)

// ValidateEmail normalizes and validates an optional email address. Empty string is allowed.
func ValidateEmail(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 254 {
		return "", errors.New("email address is too long (max 254 characters)")
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s || !strings.Contains(addr.Address, "@") {
		return "", errors.New("invalid email address")
	}
	return strings.ToLower(addr.Address), nil
}

type UserInvite struct {
	ID                 int64  `json:"id"`
	CodePrefix         string `json:"code_prefix"`
	Label              string `json:"label"`
	Email              string `json:"email"`
	Role               string `json:"role"`
	WeeklyQuota        int    `json:"weekly_quota"`
	QuotaPeriod        string `json:"quota_period"`
	AutoApprove        bool   `json:"auto_approve"`
	CanStreamOnDemand  bool   `json:"can_stream_ondemand"`
	CanDownload        bool   `json:"can_download"`
	CanViewPhotos      bool   `json:"can_view_photos"`
	MaxStreams         int    `json:"max_streams"`
	AccountExpiresDays int    `json:"account_expires_days"`
	MaxRating          string `json:"max_rating"`
	MaxUses            int    `json:"max_uses"`
	Uses               int    `json:"uses"`
	Revoked            bool   `json:"revoked"`
	Expired            bool   `json:"expired"`
	ExpiresAt          string `json:"expires_at"`
	CreatedAt          string `json:"created_at"`
}

type CreateInviteInput struct {
	Label              string `json:"label"`
	Email              string `json:"email"`
	Role               string `json:"role"` // member | kid (owner is NEVER permitted via invite)
	WeeklyQuota        int    `json:"weekly_quota"`
	QuotaPeriod        string `json:"quota_period"`
	AutoApprove        bool   `json:"auto_approve"`
	CanStreamOnDemand  bool   `json:"can_stream_ondemand"`
	CanDownload        bool   `json:"can_download"`
	CanViewPhotos      bool   `json:"can_view_photos"`
	MaxStreams         int    `json:"max_streams"`
	AccountExpiresDays int    `json:"account_expires_days"`
	MaxRating          string `json:"max_rating"`
	MaxUses            int    `json:"max_uses"`
	ExpiresHours       int    `json:"expires_hours"`
}

type CreateInviteResult struct {
	Invite UserInvite `json:"invite"`
	Code   string     `json:"code"` // Returned ONCE upon creation; DB stores SHA-256 hash only.
}

// InvitePreview contains ONLY safe, non-sensitive public fields shown on the #join/<code> landing card.
type InvitePreview struct {
	Role               string `json:"role"`
	MaxRating          string `json:"max_rating,omitempty"`
	Label              string `json:"label,omitempty"`
	ExpiresAt          string `json:"expires_at"`
	CanStreamOnDemand  bool   `json:"can_stream_ondemand,omitempty"`
	CanDownload        bool   `json:"can_download,omitempty"`
	CanViewPhotos      bool   `json:"can_view_photos,omitempty"`
	MaxStreams         int    `json:"max_streams,omitempty"`
	QuotaPeriod        string `json:"quota_period,omitempty"`
	AccountExpiresDays int    `json:"account_expires_days,omitempty"`
}

type AcceptInviteInput struct {
	Code     string `json:"code"`
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
}

func hashInviteCode(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func generateInviteCode() (string, error) {
	var b [16]byte // 128 bits of CSPRNG entropy
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// CreateInvite creates a single-use or multi-use expiring invite link for an external member or kid-safe account.
// Owner accounts can NEVER be created via invites, and kid invites ALWAYS force auto_approve = false.
func (s *Service) CreateInvite(ctx context.Context, ownerID int64, in CreateInviteInput) (CreateInviteResult, error) {
	role := strings.ToLower(strings.TrimSpace(in.Role))
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "kid" {
		return CreateInviteResult{}, errors.New("invite role must be member or kid")
	}
	if role == "kid" && in.AutoApprove {
		return CreateInviteResult{}, errors.New("kid-safe invites cannot enable auto-approve")
	}
	email, err := ValidateEmail(in.Email)
	if err != nil {
		return CreateInviteResult{}, err
	}
	quota := in.WeeklyQuota
	if quota < 0 || quota > 500 {
		return CreateInviteResult{}, errors.New("weekly_quota must be between 0 and 500")
	}
	quotaPeriod := strings.ToLower(strings.TrimSpace(in.QuotaPeriod))
	if quotaPeriod == "" {
		quotaPeriod = "weekly"
	}
	if quotaPeriod != "weekly" && quotaPeriod != "daily" {
		return CreateInviteResult{}, errors.New("quota_period must be weekly or daily")
	}
	if in.MaxStreams < 0 || in.MaxStreams > 8 {
		return CreateInviteResult{}, errors.New("max_streams must be between 0 and 8")
	}
	if in.AccountExpiresDays < 0 || in.AccountExpiresDays > 3650 {
		return CreateInviteResult{}, errors.New("account_expires_days must be between 0 and 3650")
	}
	maxUses := in.MaxUses
	if maxUses <= 0 {
		maxUses = 1
	}
	if maxUses > 50 {
		return CreateInviteResult{}, errors.New("max_uses must be between 1 and 50")
	}
	expHours := in.ExpiresHours
	if expHours <= 0 {
		expHours = 72
	}
	if expHours > 720 {
		return CreateInviteResult{}, errors.New("expires_hours must be between 1 and 720 (30 days)")
	}
	rating := strings.TrimSpace(in.MaxRating)
	if rating == "" {
		rating = "PG"
	}
	label := strings.TrimSpace(in.Label)
	if r := []rune(label); len(r) > 80 {
		label = string(r[:80])
	}

	code, err := generateInviteCode()
	if err != nil {
		return CreateInviteResult{}, err
	}
	codeHash := hashInviteCode(code)
	prefix := code
	if len(prefix) > 6 {
		prefix = prefix[:6]
	}

	nowTime := time.Now().UTC()
	expTime := nowTime.Add(time.Duration(expHours) * time.Hour)
	nowStr := nowTime.Format(time.RFC3339Nano)
	autoInt := 0
	if in.AutoApprove && role != "kid" {
		autoInt = 1
	}
	canStreamInt := 0
	if in.CanStreamOnDemand {
		canStreamInt = 1
	}
	canDownloadInt := 0
	if in.CanDownload {
		canDownloadInt = 1
	}
	canViewPhotosInt := 0
	if in.CanViewPhotos {
		canViewPhotosInt = 1
	}

	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			`INSERT INTO user_invites
				(code_hash, code_prefix, label, email, role, weekly_quota, quota_period, auto_approve, can_stream_ondemand, can_download, can_view_photos, max_streams, account_expires_days, max_rating, max_uses, uses, revoked, expires_at, created_by, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?) RETURNING id`,
			codeHash, prefix, label, email, role, quota, quotaPeriod, autoInt, canStreamInt, canDownloadInt, canViewPhotosInt, in.MaxStreams, in.AccountExpiresDays, rating, maxUses, expTime.Unix(), ownerID, nowStr,
		).Scan(&id)
	})
	if err != nil {
		return CreateInviteResult{}, err
	}

	return CreateInviteResult{
		Code: code,
		Invite: UserInvite{
			ID:                 id,
			CodePrefix:         prefix,
			Label:              label,
			Email:              email,
			Role:               role,
			WeeklyQuota:        quota,
			QuotaPeriod:        quotaPeriod,
			AutoApprove:        autoInt != 0,
			CanStreamOnDemand:  canStreamInt != 0,
			CanDownload:        canDownloadInt != 0,
			CanViewPhotos:      canViewPhotosInt != 0,
			MaxStreams:         in.MaxStreams,
			AccountExpiresDays: in.AccountExpiresDays,
			MaxRating:          rating,
			MaxUses:            maxUses,
			Uses:               0,
			Revoked:            false,
			Expired:            false,
			ExpiresAt:          expTime.Format(time.RFC3339),
			CreatedAt:          nowStr,
		},
	}, nil
}

func (s *Service) ListInvites(ctx context.Context) ([]UserInvite, error) {
	rows, err := s.db.Main.QueryContext(
		ctx,
		`SELECT id, code_prefix, label, email, role, weekly_quota, quota_period, auto_approve, can_stream_ondemand, can_download, can_view_photos, max_streams, account_expires_days, max_rating, max_uses, uses, revoked, expires_at, created_at
		 FROM user_invites ORDER BY id DESC LIMIT 100`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nowUnix := time.Now().UTC().Unix()
	out := []UserInvite{}
	for rows.Next() {
		var it UserInvite
		var autoInt, canStreamInt, canDownloadInt, canViewPhotosInt, revInt int
		var expUnix int64
		if err := rows.Scan(&it.ID, &it.CodePrefix, &it.Label, &it.Email, &it.Role, &it.WeeklyQuota, &it.QuotaPeriod, &autoInt, &canStreamInt, &canDownloadInt, &canViewPhotosInt, &it.MaxStreams, &it.AccountExpiresDays, &it.MaxRating, &it.MaxUses, &it.Uses, &revInt, &expUnix, &it.CreatedAt); err != nil {
			return nil, err
		}
		it.QuotaPeriod = NormalizeQuotaPeriod(it.QuotaPeriod)
		it.MaxStreams = ClampMaxStreams(it.MaxStreams)
		it.AutoApprove = autoInt != 0 && it.Role != "kid"
		it.CanStreamOnDemand = canStreamInt != 0
		it.CanDownload = canDownloadInt != 0
		it.CanViewPhotos = canViewPhotosInt != 0
		it.Revoked = revInt != 0
		it.Expired = expUnix <= nowUnix
		it.ExpiresAt = time.Unix(expUnix, 0).UTC().Format(time.RFC3339)
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Service) RevokeInvite(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE user_invites SET revoked = 1 WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) RevokeAllInvites(ctx context.Context) (int64, error) {
	var revoked int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE user_invites SET revoked = 1 WHERE revoked = 0")
		if err != nil {
			return err
		}
		revoked, _ = res.RowsAffected()
		return nil
	})
	return revoked, err
}

// LookupInvite validates an invite code without mutating state and returns safe public preview fields.
func (s *Service) LookupInvite(ctx context.Context, rawCode string) (InvitePreview, error) {
	code := strings.TrimSpace(rawCode)
	if len(code) < 12 || len(code) > 128 {
		return InvitePreview{}, ErrInviteInvalid
	}
	h := hashInviteCode(code)
	nowUnix := time.Now().UTC().Unix()
	var role, rating, label, quotaPeriod string
	var canStreamInt, canDownloadInt, canViewPhotosInt, maxStreams, accountExpiresDays int
	var expUnix int64
	err := s.db.Main.QueryRowContext(
		ctx,
		`SELECT role, max_rating, label, expires_at, can_stream_ondemand, can_download, can_view_photos, max_streams, quota_period, account_expires_days FROM user_invites
		 WHERE code_hash = ? AND revoked = 0 AND uses < max_uses AND expires_at > ?`,
		h, nowUnix,
	).Scan(&role, &rating, &label, &expUnix, &canStreamInt, &canDownloadInt, &canViewPhotosInt, &maxStreams, &quotaPeriod, &accountExpiresDays)
	if err != nil {
		return InvitePreview{}, ErrInviteInvalid
	}
	prev := InvitePreview{
		Role:               role,
		Label:              label,
		ExpiresAt:          time.Unix(expUnix, 0).UTC().Format(time.RFC3339),
		CanStreamOnDemand:  canStreamInt != 0,
		CanDownload:        canDownloadInt != 0,
		CanViewPhotos:      canViewPhotosInt != 0,
		MaxStreams:         ClampMaxStreams(maxStreams),
		QuotaPeriod:        NormalizeQuotaPeriod(quotaPeriod),
		AccountExpiresDays: accountExpiresDays,
	}
	if role == "kid" {
		prev.MaxRating = rating
	}
	return prev, nil
}

// AcceptInvite atomically redeems an invite code and creates the external member or kid-safe account.
// Runs bcrypt BEFORE WriteMain to keep the write lock fast; duplicate usernames roll back uses+1 cleanly.
func (s *Service) AcceptInvite(ctx context.Context, in AcceptInviteInput) (HouseholdUser, error) {
	code := strings.TrimSpace(in.Code)
	if len(code) < 12 || len(code) > 128 {
		return HouseholdUser{}, ErrInviteInvalid
	}
	uname := strings.TrimSpace(in.Username)
	if !inviteUsernameRe.MatchString(uname) {
		return HouseholdUser{}, errors.New("username must be 3-32 characters (letters, numbers, dot, underscore, or hyphen)")
	}
	if len(in.Password) < 8 {
		return HouseholdUser{}, ErrWeakPassword
	}
	if len(in.Password) > 72 {
		return HouseholdUser{}, ErrPasswordTooLong
	}
	email, err := ValidateEmail(in.Email)
	if err != nil {
		return HouseholdUser{}, err
	}

	// Pre-hash password outside WriteMain so ~100ms bcrypt never holds SQLite's write lock.
	pwHash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		return HouseholdUser{}, err
	}

	codeHash := hashInviteCode(code)
	nowTime := time.Now().UTC()
	nowUnix := nowTime.Unix()
	nowStr := nowTime.Format(time.RFC3339Nano)

	var created HouseholdUser
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			`UPDATE user_invites SET uses = uses + 1
			 WHERE code_hash = ? AND revoked = 0 AND uses < max_uses AND expires_at > ?`,
			codeHash, nowUnix,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInviteInvalid
		}

		var role, rating, invEmail, invQuotaPeriod string
		var quota, autoInt, maxUses, canStreamInt, canDownloadInt, canViewPhotosInt, invMaxStreams, accountExpiresDays int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT role, weekly_quota, quota_period, auto_approve, max_rating, email, max_uses, can_stream_ondemand, can_download, can_view_photos, max_streams, account_expires_days
			 FROM user_invites WHERE code_hash = ?`,
			codeHash,
		).Scan(&role, &quota, &invQuotaPeriod, &autoInt, &rating, &invEmail, &maxUses, &canStreamInt, &canDownloadInt, &canViewPhotosInt, &invMaxStreams, &accountExpiresDays); err != nil {
			return ErrInviteInvalid
		}
		// Defense-in-depth: never permit owner via invite and never permit auto-approve for kids.
		if role != "member" && role != "kid" {
			return ErrInviteInvalid
		}
		if role == "kid" {
			autoInt = 0
		}
		quotaPeriod := NormalizeQuotaPeriod(invQuotaPeriod)
		maxStreams := ClampMaxStreams(invMaxStreams)
		expiresAt := ""
		if accountExpiresDays > 0 {
			expiresAt = nowTime.AddDate(0, 0, accountExpiresDays).Format(time.RFC3339)
		}
		// Only a single-use invite binds its address to the account; a shared link takes each joiner's own.
		finalEmail := invEmail
		if finalEmail == "" || maxUses > 1 {
			finalEmail = email
		}

		// Case-insensitive username collision check (rolls back uses+1 so invite isn't burned!).
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE lower(username) = lower(?) LIMIT 1", uname).Scan(&exists); err == nil {
			return ErrUsernameTaken
		}

		emailTaken := func(addr string) (bool, error) {
			var n int
			err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email != '' AND LOWER(email) = LOWER(?)", addr).Scan(&n)
			return n > 0, err
		}
		taken, err := emailTaken(finalEmail)
		if err != nil {
			return err
		}
		if taken && maxUses <= 1 && finalEmail == invEmail {
			// Someone else, a parent for example, already uses the invited address: take the joiner's own, or none.
			finalEmail = ""
			if !strings.EqualFold(email, invEmail) {
				finalEmail = email
			}
			if taken, err = emailTaken(finalEmail); err != nil {
				return err
			}
		}
		if taken {
			return errors.New("a user with that email already exists")
		}

		var uid int64
		if err := tx.QueryRowContext(
			ctx,
			`INSERT INTO users (username, password_hash, role, weekly_quota, quota_period, max_streams, expires_at, auto_approve, max_rating, disabled, can_stream_ondemand, can_download, can_view_photos, email, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?) RETURNING id`,
			uname, string(pwHash), role, quota, quotaPeriod, maxStreams, expiresAt, autoInt, rating, canStreamInt, canDownloadInt, canViewPhotosInt, finalEmail, nowStr,
		).Scan(&uid); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				return ErrUsernameTaken
			}
			return err
		}

		created = HouseholdUser{
			ID:                uid,
			Username:          uname,
			Email:             finalEmail,
			Role:              role,
			WeeklyQuota:       quota,
			QuotaPeriod:       quotaPeriod,
			MaxStreams:        maxStreams,
			ExpiresAt:         expiresAt,
			Expired:           IsAccountExpired(role, expiresAt),
			AutoApprove:       autoInt != 0 && role != "kid",
			CanStreamOnDemand: canStreamInt != 0,
			CanDownload:       canDownloadInt != 0,
			CanViewPhotos:     canViewPhotosInt != 0,
			MaxRating:         rating,
			CreatedAt:         nowStr,
		}
		return nil
	})
	if err != nil {
		return HouseholdUser{}, err
	}
	return created, nil
}
