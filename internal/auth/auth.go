package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vibarr/vibarr/internal/db"
)

// dummyBcryptHash is compared when a username does not exist to equalize login timing.
var dummyBcryptHash = []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")

const SessionCookieName = "vibarr_session"

var (
	ErrSetupAlreadyDone = errors.New("initial setup already completed")
	ErrWeakPassword     = errors.New("password must be at least 8 characters")
	ErrInvalidCreds     = errors.New("invalid credentials")
	ErrAccountExpired   = errors.New("account expired")
)

// AccountExpiredError reports that credentials matched an account whose grace window has ended.
type AccountExpiredError struct {
	ExpiresAt   string
	GraceEndsAt string
}

func (e *AccountExpiredError) Error() string { return ErrAccountExpired.Error() }
func (e *AccountExpiredError) Unwrap() error { return ErrAccountExpired }

type User struct {
	ID                       int64    `json:"id"`
	Username                 string   `json:"username"`
	Role                     string   `json:"role"` // owner | member | kid
	WeeklyQuota              int      `json:"weekly_quota"`
	QuotaPeriod              string   `json:"quota_period"` // weekly | daily
	MaxStreams               int      `json:"max_streams"`  // 0 = server default, 1..8 = per-user cap
	ExpiresAt                string   `json:"expires_at"`   // RFC3339 or empty (never expires)
	GraceDays                int      `json:"grace_days"`
	InGrace                  bool     `json:"in_grace"`
	GraceEndsAt              string   `json:"grace_ends_at,omitempty"`
	RenewalRequestedAt       string   `json:"renewal_requested_at,omitempty"`
	RenewalNote              string   `json:"renewal_note,omitempty"`
	HasPIN                   bool     `json:"has_pin"`
	CurfewJSON               string   `json:"curfew_json,omitempty"`
	PrefsJSON                string   `json:"prefs_json,omitempty"`
	AutoApprove              bool     `json:"auto_approve"`
	MaxRating                string   `json:"max_rating"`
	Disabled                 bool     `json:"disabled"`
	CanStreamOnDemand        bool     `json:"can_stream_ondemand"`
	CanDownload              bool     `json:"can_download"`
	CanViewPhotos            bool     `json:"can_view_photos"`
	OnDemandVPNWarnDismissed bool     `json:"ondemand_vpn_warn_dismissed"`
	TOTPEnabled              bool     `json:"totp_enabled"`
	RecoveredWithKey         bool     `json:"recovered_with_key,omitempty"`
	AuthMethod               string   `json:"auth_method"`
	Scopes                   []string `json:"scopes"`
	// APIKeyID identifies the API key behind an api_key request (0 otherwise); used for audit and limits.
	APIKeyID int64 `json:"-"`
}

// NormalizeQuotaPeriod returns "daily" or "weekly" (default).
func NormalizeQuotaPeriod(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "daily") {
		return "daily"
	}
	return "weekly"
}

// ClampMaxStreams constrains a per-user stream cap to 0 (default) or 1..8.
func ClampMaxStreams(n int) int {
	if n <= 0 {
		return 0
	}
	if n > 8 {
		return 8
	}
	return n
}

// NormalizeExpiresAt validates and normalizes a guest account expiration timestamp.
// Owners never expire. Accepts empty string, YYYY-MM-DD (end of day UTC), or RFC3339.
func NormalizeExpiresAt(role, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.EqualFold(strings.TrimSpace(role), "owner") {
		return "", errors.New("owner accounts cannot have an expiration date")
	}
	if len(s) == 10 {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return "", errors.New("expires_at must be a valid YYYY-MM-DD date or RFC3339 timestamp")
		}
		// Treat a date-only expiry as inclusive through 23:59:59 UTC of that date.
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC).Format(time.RFC3339), nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339), nil
		}
	}
	return "", errors.New("expires_at must be a valid YYYY-MM-DD date or RFC3339 timestamp")
}

func parseExpiresAtUTC(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC), true
	}
	return time.Time{}, false
}

func clampGraceDays(n int) int {
	if n < 0 {
		return 0
	}
	if n > 90 {
		return 90
	}
	return n
}

