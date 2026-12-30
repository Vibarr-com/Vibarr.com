package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// UserSummary aliases HouseholdUser so callers can refer to either summary name.
type UserSummary = HouseholdUser

type HouseholdUser struct {
	ID                 int64  `json:"id"`
	Username           string `json:"username"`
	Email              string `json:"email"`
	Role               string `json:"role"` // owner | member | kid
	WeeklyQuota        int    `json:"weekly_quota"`
	QuotaPeriod        string `json:"quota_period"` // weekly | daily
	MaxStreams         int    `json:"max_streams"`  // 0 = server default, 1..8
	ExpiresAt          string `json:"expires_at"`   // RFC3339 or empty
	GraceDays          int    `json:"grace_days"`
	InGrace            bool   `json:"in_grace"`
	GraceEndsAt        string `json:"grace_ends_at,omitempty"`
	RenewalRequestedAt string `json:"renewal_requested_at,omitempty"`
	RenewalNote        string `json:"renewal_note,omitempty"`
	HasPIN             bool   `json:"has_pin"`
	CurfewJSON         string `json:"curfew_json,omitempty"`
	PrefsJSON          string `json:"prefs_json,omitempty"`
	Expired            bool   `json:"expired"`
	UsedThisWeek       int    `json:"used_this_week"`
	AutoApprove        bool   `json:"auto_approve"`
	MaxRating          string `json:"max_rating"`
	Disabled           bool   `json:"disabled"`
	CanStreamOnDemand  bool   `json:"can_stream_ondemand"`
	CanDownload        bool   `json:"can_download"`
	CanViewPhotos      bool   `json:"can_view_photos"`
	TOTPEnabled        bool   `json:"totp_enabled"`
	AllowlistCount     int    `json:"allowlist_count"`
	ActiveSessions     int    `json:"active_sessions"`
	PairedDevices      int    `json:"paired_devices"`
	LastSeenAt         string `json:"last_seen_at"`
	CreatedAt          string `json:"created_at"`
}

type CreateUserInput struct {
	Username          string `json:"username"`
	Email             string `json:"email"`
	Password          string `json:"password"`
	Role              string `json:"role"` // member | kid | owner
	WeeklyQuota       int    `json:"weekly_quota"`
	QuotaPeriod       string `json:"quota_period"`
	MaxStreams        int    `json:"max_streams"`
	ExpiresAt         string `json:"expires_at"`
	AutoApprove       bool   `json:"auto_approve"`
	CanStreamOnDemand bool   `json:"can_stream_ondemand"`
	CanDownload       bool   `json:"can_download"`
	CanViewPhotos     bool   `json:"can_view_photos"`
	MaxRating         string `json:"max_rating"`
}

type UpdateUserInput struct {
	Email             *string `json:"email"`
	Role              *string `json:"role"`
	WeeklyQuota       *int    `json:"weekly_quota"`
	QuotaPeriod       *string `json:"quota_period"`
	MaxStreams        *int    `json:"max_streams"`
	ExpiresAt         *string `json:"expires_at"`
	GraceDays         *int    `json:"grace_days"`
	CurfewJSON        *string `json:"curfew_json"`
	AutoApprove       *bool   `json:"auto_approve"`
	CanStreamOnDemand *bool   `json:"can_stream_ondemand"`
	CanDownload       *bool   `json:"can_download"`
	CanViewPhotos     *bool   `json:"can_view_photos"`
	MaxRating         *string `json:"max_rating"`
	Disabled          *bool   `json:"disabled"`
}

func validHHMM(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	hh, err1 := strconv.Atoi(s[:2])
	mm, err2 := strconv.Atoi(s[3:])
	return err1 == nil && err2 == nil && hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59
}

