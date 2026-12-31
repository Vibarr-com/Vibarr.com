package connect

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

const (
	DeviceTokenPrefix       = "vbr_dev_"
	QRPairCodePrefix        = "vbrp_"
	QuickPollPrefix         = "vbrq_"
	QRPayloadPrefix         = "vbrd1."
	aadIssuedToken          = "watch_pair_codes.issued_token"
	pairCodeTTL             = 10 * time.Minute
	maxDevicesPerUser       = 25
	maxPendingQuickConnects = 500
)

var (
	ErrInvalidCode        = errors.New("pairing code is invalid or expired")
	ErrCodeExpired        = fmt.Errorf("pairing code has expired: %w", ErrInvalidCode)
	ErrCodeAlreadyClaimed = errors.New("pairing code has already been used")
	ErrDeviceUnauthorized = errors.New("device token is invalid or revoked")
	ErrDeviceNotFound     = errors.New("connected device not found")
	ErrForbidden          = errors.New("not allowed to manage this device")
	ErrDeviceLimit        = fmt.Errorf("maximum of %d connected devices reached; sign out an older device first", maxDevicesPerUser)
	ErrTooManyPending     = errors.New("too many pending TV pairing codes; try again in a few minutes")
	ErrInvalidServerURL   = errors.New("server URL must be an http or https address without credentials, query or fragment")
)