// EvaluateAccountExpiry evaluates whether an account is active, within its grace window, or hard-expired at now.
// Owners and empty expiresAt never expire. Unparseable timestamps fail closed as hard-expired.
func EvaluateAccountExpiry(role, expiresAt string, effectiveGraceDays int, now time.Time) (hardExpired bool, inGrace bool, graceEndsAt string) {
	if strings.EqualFold(strings.TrimSpace(role), "owner") {
		return false, false, ""
	}
	s := strings.TrimSpace(expiresAt)
	if s == "" {
		return false, false, ""
	}
	expUTC, ok := parseExpiresAtUTC(s)
	if !ok {
		return true, false, ""
	}
	nowUTC := now.UTC()
	if nowUTC.Before(expUTC) {
		return false, false, ""
	}
	graceDays := clampGraceDays(effectiveGraceDays)
	graceEnd := expUTC.Add(time.Duration(graceDays) * 24 * time.Hour)
	graceEndRFC3339 := graceEnd.Format(time.RFC3339)
	if graceDays > 0 && nowUTC.Before(graceEnd) {
		return false, true, graceEndRFC3339
	}
	return true, false, graceEndRFC3339
}

// IsAccountExpired reports whether a non-owner account has passed its expires_at timestamp.
// Owners never expire. Unparseable non-empty timestamps fail closed as expired.
func IsAccountExpired(role, expiresAt string) bool {
	hardExpired, _, _ := EvaluateAccountExpiry(role, expiresAt, 0, time.Now().UTC())
	return hardExpired
}

type contextKey struct{}

func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(contextKey{}).(*User)
	return u, ok && u != nil
}

func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, contextKey{}, u)
}

type pendingTOTPEntry struct {
	secret    string
	expiresAt time.Time
}

type usedTOTPEntry struct {
	step   int64
	secret string
}

type Service struct {
	db                       *db.Manager
	sessionTTL               time.Duration
	mu                       sync.RWMutex
	fallbackResolver         func(*http.Request) (*User, error)
	defaultGraceDaysProvider func(context.Context) int
	pendingTOTPMu            sync.Mutex
	pendingTOTP              map[int64]pendingTOTPEntry
	// usedTOTPMu guards usedTOTP: the last accepted RFC 6238 time-step per user ID and secret, so
	// a code can never be replayed inside its window while a freshly generated replacement secret
	// can still be verified right away.
	usedTOTPMu sync.Mutex
	usedTOTP   map[int64]usedTOTPEntry
	// passkeyCeremonies holds the outstanding passkey challenges (bounded, in memory only).
	passkeyCeremonies passkeyCeremonyStore
}

func (s *Service) SetDefaultGraceDaysProvider(fn func(context.Context) int) {
	s.mu.Lock()
	s.defaultGraceDaysProvider = fn
	s.mu.Unlock()
}

// EffectiveGraceDays resolves the grace days for a user: userGraceDays when >= 0,
// otherwise the configured server default_grace_days (defaulting to 3), clamped to 0..90.
func (s *Service) EffectiveGraceDays(ctx context.Context, userGraceDays int) int {
	if userGraceDays >= 0 {
		return clampGraceDays(userGraceDays)
	}
	s.mu.RLock()
	fn := s.defaultGraceDaysProvider
	s.mu.RUnlock()
	if fn != nil {
		return clampGraceDays(fn(ctx))
	}
	if s.db != nil && s.db.Main != nil {
		var raw string
		if err := s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT value_json FROM settings WHERE namespace = 'supporter' AND key = 'config'",
		).Scan(&raw); err == nil && strings.TrimSpace(raw) != "" {
			var stored struct {
				DefaultGraceDays *int `json:"default_grace_days"`
			}
			if json.Unmarshal([]byte(raw), &stored) == nil && stored.DefaultGraceDays != nil {
				return clampGraceDays(*stored.DefaultGraceDays)
			}
		}
	}
	return 3
}

func (s *Service) SetFallbackResolver(fn func(*http.Request) (*User, error)) {
	s.mu.Lock()
	s.fallbackResolver = fn
	s.mu.Unlock()
}

func (s *Service) ResolveFallback(r *http.Request) (*User, error) {
	s.mu.RLock()
	fn := s.fallbackResolver
	s.mu.RUnlock()
	if fn == nil {
		return nil, nil
	}
	return fn(r)
}