// ValidateCurfewJSON checks that raw is a valid JSON object of at most 1024 bytes
// and that any curfew fields carry valid HH:MM times, daily limits, and timezone names.
func ValidateCurfewJSON(raw string) (string, error) {
	if len(raw) > 1024 {
		return "", errors.New("curfew_json must be 1024 bytes or fewer")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", errors.New("curfew_json must be a valid JSON object")
	}
	var spec struct {
		Enabled       bool     `json:"enabled"`
		StartHHMM     string   `json:"start_hhmm"`
		EndHHMM       string   `json:"end_hhmm"`
		DailyLimitMin int      `json:"daily_limit_min"`
		TZ            string   `json:"tz"`
		BlockedGenres []string `json:"blocked_genres"`
	}
	if err := json.Unmarshal([]byte(trimmed), &spec); err != nil {
		return "", errors.New("curfew_json contains invalid field types")
	}
	if st := strings.TrimSpace(spec.StartHHMM); st != "" && !validHHMM(st) {
		return "", errors.New("curfew start_hhmm must be HH:MM (00:00..23:59)")
	}
	if et := strings.TrimSpace(spec.EndHHMM); et != "" && !validHHMM(et) {
		return "", errors.New("curfew end_hhmm must be HH:MM (00:00..23:59)")
	}
	if spec.DailyLimitMin < 0 || spec.DailyLimitMin > 1440 {
		return "", errors.New("curfew daily_limit_min must be between 0 and 1440")
	}
	if tz := strings.TrimSpace(spec.TZ); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return "", errors.New("curfew tz must be a valid IANA timezone")
		}
	}
	if spec.Enabled {
		// Playback only honours a bedtime with both times set and different from each other.
		start, end := strings.TrimSpace(spec.StartHHMM), strings.TrimSpace(spec.EndHHMM)
		if (start == "") != (end == "") {
			return "", errors.New("curfew bedtime needs both a start and an end time")
		}
		if (start == "" || start == end) && spec.DailyLimitMin == 0 && len(spec.BlockedGenres) == 0 {
			return "", errors.New("curfew is on but sets no bedtime and no daily limit")
		}
	}
	return trimmed, nil
}