// ValidateServerURL checks the address placed in a pairing QR code and returns it without a trailing slash.
func ValidateServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 512 || strings.ContainsAny(raw, "#?\\") {
		return "", ErrInvalidServerURL
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			return "", ErrInvalidServerURL
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil {
		return "", ErrInvalidServerURL
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", ErrInvalidServerURL
	}
	if u.Hostname() == "" {
		return "", ErrInvalidServerURL
	}
	if p := u.Port(); p != "" {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return "", ErrInvalidServerURL
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

const quickAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

type Device struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	Username    string `json:"username,omitempty"`
	Role        string `json:"role,omitempty"`
	DeviceName  string `json:"device_name"`
	Platform    string `json:"platform"`
	AppVersion  string `json:"app_version"`
	TokenPrefix string `json:"token_prefix"`
	LastIP      string `json:"last_ip,omitempty"`
	LastSeenAt  string `json:"last_seen_at,omitempty"`
	CreatedAt   string `json:"created_at"`
}

type QRPayload struct {
	V          int    `json:"v"`
	ServerID   string `json:"sid"`
	ServerName string `json:"name"`
	URL        string `json:"url"`
	Code       string `json:"code"`
	ExpiresAt  string `json:"exp"`
}

type CreatedQRPair struct {
	Payload    string `json:"payload"`
	Code       string `json:"code"`
	ServerName string `json:"server_name"`
	ServerURL  string `json:"server_url"`
	ExpiresAt  string `json:"expires_at"`
}

// QuickPollIntervalSeconds is the polling pace a TV should keep while waiting for approval.
const QuickPollIntervalSeconds = 3

type QuickConnectStart struct {
	DisplayCode     string `json:"display_code"`
	PollSecret      string `json:"poll_secret"`
	ExpiresAt       string `json:"expires_at"`
	IntervalSeconds int    `json:"interval"`
}

type AuthenticatedDevice struct {
	Device Device
	User   *auth.User
}

type RedeemResult struct {
	DeviceToken string `json:"device_token"`
	Device      Device `json:"device"`
}

type QuickPollResult struct {
	Status      string  `json:"status"` // pending | approved
	DeviceToken string  `json:"device_token,omitempty"`
	Device      *Device `json:"device,omitempty"`
}

type Service struct {
	db           *db.Manager
	graceMu      sync.RWMutex
	graceFn      func(context.Context, int) int
	seenMu       sync.Mutex
	seenDraining bool
	seenWG       sync.WaitGroup
	lastSeenUp   map[int64]time.Time
}

// SetGraceResolver sets the resolver used to compute effective account-expiry grace days.
func (s *Service) SetGraceResolver(fn func(context.Context, int) int) {
	if s == nil {
		return
	}
	s.graceMu.Lock()
	s.graceFn = fn
	s.graceMu.Unlock()
}

// CloseAsync stops admitting new throttled device last_seen_at writes without blocking.
func (s *Service) CloseAsync() {
	if s == nil {
		return
	}
	s.seenMu.Lock()
	s.seenDraining = true
	s.seenMu.Unlock()
}

// ResumeAsync re-opens throttled device last_seen_at writes after maintenance.
func (s *Service) ResumeAsync() {
	if s == nil {
		return
	}
	s.seenMu.Lock()
	s.seenDraining = false
	s.seenMu.Unlock()
}

// DrainAsync closes admission and waits for any in-flight throttled device last_seen_at writes to finish.
func (s *Service) DrainAsync() {
	if s == nil {
		return
	}
	s.CloseAsync()
	s.seenWG.Wait()
}

// DrainAsyncWithTimeout closes admission and waits up to d for in-flight last_seen_at writes.
func (s *Service) DrainAsyncWithTimeout(d time.Duration) bool {
	if s == nil {
		return true
	}
	s.CloseAsync()
	done := make(chan struct{})
	go func() {
		s.seenWG.Wait()
		close(done)
	}()
	if d <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func NewService(dbm *db.Manager) *Service {
	return &Service{
		db:         dbm,
		lastSeenUp: make(map[int64]time.Time),
	}
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

func hashStr(s string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(sum[:])
}

func randomToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomQuickDisplayCode() (string, error) {
	max := big.NewInt(int64(len(quickAlphabet)))
	var b strings.Builder
	for i := 0; i < 6; i++ {
		if i == 3 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(quickAlphabet[n.Int64()])
	}
	return b.String(), nil
}

func normalizeDisplayCode(raw string) string {
	cleaned := strings.ToUpper(strings.TrimSpace(raw))
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	if len(cleaned) != 6 {
		return ""
	}
	return cleaned[:3] + "-" + cleaned[3:]
}

func sanitizeText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if maxLen > 0 && len(s) > maxLen {
		var b strings.Builder
		b.Grow(maxLen)
		for _, r := range s {
			if b.Len()+len(string(r)) > maxLen {
				break
			}
			b.WriteRune(r)
		}
		s = b.String()
	}
	return s
}

// pruneExpiredPairCodesTx removes expired pairing codes and revokes any unclaimed device row
// created by an approved quick-connect code that expired before the TV polled it.
func (s *Service) pruneExpiredPairCodesTx(ctx context.Context, tx *sql.Tx, now string) {
	rows, err := tx.QueryContext(ctx, `
		SELECT issued_token
		FROM watch_pair_codes
		WHERE mode = 'quick_connect' AND status = 'approved' AND issued_token != '' AND expires_at <= ?`,
		now,
	)
	if err == nil {
		var sealedTokens []string
		for rows.Next() {
			var tok string
			if rows.Scan(&tok) == nil && strings.TrimSpace(tok) != "" {
				sealedTokens = append(sealedTokens, tok)
			}
		}
		_ = rows.Close()
		for _, sealed := range sealedTokens {
			if plain, derr := s.db.DecryptSecret(aadIssuedToken, sealed); derr == nil && strings.HasPrefix(plain, DeviceTokenPrefix) {
				_, _ = tx.ExecContext(ctx,
					"UPDATE watch_devices SET revoked_at = ? WHERE token_hash = ? AND revoked_at = ''",
					now, hashStr(plain),
				)
			}
		}
	}
	_, _ = tx.ExecContext(ctx, "DELETE FROM watch_pair_codes WHERE expires_at <= ?", now)
}

func normalizePlatform(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "ios", "iphone":
		return "ios"
	case "ipados", "ipad":
		return "ipados"
	case "tvos", "appletv", "apple_tv":
		return "tvos"
	case "macos", "mac":
		return "macos"
	case "visionos":
		return "visionos"
	case "apple":
		return "apple"
	default:
		return "other"
	}
}

// CreateQRPairPass creates a 10-minute single-use QR pairing payload for scanning with an iPhone/iPad/Mac app.
func (s *Service) CreateQRPairPass(ctx context.Context, userID int64, serverID, serverName, serverURL string) (CreatedQRPair, error) {
	if userID <= 0 {
		return CreatedQRPair{}, errors.New("valid user required")
	}
	cleanURL, err := ValidateServerURL(serverURL)
	if err != nil {
		return CreatedQRPair{}, err
	}
	rawCode, err := randomToken(QRPairCodePrefix)
	if err != nil {
		return CreatedQRPair{}, err
	}
	now := time.Now().UTC()
	exp := now.Add(pairCodeTTL).Format(time.RFC3339)
	createdAt := now.Format(time.RFC3339)

	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Prune expired pairing codes (and any unclaimed expired quick-connect devices) lazily.
		s.pruneExpiredPairCodesTx(ctx, tx, createdAt)
		_, err := tx.ExecContext(ctx, `
			INSERT INTO watch_pair_codes (mode, code_hash, display_code, user_id, status, expires_at, created_at)
			VALUES ('qr', ?, '', ?, 'pending', ?, ?)`,
			hashStr(rawCode), userID, exp, createdAt,
		)
		return err
	}); err != nil {
		return CreatedQRPair{}, err
	}

	payloadObj := QRPayload{
		V:          1,
		ServerID:   serverID,
		ServerName: sanitizeText(serverName, 64),
		URL:        cleanURL,
		Code:       rawCode,
		ExpiresAt:  exp,
	}
	rawJSON, err := json.Marshal(payloadObj)
	if err != nil {
		return CreatedQRPair{}, err
	}
	return CreatedQRPair{
		Payload:    QRPayloadPrefix + base64.RawURLEncoding.EncodeToString(rawJSON),
		Code:       rawCode,
		ServerName: payloadObj.ServerName,
		ServerURL:  payloadObj.URL,
		ExpiresAt:  exp,
	}, nil
}