// LookupActiveUserByUsername returns an existing, non-disabled user by case-insensitive username.
// It never auto-provisions accounts.
func (s *Service) LookupActiveUserByUsername(ctx context.Context, username string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrInvalidCreds
	}
	var u User
	var pinHash string
	var autoApp, dis, totpEn, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id, username, role, weekly_quota, quota_period, max_streams, expires_at, grace_days, renewal_requested_at, renewal_note, pin_hash, curfew_json, prefs_json, auto_approve, max_rating, disabled, totp_enabled, can_stream_ondemand, can_download, can_view_photos, ondemand_vpn_warn_dismissed "+
			"FROM users WHERE LOWER(username) = LOWER(?) ORDER BY id ASC LIMIT 1",
		username,
	).Scan(&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &autoApp, &u.MaxRating, &dis, &totpEn, &canStream, &canDownload, &canViewPhotos, &vpnDismiss)
	if err != nil || dis != 0 {
		return nil, ErrInvalidCreds
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(u.Role, u.ExpiresAt, s.EffectiveGraceDays(ctx, u.GraceDays), time.Now().UTC())
	if hardExp {
		return nil, ErrInvalidCreds
	}
	u.InGrace = inGrace
	u.GraceEndsAt = graceEnd
	u.HasPIN = strings.TrimSpace(pinHash) != ""
	u.QuotaPeriod = NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = autoApp != 0 && u.Role != "kid"
	u.Disabled = false
	u.CanStreamOnDemand = u.Role == "owner" || canStream != 0
	u.CanDownload = u.Role == "owner" || canDownload != 0
	u.CanViewPhotos = u.Role == "owner" || canViewPhotos != 0
	u.OnDemandVPNWarnDismissed = vpnDismiss != 0
	u.TOTPEnabled = totpEn != 0
	u.Scopes = ScopesForRole(u.Role)
	return &u, nil
}

// LookupLocalBypassUser resolves the primary Owner account for direct LAN bypass.
// It never runs before initial setup completes and is only invoked by the server after
// verifying an unproxied RFC1918/loopback peer connection.
func (s *Service) LookupLocalBypassUser(ctx context.Context) (*User, error) {
	return s.lookupPrimaryOwnerWithMethod(ctx, "local_bypass")
}

// LookupNoAuthOwner resolves the primary Owner account when authentication is explicitly disabled.
func (s *Service) LookupNoAuthOwner(ctx context.Context) (*User, error) {
	return s.lookupPrimaryOwnerWithMethod(ctx, "no_auth")
}

func (s *Service) lookupPrimaryOwnerWithMethod(ctx context.Context, method string) (*User, error) {
	var u User
	var pinHash string
	var autoApp, dis, totpEn, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id, username, role, weekly_quota, quota_period, max_streams, expires_at, grace_days, renewal_requested_at, renewal_note, pin_hash, curfew_json, prefs_json, auto_approve, max_rating, disabled, totp_enabled, can_stream_ondemand, can_download, can_view_photos, ondemand_vpn_warn_dismissed "+
			"FROM users WHERE LOWER(role) = 'owner' AND disabled = 0 ORDER BY id ASC LIMIT 1",
	).Scan(&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &autoApp, &u.MaxRating, &dis, &totpEn, &canStream, &canDownload, &canViewPhotos, &vpnDismiss)
	if err != nil {
		return nil, err
	}
	u.HasPIN = strings.TrimSpace(pinHash) != ""
	u.QuotaPeriod = NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = true
	u.Disabled = false
	u.CanStreamOnDemand = true
	u.CanDownload = true
	u.CanViewPhotos = true
	u.OnDemandVPNWarnDismissed = vpnDismiss != 0
	u.TOTPEnabled = totpEn != 0
	u.AuthMethod = method
	u.Scopes = ScopesForRole(u.Role)
	return &u, nil
}

func NewService(dbm *db.Manager, sessionTTLHours int) *Service {
	if sessionTTLHours <= 0 {
		sessionTTLHours = 168
	}
	return &Service{
		db:         dbm,
		sessionTTL: time.Duration(sessionTTLHours) * time.Hour,
	}
}