type AllowlistEntry struct {
	ID        int64  `json:"id"`
	KidUserID int64  `json:"kid_user_id"`
	MediaType string `json:"media_type"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	PosterURL string `json:"poster_url"`
	CreatedAt string `json:"created_at"`
}

func (s *Service) ListUsers(ctx context.Context) ([]HouseholdUser, error) {
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000000000Z")
	sinceWeek := now.AddDate(0, 0, -7).Format("2006-01-02T15:04:05.000000000Z")
	sinceDay := now.Add(-24 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	// Read before the list is opened, which holds the only write connection until it is closed.
	defaultGrace := s.EffectiveGraceDays(ctx, -1)
	rows, err := s.db.Main.QueryContext(ctx,
		`SELECT u.id, u.username, COALESCE(u.email, ''), u.role, u.weekly_quota, u.quota_period, u.max_streams, u.expires_at,
			u.grace_days, u.renewal_requested_at, u.renewal_note, u.pin_hash, u.curfew_json, u.prefs_json,
			u.auto_approve, u.max_rating, u.disabled, u.totp_enabled, u.can_stream_ondemand, u.can_download, u.can_view_photos, u.created_at,
			(SELECT COUNT(*) FROM requests r WHERE (r.user_id = u.id OR (r.user_id = 0 AND r.requested_by = u.username)) AND r.status != 'denied' AND r.created_at >= CASE WHEN u.quota_period = 'daily' THEN ? ELSE ? END),
			(SELECT COUNT(*) FROM kids_allowlist ka WHERE ka.kid_user_id = u.id),
			(SELECT COUNT(*) FROM sessions s WHERE s.user_id = u.id AND s.expires_at > ?),
			(SELECT COUNT(*) FROM watch_devices wd WHERE wd.user_id = u.id AND wd.revoked_at = ''),
			COALESCE((SELECT MAX(s.created_at) FROM sessions s WHERE s.user_id = u.id), ''),
			COALESCE((SELECT MAX(wd.last_seen_at) FROM watch_devices wd WHERE wd.user_id = u.id AND wd.last_seen_at != ''), '')
		 FROM users u ORDER BY u.id ASC`, sinceDay, sinceWeek, nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HouseholdUser{}
	for rows.Next() {
		var h HouseholdUser
		var autoApp, dis, totpEn, canStream, canDownload, canViewPhotos int
		var pinHash, lastSess, lastDev string
		if err := rows.Scan(&h.ID, &h.Username, &h.Email, &h.Role, &h.WeeklyQuota, &h.QuotaPeriod, &h.MaxStreams, &h.ExpiresAt,
			&h.GraceDays, &h.RenewalRequestedAt, &h.RenewalNote, &pinHash, &h.CurfewJSON, &h.PrefsJSON,
			&autoApp, &h.MaxRating, &dis, &totpEn, &canStream, &canDownload, &canViewPhotos, &h.CreatedAt, &h.UsedThisWeek, &h.AllowlistCount, &h.ActiveSessions, &h.PairedDevices, &lastSess, &lastDev); err != nil {
			return nil, err
		}
		effGrace := defaultGrace
		if h.GraceDays >= 0 {
			effGrace = clampGraceDays(h.GraceDays)
		}
		h.QuotaPeriod = NormalizeQuotaPeriod(h.QuotaPeriod)
		h.MaxStreams = ClampMaxStreams(h.MaxStreams)
		h.Expired, h.InGrace, h.GraceEndsAt = EvaluateAccountExpiry(h.Role, h.ExpiresAt, effGrace, now)
		h.HasPIN = strings.TrimSpace(pinHash) != ""
		h.AutoApprove = autoApp != 0 && h.Role != "kid"
		h.Disabled = dis != 0
		h.CanStreamOnDemand = h.Role == "owner" || canStream != 0
		h.CanDownload = h.Role == "owner" || canDownload != 0
		h.CanViewPhotos = h.Role == "owner" || canViewPhotos != 0
		h.TOTPEnabled = totpEn != 0
		h.LastSeenAt = latestTimestamp(lastSess, lastDev)
		out = append(out, h)
	}
	return out, rows.Err()
}

// GetHouseholdUser returns the UserSummary for a single user ID.
func (s *Service) GetHouseholdUser(ctx context.Context, id int64) (HouseholdUser, error) {
	list, err := s.ListUsers(ctx)
	if err != nil {
		return HouseholdUser{}, err
	}
	for _, u := range list {
		if u.ID == id {
			return u, nil
		}
	}
	return HouseholdUser{}, sql.ErrNoRows
}

func latestTimestamp(candidates ...string) string {
	var best time.Time
	var bestRaw string
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		var parsed time.Time
		var ok bool
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				parsed = t.UTC()
				ok = true
				break
			}
		}
		if !ok {
			continue
		}
		if bestRaw == "" || parsed.After(best) {
			best = parsed
			bestRaw = parsed.Format(time.RFC3339)
		}
	}
	return bestRaw
}

// RevokeAllUserSessions deletes all active sessions for userID and returns the number removed.
func (s *Service) RevokeAllUserSessions(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, errors.New("invalid user id")
	}
	var revoked int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id = ?", userID).Scan(&exists); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
		if err != nil {
			return err
		}
		revoked, _ = res.RowsAffected()
		return nil
	})
	return revoked, err
}

// RevokeUserWatchDevices revokes all paired watch devices and pending pair codes for userID.
func (s *Service) RevokeUserWatchDevices(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, errors.New("invalid user id")
	}
	var revoked int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			"UPDATE watch_devices SET revoked_at = ? WHERE user_id = ? AND revoked_at = ''",
			time.Now().UTC().Format(time.RFC3339), userID,
		)
		if err != nil {
			return err
		}
		revoked, _ = res.RowsAffected()
		return deletePairCodesTx(ctx, tx, userID)
	})
	return revoked, err
}

func (s *Service) CreateHouseholdUser(ctx context.Context, in CreateUserInput) (HouseholdUser, error) {
	uname := strings.TrimSpace(in.Username)
	if !inviteUsernameRe.MatchString(uname) {
		return HouseholdUser{}, errors.New("username must be 3-32 characters, starting with a letter or digit (letters, digits, ., _, -)")
	}
	if len(in.Password) < 8 {
		return HouseholdUser{}, ErrWeakPassword
	}
	if len(in.Password) > 72 {
		return HouseholdUser{}, ErrPasswordTooLong
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	switch role {
	case "owner", "member", "kid":
	default:
		role = "member"
	}
	// Fail-closed: kids can NEVER auto-approve
	autoApp := 0
	if in.AutoApprove && role != "kid" {
		autoApp = 1
	}
	// Fail-closed: non-owners only stream on demand when explicitly enabled by the admin.
	canStream := 0
	if role == "owner" || in.CanStreamOnDemand {
		canStream = 1
	}
	// Fail-closed: non-owners only download media when explicitly enabled by the admin.
	canDownload := 0
	if role == "owner" || in.CanDownload {
		canDownload = 1
	}
	// Fail-closed: non-owners only view the photo library when explicitly enabled by the admin.
	canViewPhotos := 0
	if role == "owner" || in.CanViewPhotos {
		canViewPhotos = 1
	}
	quota := in.WeeklyQuota
	if quota < 0 {
		quota = 0
	}
	quotaPeriod := NormalizeQuotaPeriod(in.QuotaPeriod)
	maxStreams := ClampMaxStreams(in.MaxStreams)
	expiresAt, err := NormalizeExpiresAt(role, in.ExpiresAt)
	if err != nil {
		return HouseholdUser{}, err
	}
	rating := strings.TrimSpace(in.MaxRating)
	if rating == "" {
		rating = "PG"
	}
	email, err := ValidateEmail(in.Email)
	if err != nil {
		return HouseholdUser{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		return HouseholdUser{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var dup int
		_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE LOWER(username) = LOWER(?)", uname).Scan(&dup)
		if dup > 0 {
			return errors.New("a user with that username already exists")
		}
		if email != "" {
			var emailDup int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email != '' AND LOWER(email) = LOWER(?)", email).Scan(&emailDup); err != nil {
				return err
			}
			if emailDup > 0 {
				return errors.New("a user with that email already exists")
			}
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO users (username, password_hash, role, weekly_quota, quota_period, max_streams, expires_at, auto_approve, max_rating, disabled, can_stream_ondemand, can_download, can_view_photos, email, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?) RETURNING id",
			uname, string(hash), role, quota, quotaPeriod, maxStreams, expiresAt, autoApp, rating, canStream, canDownload, canViewPhotos, email, now,
		).Scan(&id)
	})
	if err != nil {
		return HouseholdUser{}, err
	}
	hardExp, inGrace, graceEnd := EvaluateAccountExpiry(role, expiresAt, s.EffectiveGraceDays(ctx, -1), time.Now().UTC())
	return HouseholdUser{
		ID: id, Username: uname, Email: email, Role: role, WeeklyQuota: quota,
		QuotaPeriod: quotaPeriod, MaxStreams: maxStreams, ExpiresAt: expiresAt,
		GraceDays:         -1,
		InGrace:           inGrace,
		GraceEndsAt:       graceEnd,
		CurfewJSON:        "{}",
		PrefsJSON:         "{}",
		Expired:           hardExp,
		AutoApprove:       autoApp != 0,
		CanStreamOnDemand: canStream != 0,
		CanDownload:       canDownload != 0,
		CanViewPhotos:     canViewPhotos != 0,
		MaxRating:         rating, CreatedAt: now,
	}, nil
}

func (s *Service) UpdateHouseholdUser(ctx context.Context, id int64, in UpdateUserInput) error {
	if in.GraceDays != nil && (*in.GraceDays < -1 || *in.GraceDays > 90) {
		return errors.New("grace_days must be between -1 and 90")
	}
	var normCurfew string
	if in.CurfewJSON != nil {
		var cerr error
		normCurfew, cerr = ValidateCurfewJSON(*in.CurfewJSON)
		if cerr != nil {
			return cerr
		}
	}
	defaultGrace := s.EffectiveGraceDays(ctx, -1)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curRole, curRating, curEmail, curPeriod, curExpires, curCurfew string
		var curQuota, curMaxStreams, curGraceDays, curAuto, curDis, curCanStream, curCanDownload, curCanViewPhotos int
		if err := tx.QueryRowContext(ctx,
			"SELECT role, weekly_quota, quota_period, max_streams, expires_at, grace_days, curfew_json, auto_approve, max_rating, disabled, can_stream_ondemand, can_download, can_view_photos, COALESCE(email, '') FROM users WHERE id = ?", id,
		).Scan(&curRole, &curQuota, &curPeriod, &curMaxStreams, &curExpires, &curGraceDays, &curCurfew, &curAuto, &curRating, &curDis, &curCanStream, &curCanDownload, &curCanViewPhotos, &curEmail); err != nil {
			return err
		}
		if in.Email != nil {
			em, eerr := ValidateEmail(*in.Email)
			if eerr != nil {
				return eerr
			}
			if em != "" {
				var emailDup int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email != '' AND LOWER(email) = LOWER(?) AND id != ?", em, id).Scan(&emailDup); err != nil {
					return err
				}
				if emailDup > 0 {
					return errors.New("a user with that email already exists")
				}
			}
			curEmail = em
		}
		origRole := curRole
		origDis := curDis
		roleChanged := false
		if in.Role != nil {
			r := strings.ToLower(strings.TrimSpace(*in.Role))
			if r != "owner" && r != "member" && r != "kid" {
				return errors.New("role must be owner, member, or kid")
			}
			if r != curRole {
				roleChanged = true
				curRole = r
			}
		}
		if in.WeeklyQuota != nil && *in.WeeklyQuota >= 0 {
			curQuota = *in.WeeklyQuota
		}
		if in.QuotaPeriod != nil {
			curPeriod = NormalizeQuotaPeriod(*in.QuotaPeriod)
		} else {
			curPeriod = NormalizeQuotaPeriod(curPeriod)
		}
		if in.MaxStreams != nil {
			curMaxStreams = ClampMaxStreams(*in.MaxStreams)
		}
		if curRole == "owner" {
			// Owners never carry an expiration timestamp.
			if in.ExpiresAt != nil && strings.TrimSpace(*in.ExpiresAt) != "" {
				return errors.New("owner accounts cannot have an expiration date")
			}
			curExpires = ""
		} else if in.ExpiresAt != nil {
			normExp, expErr := NormalizeExpiresAt(curRole, *in.ExpiresAt)
			if expErr != nil {
				return expErr
			}
			curExpires = normExp
		}
		if in.AutoApprove != nil {
			if *in.AutoApprove && curRole != "kid" {
				curAuto = 1
			} else {
				curAuto = 0
			}
		}
		if curRole == "kid" {
			curAuto = 0
		}
		if in.CanStreamOnDemand != nil {
			if *in.CanStreamOnDemand || curRole == "owner" {
				curCanStream = 1
			} else {
				curCanStream = 0
			}
		}
		if in.CanDownload != nil {
			if *in.CanDownload || curRole == "owner" {
				curCanDownload = 1
			} else {
				curCanDownload = 0
			}
		}
		if in.CanViewPhotos != nil {
			if *in.CanViewPhotos || curRole == "owner" {
				curCanViewPhotos = 1
			} else {
				curCanViewPhotos = 0
			}
		}
		if curRole == "owner" {
			curCanStream = 1
			curCanDownload = 1
			curCanViewPhotos = 1
		}
		if in.MaxRating != nil && strings.TrimSpace(*in.MaxRating) != "" {
			curRating = strings.TrimSpace(*in.MaxRating)
		}
		disabledNow := false
		if in.Disabled != nil {
			if *in.Disabled {
				curDis = 1
				disabledNow = true
			} else {
				curDis = 0
			}
		}
		if in.GraceDays != nil {
			curGraceDays = *in.GraceDays
		}
		if curRole == "owner" {
			curGraceDays = -1
		}
		if in.CurfewJSON != nil {
			curCurfew = normCurfew
		}
		// Prevent demoting or disabling the last active owner so the install can never lose admin access.
		if origRole == "owner" && origDis == 0 && (curRole != "owner" || curDis != 0) {
			var otherOwners int
			_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'owner' AND disabled = 0 AND id != ?", id).Scan(&otherOwners)
			if otherOwners == 0 {
				return errors.New("cannot demote or disable the last active owner account")
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE users SET role = ?, weekly_quota = ?, quota_period = ?, max_streams = ?, expires_at = ?, grace_days = ?, curfew_json = ?, auto_approve = ?, max_rating = ?, disabled = ?, can_stream_ondemand = ?, can_download = ?, can_view_photos = ?, email = ? WHERE id = ?",
			curRole, curQuota, curPeriod, curMaxStreams, curExpires, curGraceDays, curCurfew, curAuto, curRating, curDis, curCanStream, curCanDownload, curCanViewPhotos, curEmail, id,
		); err != nil {
			return err
		}
		// The extend buttons are gone without an end date, so saving that answers an open renewal request.
		if in.ExpiresAt != nil && curExpires == "" {
			if _, err := tx.ExecContext(ctx, "UPDATE users SET renewal_requested_at = '', renewal_note = '' WHERE id = ?", id); err != nil {
				return err
			}
		}
		effGrace := defaultGrace
		if curGraceDays >= 0 {
			effGrace = clampGraceDays(curGraceDays)
		}
		hardExp, _, _ := EvaluateAccountExpiry(curRole, curExpires, effGrace, time.Now().UTC())
		// Security rule: revoke active sessions on role change, account disable, or hard expiry. Paired devices are
		// revoked on disable, hard expiry, and when the account becomes a kid account. Pending pair codes are also
		// cleared as soon as an account enters expiry so unredeemed codes cannot pair new devices afterward.
		if roleChanged || disabledNow || hardExp {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
				return err
			}
			if disabledNow || hardExp || (roleChanged && curRole == "kid") {
				if _, err := tx.ExecContext(ctx, "UPDATE watch_devices SET revoked_at = ? WHERE user_id = ? AND revoked_at = ''", time.Now().UTC().Format(time.RFC3339), id); err != nil {
					return err
				}
			}
		}
		if disabledNow || hardExp || IsAccountExpired(curRole, curExpires) || (roleChanged && curRole == "kid") {
			if err := deletePairCodesTx(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) DeleteHouseholdUser(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var username, role string
		var disabled int
		if err := tx.QueryRowContext(ctx, "SELECT username, role, disabled FROM users WHERE id = ?", id).Scan(&username, &role, &disabled); err != nil {
			return err
		}
		if role == "owner" && disabled == 0 {
			var otherOwners int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'owner' AND disabled = 0 AND id != ?", id).Scan(&otherOwners); err != nil {
				return err
			}
			if otherOwners == 0 {
				return errors.New("cannot delete the last active owner account")
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM media_blacklist WHERE scope IN ('personal', 'user') AND lower(username) = lower(?)", username); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_history WHERE user_id = ?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
		return err
	})
}

func (s *Service) WeeklyUsage(ctx context.Context, userID int64, username string) int {
	if userID <= 0 {
		return 0
	}
	since := time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02T15:04:05.000000000Z")
	var cnt int
	_ = s.db.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM requests WHERE (user_id = ? OR (user_id = 0 AND requested_by = ?)) AND status != 'denied' AND created_at >= ?",
		userID, username, since,
	).Scan(&cnt)
	return cnt
}

func (s *Service) ListKidsAllowlist(ctx context.Context, kidUserID int64) ([]AllowlistEntry, error) {
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT id, kid_user_id, media_type, tmdb_id, title, year, poster_url, created_at FROM kids_allowlist WHERE kid_user_id = ? ORDER BY id DESC",
		kidUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AllowlistEntry{}
	for rows.Next() {
		var e AllowlistEntry
		if err := rows.Scan(&e.ID, &e.KidUserID, &e.MediaType, &e.TMDBID, &e.Title, &e.Year, &e.PosterURL, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) AddKidsAllowlist(ctx context.Context, kidUserID int64, mediaType string, tmdbID int64, title string, year int, posterURL string, addedBy int64) (AllowlistEntry, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	title = strings.TrimSpace(title)
	if tmdbID <= 0 || title == "" {
		return AllowlistEntry{}, errors.New("tmdb_id and title are required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"INSERT INTO kids_allowlist (kid_user_id, media_type, tmdb_id, title, year, poster_url, added_by, created_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(kid_user_id, media_type, tmdb_id) DO UPDATE SET title = excluded.title",
			kidUserID, mt, tmdbID, title, year, strings.TrimSpace(posterURL), addedBy, now,
		)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	return AllowlistEntry{
		ID: id, KidUserID: kidUserID, MediaType: mt, TMDBID: tmdbID, Title: title, Year: year, PosterURL: posterURL, CreatedAt: now,
	}, err
}

// DeleteKidsAllowlist removes one allowlist entry of the given kid. It returns sql.ErrNoRows when
// that kid has no such entry, so an entry of another profile is never removed by mistake.
func (s *Service) DeleteKidsAllowlist(ctx context.Context, kidUserID, entryID int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM kids_allowlist WHERE id = ? AND kid_user_id = ?", entryID, kidUserID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) AllowedKeysForKid(ctx context.Context, kidUserID int64) map[string]bool {
	list, err := s.ListKidsAllowlist(ctx, kidUserID)
	out := make(map[string]bool, len(list))
	if err != nil {
		return out
	}
	for _, it := range list {
		out[fmt.Sprintf("%s:%d", it.MediaType, it.TMDBID)] = true
	}
	return out
}

// RevokeAllUserAPIKeys deletes every API key belonging to userID and returns how many were removed.
func (s *Service) RevokeAllUserAPIKeys(ctx context.Context, userID int64) (int64, error) {
	var removed int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM api_keys WHERE user_id = ?", userID)
		if err != nil {
			return err
		}
		removed, _ = res.RowsAffected()
		return nil
	})
	return removed, err
}

// SetOnDemandVPNWarnDismissed persists whether userID opted out of the pre-playback torrent VPN warning.
func (s *Service) SetOnDemandVPNWarnDismissed(ctx context.Context, userID int64, dismissed bool) error {
	if userID <= 0 {
		return nil
	}
	v := 0
	if dismissed {
		v = 1
	}
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET ondemand_vpn_warn_dismissed = ? WHERE id = ?", v, userID)
		return err
	})
}