// RedeemQRPairPass exchanges a scanned QR pairing code for a scoped watch-only Device Token.
func (s *Service) RedeemQRPairPass(ctx context.Context, rawCode, deviceName, platform, appVersion, clientIP string) (RedeemResult, error) {
	code := strings.TrimSpace(rawCode)
	// Also accept full vbrd1.<base64url> payload directly if pasted by a companion app.
	if strings.HasPrefix(code, QRPayloadPrefix) {
		if len(code) > 4096 {
			return RedeemResult{}, ErrInvalidCode
		}
		dec, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code, QRPayloadPrefix))
		if err != nil {
			return RedeemResult{}, ErrInvalidCode
		}
		var p QRPayload
		if json.Unmarshal(dec, &p) != nil || p.Code == "" {
			return RedeemResult{}, ErrInvalidCode
		}
		code = p.Code
	}
	if !strings.HasPrefix(code, QRPairCodePrefix) || len(code) > 128 {
		return RedeemResult{}, ErrInvalidCode
	}
	devName := sanitizeText(deviceName, 64)
	if devName == "" {
		devName = "Apple Device"
	}
	plat := normalizePlatform(platform)
	ver := sanitizeText(appVersion, 32)
	ip := sanitizeText(clientIP, 64)

	devToken, err := randomToken(DeviceTokenPrefix)
	if err != nil {
		return RedeemResult{}, err
	}
	tokHash := hashStr(devToken)
	tokPrefix := devToken[:14]
	now := nowRFC3339()

	var dev Device
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var pairID, userID int64
		var status, expiresAt string
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, status, expires_at
			FROM watch_pair_codes
			WHERE mode = 'qr' AND code_hash = ?`,
			hashStr(code),
		).Scan(&pairID, &userID, &status, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return ErrCodeAlreadyClaimed
		}
		if expiresAt <= now {
			return ErrCodeExpired
		}
		if err := checkDeviceCap(ctx, tx, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO watch_devices (user_id, device_name, platform, app_version, token_prefix, token_hash, last_ip, last_seen_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, devName, plat, ver, tokPrefix, tokHash, ip, now, now,
		)
		if err != nil {
			return err
		}
		devID, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, "UPDATE watch_pair_codes SET status = 'claimed', device_name = ?, platform = ? WHERE id = ?", devName, plat, pairID); err != nil {
			return err
		}
		dev = Device{
			ID:          devID,
			UserID:      userID,
			DeviceName:  devName,
			Platform:    plat,
			AppVersion:  ver,
			TokenPrefix: tokPrefix,
			LastIP:      ip,
			LastSeenAt:  now,
			CreatedAt:   now,
		}
		return nil
	}); err != nil {
		return RedeemResult{}, err
	}
	return RedeemResult{DeviceToken: devToken, Device: dev}, nil
}

// StartQuickConnect creates a 6-character code (e.g. K7M-4P2) for Apple TV / tvOS passwordless sign-in.
func (s *Service) StartQuickConnect(ctx context.Context, deviceName, platform string) (QuickConnectStart, error) {
	devName := sanitizeText(deviceName, 64)
	if devName == "" {
		devName = "Apple TV"
	}
	plat := normalizePlatform(platform)
	pollSecret, err := randomToken(QuickPollPrefix)
	if err != nil {
		return QuickConnectStart{}, err
	}
	now := time.Now().UTC()
	exp := now.Add(pairCodeTTL).Format(time.RFC3339)
	createdAt := now.Format(time.RFC3339)

	var displayCode string
	for attempt := 0; attempt < 5; attempt++ {
		c, err := randomQuickDisplayCode()
		if err != nil {
			return QuickConnectStart{}, err
		}
		displayCode = c
		err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			s.pruneExpiredPairCodesTx(ctx, tx, createdAt)
			var pendingCount int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_pair_codes WHERE mode = 'quick_connect' AND status = 'pending'").Scan(&pendingCount); err != nil {
				return err
			}
			if pendingCount >= maxPendingQuickConnects {
				return ErrTooManyPending
			}
			var dup int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_pair_codes WHERE mode = 'quick_connect' AND display_code = ? AND status = 'pending'", displayCode).Scan(&dup); err != nil {
				return err
			}
			if dup > 0 {
				return errors.New("collision")
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO watch_pair_codes (mode, code_hash, display_code, user_id, device_name, platform, status, expires_at, created_at)
				VALUES ('quick_connect', ?, ?, 0, ?, ?, 'pending', ?, ?)`,
				hashStr(pollSecret), displayCode, devName, plat, exp, createdAt,
			)
			return err
		})
		if err == nil {
			return QuickConnectStart{
				DisplayCode:     displayCode,
				PollSecret:      pollSecret,
				ExpiresAt:       exp,
				IntervalSeconds: QuickPollIntervalSeconds,
			}, nil
		}
		if errors.Is(err, ErrTooManyPending) {
			return QuickConnectStart{}, err
		}
	}
	return QuickConnectStart{}, errors.New("could not allocate quick connect code")
}