func (s *Service) HasAnyUser(ctx context.Context) (bool, error) {
	var one int
	err := s.db.Main.QueryRowContext(ctx, "SELECT 1 FROM users LIMIT 1").Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) CreateOwner(ctx context.Context, username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if len(username) < 3 {
		return nil, errors.New("username must be at least 3 characters")
	}
	if len(password) < 8 {
		return nil, ErrWeakPassword
	}
	if len(password) > 72 {
		return nil, ErrPasswordTooLong
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var created User
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM users LIMIT 1").Scan(&one); err == nil {
			return ErrSetupAlreadyDone
		}
		return tx.QueryRowContext(
			ctx,
			"INSERT INTO users (username, password_hash, role, can_stream_ondemand, can_download, can_view_photos, created_at) VALUES (?, ?, 'owner', 1, 1, 1, ?) RETURNING id, username, role",
			username, string(hash), now,
		).Scan(&created.ID, &created.Username, &created.Role)
	})
	if err != nil {
		return nil, err
	}
	created.GraceDays = -1
	created.CanStreamOnDemand = true
	created.CanDownload = true
	created.CanViewPhotos = true
	created.AuthMethod = "session"
	created.Scopes = ScopesForRole(created.Role)
	return &created, nil
}

func (s *Service) Authenticate(ctx context.Context, username, password string) (*User, error) {
	var u User
	var hash, pinHash string
	var disabled, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.Main.QueryRowContext(
		ctx,
		"SELECT id, username, password_hash, role, disabled, quota_period, max_streams, expires_at, grace_days, renewal_requested_at, renewal_note, pin_hash, curfew_json, prefs_json, can_stream_ondemand, can_download, can_view_photos, ondemand_vpn_warn_dismissed FROM users WHERE LOWER(username) = LOWER(?) ORDER BY id ASC LIMIT 1",
		strings.TrimSpace(username),
	).Scan(&u.ID, &u.Username, &hash, &u.Role, &disabled, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &canStream, &canDownload, &canViewPhotos, &vpnDismiss)
	if err != nil || disabled != 0 {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return nil, ErrInvalidCreds
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, ErrInvalidCreds
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(u.Role, u.ExpiresAt, s.EffectiveGraceDays(ctx, u.GraceDays), time.Now().UTC())
	if hardExp {
		return nil, &AccountExpiredError{ExpiresAt: u.ExpiresAt, GraceEndsAt: graceEnd}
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
	u.AuthMethod = "session"
	u.Scopes = ScopesForRole(u.Role)
	return &u, nil
}

// SessionTTL is how long a new sign-in lasts.
func (s *Service) SessionTTL() time.Duration { return s.sessionTTL }

func (s *Service) CreateSession(ctx context.Context, userID int64) (string, error) {
	return s.CreateSessionVia(ctx, userID, "password")
}

func (s *Service) CreateSessionVia(ctx context.Context, userID int64, via string) (string, error) {
	token, err := randomURLToken(32)
	if err != nil {
		return "", err
	}
	via = strings.ToLower(strings.TrimSpace(via))
	if via != "pin" {
		via = "password"
	}
	now := time.Now().UTC()
	exp := now.Add(s.sessionTTL)

	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			"INSERT INTO sessions (token_hash, user_id, created_at, expires_at, auth_via) VALUES (?, ?, ?, ?, ?)",
			sha256Hex(token), userID, now.Format("2006-01-02T15:04:05.000000000Z"), exp.Format("2006-01-02T15:04:05.000000000Z"), via,
		)
		return err
	})
	return token, err
}

func (s *Service) RevokeSession(ctx context.Context, token string) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", sha256Hex(token))
		return err
	})
}

func (s *Service) VerifySession(ctx context.Context, token string) (*User, error) {
	var u User
	var expiresAt, pinHash, authVia string
	var autoApp, dis, totpEn, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT u.id, u.username, u.role, u.weekly_quota, u.quota_period, u.max_streams, u.expires_at, u.grace_days, u.renewal_requested_at, u.renewal_note, u.pin_hash, u.curfew_json, u.prefs_json, u.auto_approve, u.max_rating, u.disabled, u.totp_enabled, u.can_stream_ondemand, u.can_download, u.can_view_photos, u.ondemand_vpn_warn_dismissed, s.expires_at, COALESCE(s.auth_via, 'password') "+
			"FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?",
		sha256Hex(token),
	).Scan(&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &autoApp, &u.MaxRating, &dis, &totpEn, &canStream, &canDownload, &canViewPhotos, &vpnDismiss, &expiresAt, &authVia)
	if err != nil {
		return nil, err
	}
	if dis != 0 {
		return nil, errors.New("account disabled")
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(u.Role, u.ExpiresAt, s.EffectiveGraceDays(ctx, u.GraceDays), time.Now().UTC())
	if hardExp {
		_ = s.RevokeSession(ctx, token)
		return nil, errors.New("account expired")
	}
	u.InGrace = inGrace
	u.GraceEndsAt = graceEnd
	u.HasPIN = strings.TrimSpace(pinHash) != ""
	u.QuotaPeriod = NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = autoApp != 0 && u.Role != "kid"
	u.Disabled = false
	u.CanStreamOnDemand = u.Role == "owner" || canStream != 0
	u.CanDownload = u.Role == "owner" || canDownload != 0
	u.CanViewPhotos = u.Role == "owner" || canViewPhotos != 0
	u.OnDemandVPNWarnDismissed = vpnDismiss != 0
	u.TOTPEnabled = totpEn != 0
	expTime, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(expiresAt))
	if perr != nil || !expTime.After(time.Now().UTC()) {
		_ = s.RevokeSession(ctx, token)
		return nil, errors.New("session expired")
	}
	if strings.EqualFold(strings.TrimSpace(authVia), "pin") {
		u.AuthMethod = "pin_session"
	} else {
		u.AuthMethod = "session"
	}
	u.Scopes = ScopesForRole(u.Role)
	return &u, nil
}

type APIKeySummary struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	Username   string   `json:"username"`
	CreatedAt  string   `json:"created_at"`
	LastUsedAt string   `json:"last_used_at"`
}

func (s *Service) CreateAPIKey(ctx context.Context, userID int64, name string, scopes []string) (string, string, error) {
	var role string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT role FROM users WHERE id = ?", userID).Scan(&role); err != nil {
		return "", "", err
	}
	if role == "kid" {
		return "", "", errors.New("kid accounts cannot own API keys")
	}
	cleanScopes := SanitizeKeyScopes(role, scopes)

	prefixBytes := make([]byte, 4)
	if _, err := rand.Read(prefixBytes); err != nil {
		return "", "", err
	}
	prefix := hex.EncodeToString(prefixBytes)
	secretPart, err := randomURLToken(24)
	if err != nil {
		return "", "", err
	}
	fullKey := "vbr_" + prefix + "_" + secretPart
	name = strings.TrimSpace(name)
	if name == "" {
		name = "API Key"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			"INSERT INTO api_keys (user_id, name, prefix, key_hash, scopes, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			userID, name, prefix, sha256Hex(fullKey), strings.Join(cleanScopes, ","), now,
		)
		return err
	})
	return prefix, fullKey, err
}

func (s *Service) ListAPIKeys(ctx context.Context) ([]APIKeySummary, error) {
	rows, err := s.db.Main.QueryContext(
		ctx,
		"SELECT k.id, k.name, k.prefix, k.scopes, u.username, k.created_at, COALESCE(k.last_used_at, '') "+
			"FROM api_keys k JOIN users u ON u.id = k.user_id ORDER BY k.id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKeySummary{}
	for rows.Next() {
		var item APIKeySummary
		var scopesCSV string
		if err := rows.Scan(&item.ID, &item.Name, &item.Prefix, &scopesCSV, &item.Username, &item.CreatedAt, &item.LastUsedAt); err != nil {
			return nil, err
		}
		for _, sc := range strings.Split(scopesCSV, ",") {
			if t := strings.TrimSpace(sc); t != "" {
				item.Scopes = append(item.Scopes, t)
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Service) RevokeAPIKey(ctx context.Context, prefix string) error {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return sql.ErrNoRows
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE prefix = ?", prefix)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) VerifyAPIKey(ctx context.Context, rawKey string) (*User, error) {
	if !strings.HasPrefix(rawKey, "vbr_") {
		return nil, ErrInvalidCreds
	}
	var u User
	var scopesCSV, lastUsed, pinHash string
	var autoApp, dis, canStream, canDownload, canViewPhotos, vpnDismiss int
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT u.id, u.username, u.role, u.weekly_quota, u.quota_period, u.max_streams, u.expires_at, u.grace_days, u.renewal_requested_at, u.renewal_note, u.pin_hash, u.curfew_json, u.prefs_json, u.auto_approve, u.max_rating, u.disabled, u.can_stream_ondemand, u.can_download, u.can_view_photos, u.ondemand_vpn_warn_dismissed, k.scopes, k.id, COALESCE(k.last_used_at, '') "+
			"FROM api_keys k JOIN users u ON u.id = k.user_id WHERE k.key_hash = ?",
		sha256Hex(rawKey),
	).Scan(&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &u.RenewalRequestedAt, &u.RenewalNote, &pinHash, &u.CurfewJSON, &u.PrefsJSON, &autoApp, &u.MaxRating, &dis, &canStream, &canDownload, &canViewPhotos, &vpnDismiss, &scopesCSV, &u.APIKeyID, &lastUsed)
	if err != nil || dis != 0 || u.Role == "kid" {
		return nil, ErrInvalidCreds
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(u.Role, u.ExpiresAt, s.EffectiveGraceDays(ctx, u.GraceDays), time.Now().UTC())
	if hardExp {
		return nil, ErrInvalidCreds
	}
	s.noteAPIKeyUse(ctx, u.APIKeyID, lastUsed)
	u.InGrace = inGrace
	u.GraceEndsAt = graceEnd
	u.HasPIN = strings.TrimSpace(pinHash) != ""
	u.QuotaPeriod = NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = ClampMaxStreams(u.MaxStreams)
	u.AutoApprove = autoApp != 0
	u.CanStreamOnDemand = u.Role == "owner" || canStream != 0
	u.CanDownload = u.Role == "owner" || canDownload != 0
	u.CanViewPhotos = u.Role == "owner" || canViewPhotos != 0
	u.OnDemandVPNWarnDismissed = vpnDismiss != 0
	u.AuthMethod = "api_key"
	var rawScopes []string
	for _, sc := range strings.Split(scopesCSV, ",") {
		if t := strings.TrimSpace(sc); t != "" {
			rawScopes = append(rawScopes, t)
		}
	}
	u.Scopes = SanitizeKeyScopes(u.Role, rawScopes)
	return &u, nil
}

// noteAPIKeyUse stamps last_used_at at most once a minute per key, so busy clients add no write load.
// While another write holds the database the stamp is skipped, so a key check never waits for it.
func (s *Service) noteAPIKeyUse(ctx context.Context, keyID int64, lastUsed string) {
	now := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339Nano, lastUsed); err == nil && now.Sub(t) < time.Minute {
		return
	}
	_, _ = s.db.TryWriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE api_keys SET last_used_at = ? WHERE id = ?", now.Format(time.RFC3339Nano), keyID)
		return err
	})
}

// RequireOwner wraps an already-authenticated handler and fails closed unless user.Role == "owner"
// (and when authenticated via API key, also requires the admin scope).
func (s *Service) RequireOwner(next http.HandlerFunc) http.HandlerFunc {
	return s.Require(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFromContext(r.Context())
		if !ok || u.Role != "owner" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"Owner permission required"}`))
			return
		}
		if u.AuthMethod == "api_key" && !u.Can(ScopeAdmin) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"API key scope insufficient"}`))
			return
		}
		next(w, r)
	})
}