// ApproveQuickConnect lets a signed-in user approve an Apple TV's 6-character code from their browser or phone.
func (s *Service) ApproveQuickConnect(ctx context.Context, userID int64, rawDisplayCode string) (Device, error) {
	code := normalizeDisplayCode(rawDisplayCode)
	if code == "" {
		return Device{}, ErrInvalidCode
	}
	devToken, err := randomToken(DeviceTokenPrefix)
	if err != nil {
		return Device{}, err
	}
	tokHash := hashStr(devToken)
	tokPrefix := devToken[:14]
	sealedTok := s.db.EncryptSecret(aadIssuedToken, devToken)
	now := nowRFC3339()

	var dev Device
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var pairID int64
		var devName, plat, status, expiresAt string
		err := tx.QueryRowContext(ctx, `
			SELECT id, device_name, platform, status, expires_at
			FROM watch_pair_codes
			WHERE mode = 'quick_connect' AND display_code = ?
			ORDER BY id DESC LIMIT 1`,
			code,
		).Scan(&pairID, &devName, &plat, &status, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return ErrCodeAlreadyClaimed
		}
		if expiresAt <= now {
			return ErrCodeExpired
		}
		if err := checkDeviceCap(ctx, tx, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO watch_devices (user_id, device_name, platform, app_version, token_prefix, token_hash, created_at)
			VALUES (?, ?, ?, '', ?, ?, ?)`,
			userID, devName, plat, tokPrefix, tokHash, now,
		)
		if err != nil {
			return err
		}
		devID, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			"UPDATE watch_pair_codes SET status = 'approved', user_id = ?, issued_token = ? WHERE id = ?",
			userID, sealedTok, pairID,
		); err != nil {
			return err
		}
		dev = Device{
			ID:          devID,
			UserID:      userID,
			DeviceName:  devName,
			Platform:    plat,
			TokenPrefix: tokPrefix,
			CreatedAt:   now,
		}
		return nil
	}); err != nil {
		return Device{}, err
	}
	return dev, nil
}

// PollQuickConnect lets the Apple TV claim its approved Device Token exactly once, immediately wiping issued_token.
// Uses the read-only pool while pending/invalid so polling never contends on the SQLite writer lock.
func (s *Service) PollQuickConnect(ctx context.Context, pollSecret, clientIP string) (QuickPollResult, error) {
	secret := strings.TrimSpace(pollSecret)
	if !strings.HasPrefix(secret, QuickPollPrefix) || len(secret) > 128 {
		return QuickPollResult{}, ErrInvalidCode
	}
	now := nowRFC3339()
	secretHash := hashStr(secret)

	var preStatus, preExpires string
	err := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT status, expires_at
		FROM watch_pair_codes
		WHERE mode = 'quick_connect' AND code_hash = ?`,
		secretHash,
	).Scan(&preStatus, &preExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return QuickPollResult{}, ErrInvalidCode
	}
	if err != nil {
		return QuickPollResult{}, err
	}
	if preExpires <= now {
		if preStatus == "approved" {
			_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
				s.pruneExpiredPairCodesTx(ctx, tx, now)
				return nil
			})
		}
		return QuickPollResult{}, ErrCodeExpired
	}
	if preStatus == "pending" {
		return QuickPollResult{Status: "pending"}, nil
	}
	if preStatus != "approved" {
		return QuickPollResult{}, ErrCodeAlreadyClaimed
	}

	var result QuickPollResult
	var expiredAfterCheck bool
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var pairID, userID int64
		var devName, plat, status, sealedTok, expiresAt string
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, device_name, platform, status, issued_token, expires_at
			FROM watch_pair_codes
			WHERE mode = 'quick_connect' AND code_hash = ?`,
			secretHash,
		).Scan(&pairID, &userID, &devName, &plat, &status, &sealedTok, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		if expiresAt <= now {
			if status == "approved" && strings.TrimSpace(sealedTok) != "" {
				if plain, derr := s.db.DecryptSecret(aadIssuedToken, sealedTok); derr == nil && strings.HasPrefix(plain, DeviceTokenPrefix) {
					_, _ = tx.ExecContext(ctx,
						"UPDATE watch_devices SET revoked_at = ? WHERE token_hash = ? AND revoked_at = ''",
						now, hashStr(plain),
					)
				}
				_, _ = tx.ExecContext(ctx, "DELETE FROM watch_pair_codes WHERE id = ?", pairID)
			}
			expiredAfterCheck = true
			return nil
		}
		switch status {
		case "pending":
			result = QuickPollResult{Status: "pending"}
			return nil
		case "approved":
			plainTok, derr := s.db.DecryptSecret(aadIssuedToken, sealedTok)
			if derr != nil || !strings.HasPrefix(plainTok, DeviceTokenPrefix) {
				return errors.New("could not read approved device token")
			}
			// Wipe issued_token immediately so it can never be claimed twice.
			if _, err := tx.ExecContext(ctx,
				"UPDATE watch_pair_codes SET status = 'claimed', issued_token = '' WHERE id = ?",
				pairID,
			); err != nil {
				return err
			}
			ip := sanitizeText(clientIP, 64)
			_, _ = tx.ExecContext(ctx,
				"UPDATE watch_devices SET last_ip = ?, last_seen_at = ? WHERE token_hash = ?",
				ip, now, hashStr(plainTok),
			)
			dev := &Device{
				UserID:     userID,
				DeviceName: devName,
				Platform:   plat,
				LastIP:     ip,
				LastSeenAt: now,
			}
			_ = tx.QueryRowContext(ctx,
				"SELECT id, token_prefix, created_at FROM watch_devices WHERE token_hash = ?",
				hashStr(plainTok),
			).Scan(&dev.ID, &dev.TokenPrefix, &dev.CreatedAt)
			result = QuickPollResult{
				Status:      "approved",
				DeviceToken: plainTok,
				Device:      dev,
			}
			return nil
		default:
			return ErrCodeAlreadyClaimed
		}
	}); err != nil {
		return QuickPollResult{}, err
	}
	if expiredAfterCheck {
		return QuickPollResult{}, ErrCodeExpired
	}
	return result, nil
}

// AuthenticateDevice validates a watch-only Device Token (`vbr_dev_...`) in constant time.
func (s *Service) AuthenticateDevice(ctx context.Context, rawToken, clientIP string, appVersion ...string) (*AuthenticatedDevice, error) {
	tok := strings.TrimSpace(rawToken)
	if !strings.HasPrefix(tok, DeviceTokenPrefix) || len(tok) > 128 {
		return nil, ErrDeviceUnauthorized
	}
	wantHash := hashStr(tok)
	authed, storedHash, err := s.loadActiveDevice(ctx, "d.token_hash = ?", wantHash)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(wantHash)) != 1 {
		return nil, ErrDeviceUnauthorized
	}
	var rawVer string
	if len(appVersion) > 0 {
		rawVer = appVersion[0]
	}
	ver := sanitizeText(rawVer, 32)
	s.touchLastSeen(authed.Device.ID, clientIP, ver, authed.Device.AppVersion)
	if ver != "" {
		authed.Device.AppVersion = ver
	}
	return authed, nil
}

// LookupDevice re-checks that deviceID is an active device of an enabled userID account. It backs
// signed playback links, which carry no device token of their own.
func (s *Service) LookupDevice(ctx context.Context, deviceID, userID int64) (*AuthenticatedDevice, error) {
	if deviceID <= 0 || userID <= 0 {
		return nil, ErrDeviceUnauthorized
	}
	authed, _, err := s.loadActiveDevice(ctx, "d.id = ?", deviceID)
	if err != nil {
		return nil, err
	}
	if authed.User.ID != userID {
		return nil, ErrDeviceUnauthorized
	}
	return authed, nil
}

func (s *Service) loadActiveDevice(ctx context.Context, cond string, arg any) (*AuthenticatedDevice, string, error) {
	var (
		dev               Device
		storedHash        string
		u                 auth.User
		autoApp           int
		canStreamOnDemand int
		canDownload       int
		canViewPhotos     int
		vpnWarnDismissed  int
	)
	err := s.db.ReadMain().QueryRowContext(ctx, `
		SELECT d.id, d.user_id, d.device_name, d.platform, d.app_version, d.token_prefix, d.token_hash, d.last_ip, d.last_seen_at, d.created_at,
		       u.id, u.username, u.role, u.weekly_quota, u.quota_period, u.max_streams, u.expires_at, u.grace_days, u.auto_approve, u.max_rating,
		       u.can_stream_ondemand, u.can_download, u.can_view_photos, u.ondemand_vpn_warn_dismissed
		FROM watch_devices d
		INNER JOIN users u ON u.id = d.user_id
		WHERE `+cond+` AND d.revoked_at = '' AND u.disabled = 0`,
		arg,
	).Scan(
		&dev.ID, &dev.UserID, &dev.DeviceName, &dev.Platform, &dev.AppVersion, &dev.TokenPrefix, &storedHash, &dev.LastIP, &dev.LastSeenAt, &dev.CreatedAt,
		&u.ID, &u.Username, &u.Role, &u.WeeklyQuota, &u.QuotaPeriod, &u.MaxStreams, &u.ExpiresAt, &u.GraceDays, &autoApp, &u.MaxRating,
		&canStreamOnDemand, &canDownload, &canViewPhotos, &vpnWarnDismissed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrDeviceUnauthorized
	}
	if err != nil {
		return nil, "", err
	}
	s.graceMu.RLock()
	graceFn := s.graceFn
	s.graceMu.RUnlock()
	effGrace := u.GraceDays
	if graceFn != nil {
		effGrace = graceFn(ctx, u.GraceDays)
	} else if effGrace < 0 {
		effGrace = 3
	}
	if hardExp, _, _ := auth.EvaluateAccountExpiry(u.Role, u.ExpiresAt, effGrace, time.Now().UTC()); hardExp {
		return nil, "", ErrDeviceUnauthorized
	}
	u.QuotaPeriod = auth.NormalizeQuotaPeriod(u.QuotaPeriod)
	u.MaxStreams = auth.ClampMaxStreams(u.MaxStreams)
	u.CanStreamOnDemand = u.Role == "owner" || canStreamOnDemand != 0
	u.CanDownload = u.Role == "owner" || canDownload != 0
	u.CanViewPhotos = u.Role == "owner" || canViewPhotos != 0
	u.OnDemandVPNWarnDismissed = vpnWarnDismissed != 0
	u.AutoApprove = autoApp != 0
	u.AuthMethod = "watch_device"
	dev.Username = u.Username
	dev.Role = u.Role
	return &AuthenticatedDevice{Device: dev, User: &u}, storedHash, nil
}

// touchLastSeen records last_seen_at at most once every 5 minutes per device, or immediately
// when a device reports a new app version.
// Register on seenWG while holding seenMu so DrainAsync/CloseAsync can never race with Add(1).
func (s *Service) touchLastSeen(deviceID int64, clientIP, appVersion, currentVersion string) {
	ver := sanitizeText(appVersion, 32)
	versionChanged := ver != "" && ver != currentVersion
	s.seenMu.Lock()
	lastUp := s.lastSeenUp[deviceID]
	shouldUpdate := !s.seenDraining && (versionChanged || time.Since(lastUp) > 5*time.Minute)
	if shouldUpdate {
		s.lastSeenUp[deviceID] = time.Now()
		s.seenWG.Add(1)
	}
	s.seenMu.Unlock()
	if !shouldUpdate {
		return
	}
	ip := sanitizeText(clientIP, 64)
	now := nowRFC3339()
	go func(id int64, ipAddr, ts, appVer string) {
		defer s.seenWG.Done()
		uCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.db.WriteMain(uCtx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(uCtx,
				"UPDATE watch_devices SET last_ip = ?, last_seen_at = ?, app_version = CASE WHEN ? <> '' THEN ? ELSE app_version END WHERE id = ?",
				ipAddr, ts, appVer, appVer, id,
			)
			return err
		})
	}(deviceID, ip, now, ver)
}

// RotateDeviceToken replaces the token of an active device. The old token stops working at once.
func (s *Service) RotateDeviceToken(ctx context.Context, deviceID, userID int64) (RedeemResult, error) {
	devToken, err := randomToken(DeviceTokenPrefix)
	if err != nil {
		return RedeemResult{}, err
	}
	tokPrefix := devToken[:14]
	var dev Device
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, device_name, platform, app_version, last_ip, last_seen_at, created_at
			FROM watch_devices WHERE id = ? AND user_id = ? AND revoked_at = ''`,
			deviceID, userID,
		).Scan(&dev.ID, &dev.UserID, &dev.DeviceName, &dev.Platform, &dev.AppVersion, &dev.LastIP, &dev.LastSeenAt, &dev.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceUnauthorized
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE watch_devices SET token_hash = ?, token_prefix = ? WHERE id = ?", hashStr(devToken), tokPrefix, deviceID)
		return err
	}); err != nil {
		return RedeemResult{}, err
	}
	dev.TokenPrefix = tokPrefix
	return RedeemResult{DeviceToken: devToken, Device: dev}, nil
}

func checkDeviceCap(ctx context.Context, tx *sql.Tx, userID int64) error {
	var cnt int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_devices WHERE user_id = ? AND revoked_at = ''", userID).Scan(&cnt); err != nil {
		return err
	}
	if cnt >= maxDevicesPerUser {
		return ErrDeviceLimit
	}
	return nil
}

func (s *Service) ListDevices(ctx context.Context, userID int64, isOwner bool) ([]Device, error) {
	query := `
		SELECT d.id, d.user_id, u.username, u.role, d.device_name, d.platform, d.app_version, d.token_prefix, d.last_ip, d.last_seen_at, d.created_at
		FROM watch_devices d
		INNER JOIN users u ON u.id = d.user_id
		WHERE d.revoked_at = ''`
	args := []any{}
	if !isOwner {
		query += " AND d.user_id = ?"
		args = append(args, userID)
	}
	query += " ORDER BY d.id DESC"
	rows, err := s.db.ReadMain().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Device, 0)
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.UserID, &d.Username, &d.Role, &d.DeviceName, &d.Platform, &d.AppVersion, &d.TokenPrefix, &d.LastIP, &d.LastSeenAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Service) RevokeDevice(ctx context.Context, deviceID, callerUserID int64, isOwner bool) error {
	now := nowRFC3339()
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var ownerID int64
		err := tx.QueryRowContext(ctx, "SELECT user_id FROM watch_devices WHERE id = ? AND revoked_at = ''", deviceID).Scan(&ownerID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		if !isOwner && ownerID != callerUserID {
			return ErrForbidden
		}
		_, err = tx.ExecContext(ctx, "UPDATE watch_devices SET revoked_at = ? WHERE id = ?", now, deviceID)
		return err
	})
	if err == nil {
		s.seenMu.Lock()
		delete(s.lastSeenUp, deviceID)
		s.seenMu.Unlock()
	}
	return err
}