func extractAPIKey(r *http.Request) string {
	if apiKey := strings.TrimSpace(r.Header.Get("X-Api-Key")); apiKey != "" {
		return apiKey
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		tok := strings.TrimSpace(authHdr[7:])
		if strings.HasPrefix(tok, "vbr_") {
			return tok
		}
	}
	return ""
}

// Require wraps a handler with default-deny session or X-Api-Key / Bearer vbr_ authentication
// and enforces API key read/write scopes on REST endpoints.
func (s *Service) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if apiKey := extractAPIKey(r); apiKey != "" {
			u, err := s.VerifyAPIKey(r.Context(), apiKey)
			if err == nil {
				// Enforce REST write scope for non-read HTTP methods (MCP handles per-tool scopes internally).
				isMutating := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
				if isMutating && r.URL.Path != "/api/v1/mcp" && !u.Can(ScopeWrite) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"detail":"API key scope insufficient"}`))
					return
				}
				next(w, r.WithContext(WithUser(r.Context(), u)))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"Invalid API key"}`))
			return
		}

		if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
			u, err := s.VerifySession(r.Context(), cookie.Value)
			if err == nil {
				next(w, r.WithContext(WithUser(r.Context(), u)))
				return
			}
		}

		if u, err := s.ResolveFallback(r); err == nil && u != nil {
			isMutating := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
			// A household account gets the same role rules from the handlers as its cookie session;
			// only an identity with no account behind it is held to read-only here.
			if isMutating && u.ID <= 0 && !u.Can(ScopeWrite) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"detail":"Sign in with a full account to make changes"}`))
				return
			}
			next(w, r.WithContext(WithUser(r.Context(), u)))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Authentication required"}`))
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomURLToken(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
