package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	supporterWebhookSecretAAD = "supporter.webhook_secret"
	householdCookieSecretAAD  = "auth.household_secret"
	HouseholdEnrollCookieName = "vibarr_household"
	householdCookieMaxAgeSec  = 90 * 24 * 60 * 60
	lockdownMessage           = "Server is temporarily in maintenance lockdown"
)

var (
	supporterDummyBcryptHash = []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")
	paypalHandleRe           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	cryptoAddrRe             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{11,159}$`)
)

var allowedCryptoCoins = map[string]bool{
	"BTC":  true,
	"ETH":  true,
	"SOL":  true,
	"USDC": true,
	"USDT": true,
	"LTC":  true,
	"XMR":  true,
	"DOGE": true,
}

var allowedSubtitlePresets = map[string]bool{
	"default":       true,
	"cinema_yellow": true,
	"high_contrast": true,
	"large_tv":      true,
	"clean_outline": true,
	"cyan_safe":     true,
}

// ── Sliding-window limiters & replay cache (scoped per *Server without retaining pointers) ──

type windowCounter struct {
	mu          sync.Mutex
	buckets     map[string]*rlBucket
	maxFailures int
	window      time.Duration
	nowFunc     func() time.Time
}

func newWindowCounter(maxFailures int, window time.Duration) *windowCounter {
	return &windowCounter{
		buckets:     make(map[string]*rlBucket),
		maxFailures: maxFailures,
		window:      window,
		nowFunc:     time.Now,
	}
}

func (c *windowCounter) now() time.Time {
	if c.nowFunc != nil {
		return c.nowFunc()
	}
	return time.Now()
}

func (c *windowCounter) acquire(keys ...string) (bool, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	cutoff := now.Add(-c.window)
	for _, raw := range keys {
		if raw == "" {
			continue
		}
		k := capRLKey(raw)
		if b, ok := c.buckets[k]; ok {
			pruneBucket(b, cutoff)
			if len(b.failures) >= c.maxFailures {
				return false, retryAfter(b.failures[0].Add(c.window), now)
			}
		}
	}
	for _, raw := range keys {
		if raw == "" {
			continue
		}
		k := capRLKey(raw)
		b := c.buckets[k]
		if b == nil {
			evictIfFull(c.buckets, now, c.window)
			b = &rlBucket{}
			c.buckets[k] = b
		}
		pruneBucket(b, cutoff)
		b.failures = append(b.failures, now)
		b.lastSeen = now
	}
	return true, 0
}

func (c *windowCounter) forgive(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, raw := range keys {
		if raw == "" {
			continue
		}
		k := capRLKey(raw)
		if b, ok := c.buckets[k]; ok && len(b.failures) > 0 {
			b.failures = b.failures[:len(b.failures)-1]
			if len(b.failures) == 0 {
				delete(c.buckets, k)
			}
		}
	}
}

func (c *windowCounter) forgiveIPAndResetUser(ipKey, userKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ipKey != "" {
		k := capRLKey(ipKey)
		if b, ok := c.buckets[k]; ok && len(b.failures) > 0 {
			b.failures = b.failures[:len(b.failures)-1]
			if len(b.failures) == 0 {
				delete(c.buckets, k)
			}
		}
	}
	if userKey != "" {
		delete(c.buckets, capRLKey(userKey))
	}
}

type webhookReplayStore struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (r *webhookReplayStore) claim(key string, now time.Time, ttl time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]time.Time)
	}
	for k, exp := range r.seen {
		if !now.Before(exp) {
			delete(r.seen, k)
		}
	}
	if exp, exists := r.seen[key]; exists && now.Before(exp) {
		return false
	}
	if len(r.seen) >= 4096 {
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range r.seen {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
			}
		}
		if oldestKey != "" {
			delete(r.seen, oldestKey)
		}
	}
	r.seen[key] = now.Add(ttl)
	return true
}

func (r *webhookReplayStore) release(key string) {
	r.mu.Lock()
	delete(r.seen, key)
	r.mu.Unlock()
}

var (
	renewalNotifyLimiter = newWindowCounter(5, 10*time.Minute)
	householdPINLimiter  = newWindowCounter(5, 15*time.Minute)
	renewalWebhookReplay webhookReplayStore
	ownerPINFailures     failureTally
)

// An owner PIN is removed after this many wrong guesses in a row, so the
// owner account falls back to full sign-in.
const ownerPINMaxFailures = 10

type failureTally struct {
	mu     sync.Mutex
	counts map[string]int
}

func (f *failureTally) add(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = make(map[string]int)
	}
	f.counts[key]++
	return f.counts[key]
}

func (f *failureTally) reset(key string) {
	f.mu.Lock()
	delete(f.counts, key)
	f.mu.Unlock()
}

func (s *Server) serverScopePrefix() string {
	return fmt.Sprintf("%p|", s)
}

func (s *Server) requestClientIPKey(r *http.Request) string {
	if s != nil && s.hosting != nil {
		return normalizeRLIP(s.hosting.clientIP(r).String())
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return normalizeRLIP(host)
}

func (s *Server) requireInteractiveOwnerSession(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	user, ok := mustUser(w, r)
	if !ok {
		return nil, false
	}
	if user.Role != "owner" || user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to make this change.")
		return nil, false
	}
	return user, true
}

func parsePathUserID(r *http.Request, prefix, suffix string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue("id"))
	if raw == "" {
		p := r.URL.Path
		if strings.HasPrefix(p, prefix) && strings.HasSuffix(p, suffix) && len(p) > len(prefix)+len(suffix) {
			raw = p[len(prefix) : len(p)-len(suffix)]
		}
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid user id")
	}
	return id, nil
}

// ── Auth /me & Grace Helpers ───────────────────────────────────────────────

type UserPlaybackPreferences struct {
	SleepMinutes     int    `json:"sleep_minutes"`
	StopAfterEpisode bool   `json:"stop_after_episode"`
	SubtitlePreset   string `json:"subtitle_preset"`
	HideSpoilers     bool   `json:"hide_spoilers"`
}

func defaultUserPlaybackPreferences() UserPlaybackPreferences {
	return UserPlaybackPreferences{
		SleepMinutes:     0,
		StopAfterEpisode: false,
		SubtitlePreset:   "default",
		HideSpoilers:     false,
	}
}

func parseUserPlaybackPreferences(raw string) UserPlaybackPreferences {
	out := defaultUserPlaybackPreferences()
	s := strings.TrimSpace(raw)
	if s == "" || s == "{}" {
		return out
	}
	_ = json.Unmarshal([]byte(s), &out)
	if out.SleepMinutes < 0 {
		out.SleepMinutes = 0
	}
	if out.SleepMinutes > 720 {
		out.SleepMinutes = 720
	}
	if !allowedSubtitlePresets[out.SubtitlePreset] {
		out.SubtitlePreset = "default"
	}
	return out
}

type authMePayload struct {
	*auth.User
	ExpiresAt          string                  `json:"expires_at"`
	InGrace            bool                    `json:"in_grace"`
	GraceEndsAt        string                  `json:"grace_ends_at"`
	RenewalRequestedAt string                  `json:"renewal_requested_at"`
	HasPIN             bool                    `json:"has_pin"`
	Prefs              UserPlaybackPreferences `json:"prefs"`
}

func (s *Server) buildAuthMePayload(ctx context.Context, user *auth.User) authMePayload {
	uCopy := *user
	if s != nil && s.db != nil && s.db.Main != nil && uCopy.ID > 0 {
		var pinHash string
		_ = s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT expires_at, grace_days, renewal_requested_at, renewal_note, pin_hash, curfew_json, prefs_json FROM users WHERE id = ?",
			uCopy.ID,
		).Scan(&uCopy.ExpiresAt, &uCopy.GraceDays, &uCopy.RenewalRequestedAt, &uCopy.RenewalNote, &pinHash, &uCopy.CurfewJSON, &uCopy.PrefsJSON)
		uCopy.HasPIN = strings.TrimSpace(pinHash) != ""
	}
	effGrace := 3
	if s != nil && s.auth != nil {
		effGrace = s.auth.EffectiveGraceDays(ctx, uCopy.GraceDays)
	}
	_, inGrace, graceEnd := auth.EvaluateAccountExpiry(uCopy.Role, uCopy.ExpiresAt, effGrace, time.Now().UTC())
	uCopy.InGrace = inGrace
	uCopy.GraceEndsAt = graceEnd
	return authMePayload{
		User:               &uCopy,
		ExpiresAt:          uCopy.ExpiresAt,
		InGrace:            inGrace,
		GraceEndsAt:        graceEnd,
		RenewalRequestedAt: uCopy.RenewalRequestedAt,
		HasPIN:             uCopy.HasPIN,
		Prefs:              parseUserPlaybackPreferences(uCopy.PrefsJSON),
	}
}

// DefaultSupporterGraceDays returns the configured default_grace_days (0..30, default 3).
func (s *Server) DefaultSupporterGraceDays(ctx context.Context) int {
	cfg := s.loadSupporterConfig(ctx)
	return cfg.DefaultGraceDays
}

func (s *Server) isUserHardExpired(ctx context.Context, userID int64) bool {
	if s == nil || s.db == nil || s.db.Main == nil || userID <= 0 {
		return false
	}
	var role, expiresAt string
	var graceDays int
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT role, expires_at, grace_days FROM users WHERE id = ?",
		userID,
	).Scan(&role, &expiresAt, &graceDays); err != nil {
		return false
	}
	effGrace := 3
	if s.auth != nil {
		effGrace = s.auth.EffectiveGraceDays(ctx, graceDays)
	}
	hardExp, _, _ := auth.EvaluateAccountExpiry(role, expiresAt, effGrace, time.Now().UTC())
	return hardExp
}

// ── Supporter / Donations / Welcome Steps / Sleep Policy / Renewal ─────────

type SupporterTier struct {
	Key     string `json:"key,omitempty"`
	Label   string `json:"label"`
	Days    int    `json:"days"`
	Amount  string `json:"amount"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type CryptoWallet struct {
	Coin    string `json:"coin"`
	Network string `json:"network"`
	Address string `json:"address"`
	Memo    string `json:"memo"`
}

type WelcomeStep struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	LinkLabel string `json:"link_label"`
	LinkURL   string `json:"link_url"`
}

type SleepPolicy struct {
	Enabled        bool `json:"enabled"`
	MinMinutes     int  `json:"min_minutes"`
	MaxIdleMinutes int  `json:"max_idle_minutes"`
}

type supporterStoredConfig struct {
	Enabled             bool            `json:"enabled"`
	Headline            string          `json:"headline"`
	Message             string          `json:"message"`
	DefaultGraceDays    int             `json:"default_grace_days"`
	Tiers               []SupporterTier `json:"tiers"`
	PayPalMe            string          `json:"paypal_me"`
	StripeLink          string          `json:"stripe_link"`
	KofiURL             string          `json:"kofi_url"`
	CashAppURL          string          `json:"cashapp_url"`
	VenmoURL            string          `json:"venmo_url"`
	BTCPayURL           string          `json:"btcpay_url"`
	CustomLabel         string          `json:"custom_label"`
	CustomURL           string          `json:"custom_url"`
	CryptoWallets       []CryptoWallet  `json:"crypto_wallets"`
	WelcomeSteps        []WelcomeStep   `json:"welcome_steps"`
	SleepPolicy         SleepPolicy     `json:"sleep_policy"`
	WebhookEnabled      bool            `json:"webhook_enabled"`
	WebhookSecretSealed string          `json:"webhook_secret_sealed,omitempty"`
}

type SupporterConfigView struct {
	Enabled          bool            `json:"enabled"`
	Headline         string          `json:"headline"`
	Message          string          `json:"message"`
	DefaultGraceDays int             `json:"default_grace_days"`
	Tiers            []SupporterTier `json:"tiers"`
	PayPalMe         string          `json:"paypal_me"`
	PayPalURL        string          `json:"paypal_url,omitempty"`
	StripeLink       string          `json:"stripe_link"`
	StripeURL        string          `json:"stripe_url,omitempty"`
	KofiURL          string          `json:"kofi_url"`
	CashAppURL       string          `json:"cashapp_url"`
	VenmoURL         string          `json:"venmo_url"`
	BTCPayURL        string          `json:"btcpay_url"`
	CustomLabel      string          `json:"custom_label"`
	CustomURL        string          `json:"custom_url"`
	CryptoWallets    []CryptoWallet  `json:"crypto_wallets"`
	WelcomeSteps     []WelcomeStep   `json:"welcome_steps"`
	SleepPolicy      SleepPolicy     `json:"sleep_policy"`
	WebhookEnabled   bool            `json:"webhook_enabled"`
	HasWebhookSecret bool            `json:"has_webhook_secret"`
	WebhookSecret    string          `json:"webhook_secret,omitempty"`
}

type SupporterPublicInfo struct {
	Enabled          bool            `json:"enabled"`
	Headline         string          `json:"headline"`
	Message          string          `json:"message"`
	DefaultGraceDays int             `json:"default_grace_days"`
	Tiers            []SupporterTier `json:"tiers"`
	PayPalMe         string          `json:"paypal_me,omitempty"`
	PayPalURL        string          `json:"paypal_url,omitempty"`
	StripeLink       string          `json:"stripe_link,omitempty"`
	StripeURL        string          `json:"stripe_url,omitempty"`
	KofiURL          string          `json:"kofi_url,omitempty"`
	CashAppURL       string          `json:"cashapp_url,omitempty"`
	VenmoURL         string          `json:"venmo_url,omitempty"`
	BTCPayURL        string          `json:"btcpay_url,omitempty"`
	CustomLabel      string          `json:"custom_label,omitempty"`
	CustomURL        string          `json:"custom_url,omitempty"`
	CryptoWallets    []CryptoWallet  `json:"crypto_wallets"`
	WelcomeSteps     []WelcomeStep   `json:"welcome_steps"`
	SleepPolicy      SleepPolicy     `json:"sleep_policy"`
}

func defaultWelcomeSteps() []WelcomeStep {
	return []WelcomeStep{
		{
			Title: "Browse and Watch",
			Body:  "Explore available movies and shows directly in your browser or pair a living-room device from your account menu.",
		},
		{
			Title: "Request New Titles",
			Body:  "Submit a title request whenever something is missing and follow download progress from your requests list.",
		},
		{
			Title: "Customize Playback",
			Body:  "Adjust subtitle presets, spoiler protection, and sleep timers in your personal playback preferences.",
		},
	}
}

func defaultSupporterStoredConfig() supporterStoredConfig {
	return supporterStoredConfig{
		Enabled:          false,
		Headline:         "",
		Message:          "",
		DefaultGraceDays: 3,
		Tiers:            []SupporterTier{},
		CryptoWallets:    []CryptoWallet{},
		WelcomeSteps:     defaultWelcomeSteps(),
		SleepPolicy: SleepPolicy{
			Enabled:        false,
			MinMinutes:     0,
			MaxIdleMinutes: 0,
		},
	}
}

func (s *Server) loadSupporterConfig(ctx context.Context) supporterStoredConfig {
	cfg := defaultSupporterStoredConfig()
	if s == nil || s.db == nil || s.db.Main == nil {
		return cfg
	}
	var raw string
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'supporter' AND key = 'config'",
	).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return cfg
	}
	var probe struct {
		DefaultGraceDays *int `json:"default_grace_days"`
	}
	_ = json.Unmarshal([]byte(raw), &probe)
	_ = json.Unmarshal([]byte(raw), &cfg)
	if probe.DefaultGraceDays == nil {
		cfg.DefaultGraceDays = 3
	}
	if cfg.DefaultGraceDays < 0 {
		cfg.DefaultGraceDays = 0
	}
	if cfg.DefaultGraceDays > 30 {
		cfg.DefaultGraceDays = 30
	}
	if cfg.Tiers == nil {
		cfg.Tiers = []SupporterTier{}
	}
	if cfg.CryptoWallets == nil {
		cfg.CryptoWallets = []CryptoWallet{}
	}
	if len(cfg.WelcomeSteps) == 0 {
		cfg.WelcomeSteps = defaultWelcomeSteps()
	}
	if cfg.SleepPolicy.MinMinutes < 0 {
		cfg.SleepPolicy.MinMinutes = 0
	}
	if cfg.SleepPolicy.MinMinutes > 720 {
		cfg.SleepPolicy.MinMinutes = 720
	}
	if cfg.SleepPolicy.MaxIdleMinutes < 0 {
		cfg.SleepPolicy.MaxIdleMinutes = 0
	}
	if cfg.SleepPolicy.MaxIdleMinutes > 720 {
		cfg.SleepPolicy.MaxIdleMinutes = 720
	}
	return cfg
}

func (s *Server) supporterWebhookSecret(cfg supporterStoredConfig) string {
	if s == nil || s.db == nil || strings.TrimSpace(cfg.WebhookSecretSealed) == "" {
		return ""
	}
	plain, err := s.db.DecryptSecret(supporterWebhookSecretAAD, cfg.WebhookSecretSealed)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(plain)
}

func (s *Server) supporterConfigToView(cfg supporterStoredConfig, freshSecret string) SupporterConfigView {
	steps := cfg.WelcomeSteps
	if len(steps) == 0 {
		steps = defaultWelcomeSteps()
	}
	return SupporterConfigView{
		Enabled:          cfg.Enabled,
		Headline:         cfg.Headline,
		Message:          cfg.Message,
		DefaultGraceDays: cfg.DefaultGraceDays,
		Tiers:            cfg.Tiers,
		PayPalMe:         cfg.PayPalMe,
		PayPalURL:        cfg.PayPalMe,
		StripeLink:       cfg.StripeLink,
		StripeURL:        cfg.StripeLink,
		KofiURL:          cfg.KofiURL,
		CashAppURL:       cfg.CashAppURL,
		VenmoURL:         cfg.VenmoURL,
		BTCPayURL:        cfg.BTCPayURL,
		CustomLabel:      cfg.CustomLabel,
		CustomURL:        cfg.CustomURL,
		CryptoWallets:    cfg.CryptoWallets,
		WelcomeSteps:     steps,
		SleepPolicy:      cfg.SleepPolicy,
		WebhookEnabled:   cfg.WebhookEnabled,
		HasWebhookSecret: s.supporterWebhookSecret(cfg) != "",
		WebhookSecret:    freshSecret,
	}
}

func (s *Server) publicSupporterInfo(ctx context.Context) SupporterPublicInfo {
	cfg := s.loadSupporterConfig(ctx)
	steps := cfg.WelcomeSteps
	if len(steps) == 0 {
		steps = defaultWelcomeSteps()
	}
	out := SupporterPublicInfo{
		Enabled:          cfg.Enabled,
		DefaultGraceDays: cfg.DefaultGraceDays,
		Tiers:            []SupporterTier{},
		CryptoWallets:    []CryptoWallet{},
		WelcomeSteps:     steps,
		SleepPolicy:      cfg.SleepPolicy,
	}
	if cfg.Enabled {
		out.Headline = cfg.Headline
		out.Message = cfg.Message
		out.Tiers = cfg.Tiers
		out.PayPalMe = cfg.PayPalMe
		out.PayPalURL = cfg.PayPalMe
		out.StripeLink = cfg.StripeLink
		out.StripeURL = cfg.StripeLink
		out.KofiURL = cfg.KofiURL
		out.CashAppURL = cfg.CashAppURL
		out.VenmoURL = cfg.VenmoURL
		out.BTCPayURL = cfg.BTCPayURL
		out.CustomLabel = cfg.CustomLabel
		out.CustomURL = cfg.CustomURL
		out.CryptoWallets = cfg.CryptoWallets
	}
	return out
}

func hasControlOrUnsafeURLChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) || r == '<' || r == '>' || r == '"' || r == '\'' || r == '`' {
			return true
		}
	}
	return false
}

func validateHTTPSURL(field, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 500 {
		return "", fmt.Errorf("%s must be 500 characters or fewer", field)
	}
	if hasControlOrUnsafeURLChar(s) {
		return "", fmt.Errorf("%s contains invalid characters", field)
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Host == "" {
		return "", fmt.Errorf("%s must be a valid https:// URL", field)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !isPlainHostPort(u.Host) {
		return "", fmt.Errorf("%s has an invalid host", field)
	}
	u.Scheme = "https"
	return u.String(), nil
}

func normalizePayPalMe(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, ":") && !strings.Contains(s, "/") {
		handle := strings.TrimPrefix(s, "@")
		if handle == "." || handle == ".." || !paypalHandleRe.MatchString(handle) {
			return "", errors.New("paypal_me handle may only contain letters, digits, '.', '_', or '-'")
		}
		return "https://paypal.me/" + handle, nil
	}
	clean, err := validateHTTPSURL("paypal_me", s)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(clean)
	switch strings.ToLower(u.Hostname()) {
	case "paypal.me", "www.paypal.me", "paypal.com", "www.paypal.com":
		return clean, nil
	default:
		return "", errors.New("paypal_me must be a bare handle or an https://paypal.me or https://www.paypal.com link")
	}
}

func cleanSingleLineText(raw string, maxRunes int) (string, error) {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > maxRunes {
		return "", fmt.Errorf("must be %d characters or fewer", maxRunes)
	}
	return out, nil
}

func cleanMultilineText(raw string, maxRunes int) (string, error) {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == '\r' {
			continue
		}
		if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > maxRunes {
		return "", fmt.Errorf("must be %d characters or fewer", maxRunes)
	}
	return out, nil
}

func sanitizeRenewalNote(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if runes := []rune(clean); len(runes) > 280 {
		return strings.TrimSpace(string(runes[:280]))
	}
	return clean
}

func (s *Server) handleGetSupporterPublic(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	info := s.publicSupporterInfo(r.Context())
	if user.Role == "kid" {
		info.Enabled = false
		info.Headline = ""
		info.Message = ""
		info.Tiers = []SupporterTier{}
		info.PayPalMe = ""
		info.PayPalURL = ""
		info.StripeLink = ""
		info.StripeURL = ""
		info.KofiURL = ""
		info.CashAppURL = ""
		info.VenmoURL = ""
		info.BTCPayURL = ""
		info.CustomLabel = ""
		info.CustomURL = ""
		info.CryptoWallets = []CryptoWallet{}
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleGetSupporterConfig(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}
	cfg := s.loadSupporterConfig(r.Context())
	writeJSON(w, http.StatusOK, s.supporterConfigToView(cfg, ""))
}

func (s *Server) handlePutSupporterConfig(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled          *bool            `json:"enabled"`
		Headline         *string          `json:"headline"`
		Message          *string          `json:"message"`
		DefaultGraceDays *int             `json:"default_grace_days"`
		Tiers            *[]SupporterTier `json:"tiers"`
		PayPalMe         *string          `json:"paypal_me"`
		PayPalURL        *string          `json:"paypal_url"`
		StripeLink       *string          `json:"stripe_link"`
		StripeURL        *string          `json:"stripe_url"`
		KofiURL          *string          `json:"kofi_url"`
		CashAppURL       *string          `json:"cashapp_url"`
		VenmoURL         *string          `json:"venmo_url"`
		BTCPayURL        *string          `json:"btcpay_url"`
		CustomLabel      *string          `json:"custom_label"`
		CustomURL        *string          `json:"custom_url"`
		Links            *struct {
			PayPal      *string `json:"paypal"`
			Stripe      *string `json:"stripe"`
			Kofi        *string `json:"kofi"`
			CashApp     *string `json:"cashapp"`
			Venmo       *string `json:"venmo"`
			BTCPay      *string `json:"btcpay"`
			CustomLabel *string `json:"custom_label"`
			Custom      *string `json:"custom"`
		} `json:"links"`
		CryptoWallets       *[]CryptoWallet `json:"crypto_wallets"`
		Wallets             *[]CryptoWallet `json:"wallets"`
		WelcomeSteps        *[]WelcomeStep  `json:"welcome_steps"`
		SleepPolicy         *SleepPolicy    `json:"sleep_policy"`
		WebhookEnabled      *bool           `json:"webhook_enabled"`
		RotateWebhookSecret bool            `json:"rotate_webhook_secret"`
		ClearWebhookSecret  bool            `json:"clear_webhook_secret"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	prev := s.loadSupporterConfig(r.Context())
	enabled := prev.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	headline := prev.Headline
	if in.Headline != nil {
		var err error
		headline, err = cleanSingleLineText(*in.Headline, 140)
		if err != nil {
			writeError(w, http.StatusBadRequest, "headline "+err.Error())
			return
		}
	}
	message := prev.Message
	if in.Message != nil {
		var err error
		message, err = cleanMultilineText(*in.Message, 2000)
		if err != nil {
			writeError(w, http.StatusBadRequest, "message "+err.Error())
			return
		}
	}
	defaultGrace := prev.DefaultGraceDays
	if in.DefaultGraceDays != nil {
		if *in.DefaultGraceDays < 0 || *in.DefaultGraceDays > 30 {
			writeError(w, http.StatusBadRequest, "default_grace_days must be between 0 and 30")
			return
		}
		defaultGrace = *in.DefaultGraceDays
	}

	tiers := prev.Tiers
	if in.Tiers != nil {
		if len(*in.Tiers) > 8 {
			writeError(w, http.StatusBadRequest, "at most 8 supporter tiers are allowed")
			return
		}
		tiers = make([]SupporterTier, 0, len(*in.Tiers))
		for i, t := range *in.Tiers {
			key, kerr := cleanSingleLineText(t.Key, 32)
			if kerr != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("tier %d key must be 32 characters or fewer", i+1))
				return
			}
			lbl, err := cleanSingleLineText(t.Label, 60)
			if err != nil || lbl == "" {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("tier %d label is required (max 60 chars)", i+1))
				return
			}
			if t.Days < 1 || t.Days > 3650 {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("tier %d days must be between 1 and 3650", i+1))
				return
			}
			amt, err := cleanSingleLineText(t.Amount, 40)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("tier %d amount must be 40 characters or fewer", i+1))
				return
			}
			tiers = append(tiers, SupporterTier{Key: key, Label: lbl, Days: t.Days, Amount: amt, Enabled: t.Enabled})
		}
	}

	pickStr := func(ptrs ...*string) (*string, bool) {
		for _, p := range ptrs {
			if p != nil {
				return p, true
			}
		}
		return nil, false
	}
	var linkPayPal, linkStripe, linkKofi, linkCashApp, linkVenmo, linkBTCPay, linkCustomLbl, linkCustomURL *string
	if in.Links != nil {
		linkPayPal = in.Links.PayPal
		linkStripe = in.Links.Stripe
		linkKofi = in.Links.Kofi
		linkCashApp = in.Links.CashApp
		linkVenmo = in.Links.Venmo
		linkBTCPay = in.Links.BTCPay
		linkCustomLbl = in.Links.CustomLabel
		linkCustomURL = in.Links.Custom
	}

	paypalMe := prev.PayPalMe
	if p, ok := pickStr(in.PayPalMe, in.PayPalURL, linkPayPal); ok {
		var err error
		paypalMe, err = normalizePayPalMe(*p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	stripeLink := prev.StripeLink
	if p, ok := pickStr(in.StripeLink, in.StripeURL, linkStripe); ok {
		var err error
		stripeLink, err = validateHTTPSURL("stripe_link", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	kofiURL := prev.KofiURL
	if p, ok := pickStr(in.KofiURL, linkKofi); ok {
		var err error
		kofiURL, err = validateHTTPSURL("kofi_url", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	cashappURL := prev.CashAppURL
	if p, ok := pickStr(in.CashAppURL, linkCashApp); ok {
		var err error
		cashappURL, err = validateHTTPSURL("cashapp_url", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	venmoURL := prev.VenmoURL
	if p, ok := pickStr(in.VenmoURL, linkVenmo); ok {
		var err error
		venmoURL, err = validateHTTPSURL("venmo_url", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	btcpayURL := prev.BTCPayURL
	if p, ok := pickStr(in.BTCPayURL, linkBTCPay); ok {
		var err error
		btcpayURL, err = validateHTTPSURL("btcpay_url", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	customLabel := prev.CustomLabel
	if p, ok := pickStr(in.CustomLabel, linkCustomLbl); ok {
		var err error
		customLabel, err = cleanSingleLineText(*p, 60)
		if err != nil {
			writeError(w, http.StatusBadRequest, "custom_label "+err.Error())
			return
		}
	}
	customURL := prev.CustomURL
	if p, ok := pickStr(in.CustomURL, linkCustomURL); ok {
		var err error
		customURL, err = validateHTTPSURL("custom_url", *p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	walletsIn := in.CryptoWallets
	if walletsIn == nil {
		walletsIn = in.Wallets
	}
	wallets := prev.CryptoWallets
	if walletsIn != nil {
		if len(*walletsIn) > 12 {
			writeError(w, http.StatusBadRequest, "at most 12 crypto wallets are allowed")
			return
		}
		wallets = make([]CryptoWallet, 0, len(*walletsIn))
		for i, cw := range *walletsIn {
			coin := strings.ToUpper(strings.TrimSpace(cw.Coin))
			if !allowedCryptoCoins[coin] {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("wallet %d coin must be one of BTC, ETH, SOL, USDC, USDT, LTC, XMR, or DOGE", i+1))
				return
			}
			netName, err := cleanSingleLineText(cw.Network, 40)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("wallet %d network %s", i+1, err.Error()))
				return
			}
			addr := strings.TrimSpace(cw.Address)
			if len(addr) < 12 || len(addr) > 160 || !cryptoAddrRe.MatchString(addr) {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("wallet %d address must be 12..160 valid alphanumeric address characters", i+1))
				return
			}
			memo, err := cleanSingleLineText(cw.Memo, 80)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("wallet %d memo %s", i+1, err.Error()))
				return
			}
			wallets = append(wallets, CryptoWallet{Coin: coin, Network: netName, Address: addr, Memo: memo})
		}
	}

	steps := prev.WelcomeSteps
	if in.WelcomeSteps != nil {
		if len(*in.WelcomeSteps) > 6 {
			writeError(w, http.StatusBadRequest, "at most 6 welcome steps are allowed")
			return
		}
		steps = make([]WelcomeStep, 0, len(*in.WelcomeSteps))
		for i, st := range *in.WelcomeSteps {
			title, err := cleanSingleLineText(st.Title, 100)
			if err != nil || title == "" {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("welcome step %d title is required (max 100 chars)", i+1))
				return
			}
			body, err := cleanMultilineText(st.Body, 600)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("welcome step %d body %s", i+1, err.Error()))
				return
			}
			linkLabel, err := cleanSingleLineText(st.LinkLabel, 60)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("welcome step %d link_label %s", i+1, err.Error()))
				return
			}
			linkURL, err := validateHTTPSURL(fmt.Sprintf("welcome_steps[%d].link_url", i), st.LinkURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			steps = append(steps, WelcomeStep{Title: title, Body: body, LinkLabel: linkLabel, LinkURL: linkURL})
		}
	}
	if len(steps) == 0 {
		steps = defaultWelcomeSteps()
	}

	sleepPolicy := prev.SleepPolicy
	if in.SleepPolicy != nil {
		if in.SleepPolicy.MinMinutes < 0 || in.SleepPolicy.MinMinutes > 720 {
			writeError(w, http.StatusBadRequest, "sleep_policy.min_minutes must be between 0 and 720")
			return
		}
		if in.SleepPolicy.MaxIdleMinutes < 0 || in.SleepPolicy.MaxIdleMinutes > 720 {
			writeError(w, http.StatusBadRequest, "sleep_policy.max_idle_minutes must be between 0 and 720")
			return
		}
		if in.SleepPolicy.MinMinutes > 0 && in.SleepPolicy.MaxIdleMinutes > 0 && in.SleepPolicy.MinMinutes > in.SleepPolicy.MaxIdleMinutes {
			writeError(w, http.StatusBadRequest, "sleep_policy.min_minutes cannot exceed max_idle_minutes")
			return
		}
		sleepPolicy = *in.SleepPolicy
	}

	webhookEnabled := prev.WebhookEnabled
	if in.WebhookEnabled != nil {
		webhookEnabled = *in.WebhookEnabled
	}

	sealedSecret := prev.WebhookSecretSealed
	freshSecret := ""
	if in.ClearWebhookSecret {
		sealedSecret = ""
	}
	if in.RotateWebhookSecret {
		var rawBytes [32]byte
		if _, err := rand.Read(rawBytes[:]); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to generate webhook secret")
			return
		}
		freshSecret = "whsec_" + hex.EncodeToString(rawBytes[:])
		sealedSecret = s.db.EncryptSecret(supporterWebhookSecretAAD, freshSecret)
	}

	next := supporterStoredConfig{
		Enabled:             enabled,
		Headline:            headline,
		Message:             message,
		DefaultGraceDays:    defaultGrace,
		Tiers:               tiers,
		PayPalMe:            paypalMe,
		StripeLink:          stripeLink,
		KofiURL:             kofiURL,
		CashAppURL:          cashappURL,
		VenmoURL:            venmoURL,
		BTCPayURL:           btcpayURL,
		CustomLabel:         customLabel,
		CustomURL:           customURL,
		CryptoWallets:       wallets,
		WelcomeSteps:        steps,
		SleepPolicy:         sleepPolicy,
		WebhookEnabled:      webhookEnabled,
		WebhookSecretSealed: sealedSecret,
	}
	rawJSON, err := json.Marshal(next)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to serialize config")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			r.Context(),
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('supporter', 'config', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(rawJSON), now,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save supporter config")
		return
	}
	_, _ = s.events.Publish(r.Context(), "supporter.config_updated", map[string]any{
		"enabled":         next.Enabled,
		"webhook_enabled": next.WebhookEnabled,
		"secret_rotated":  freshSecret != "",
		"by":              owner.Username,
	}, "settings", "supporter")
	writeJSON(w, http.StatusOK, s.supporterConfigToView(next, freshSecret))
}

func (s *Server) handleRotateSupporterWebhookSecret(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate webhook secret")
		return
	}
	freshSecret := "whsec_" + hex.EncodeToString(rawBytes[:])
	cur := s.loadSupporterConfig(r.Context())
	cur.WebhookSecretSealed = s.db.EncryptSecret(supporterWebhookSecretAAD, freshSecret)
	rawJSON, err := json.Marshal(cur)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to serialize config")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			r.Context(),
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('supporter', 'config', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(rawJSON), now,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save webhook secret")
		return
	}
	_, _ = s.events.Publish(r.Context(), "supporter.webhook_secret_rotated", map[string]any{
		"by": owner.Username,
	}, "settings", "supporter")
	writeJSON(w, http.StatusOK, map[string]any{
		"has_webhook_secret": true,
		"webhook_secret":     freshSecret,
	})
}

func (s *Server) handleCreateRenewalRequest(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.Role == "kid" {
		writeError(w, http.StatusForbidden, "child accounts cannot submit renewal notices")
		return
	}
	if user.Role == "owner" {
		writeError(w, http.StatusBadRequest, "owner accounts do not expire")
		return
	}
	var body struct {
		Note string `json:"note"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	note := sanitizeRenewalNote(body.Note)
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			r.Context(),
			"UPDATE users SET renewal_requested_at = ?, renewal_note = ? WHERE id = ?",
			now, note, user.ID,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not record renewal request")
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.renewal_requested", map[string]any{
		"user_id":  user.ID,
		"username": user.Username,
		"note":     note,
	}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"renewal_requested_at": now,
		"renewal_note":         note,
	})
}

func (s *Server) handlePublicRenewalNotify(w http.ResponseWriter, r *http.Request) {
	ipKey := s.serverScopePrefix() + "renew_ip:" + s.requestClientIPKey(r)
	if allowed, waitSec := renewalNotifyLimiter.acquire(ipKey); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(waitSec))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many renewal notifications. Try again in %d seconds.", waitSec))
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Note     string `json:"note"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	uname := strings.TrimSpace(body.Username)
	if uname == "" || body.Password == "" {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}
	clientIP := s.requestClientIPKey(r)
	limitUser := s.signInLimitName(r, uname)
	if s.loginRL != nil {
		if allowed, waitSec := s.loginRL.Acquire(clientIP, limitUser); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	var uid int64
	var dbUser, role, pwHash, expiresAt string
	var disabled int
	err := s.db.Main.QueryRowContext(
		r.Context(),
		"SELECT id, username, role, password_hash, disabled, expires_at FROM users WHERE LOWER(username) = LOWER(?) ORDER BY id ASC LIMIT 1",
		uname,
	).Scan(&uid, &dbUser, &role, &pwHash, &disabled, &expiresAt)
	if err != nil || disabled != 0 || role == "owner" || strings.TrimSpace(expiresAt) == "" {
		_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(body.Password))
		writeError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(pwHash), []byte(body.Password)) != nil {
		writeError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	if s.loginRL != nil {
		s.loginRL.Forgive(clientIP, limitUser)
	}
	note := sanitizeRenewalNote(body.Note)
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			r.Context(),
			"UPDATE users SET renewal_requested_at = ?, renewal_note = ? WHERE id = ?",
			now, note, uid,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not record renewal notification")
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.renewal_requested", map[string]any{
		"user_id":  uid,
		"username": dbUser,
		"note":     note,
		"source":   "login",
	}, "user", strconv.FormatInt(uid, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func computeExtendedExpiry(currentRaw string, days int, now time.Time) string {
	base := now.UTC()
	s := strings.TrimSpace(currentRaw)
	if s != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				if t.UTC().After(base) {
					base = t.UTC()
				}
				break
			}
		}
		if len(s) == 10 {
			if t, err := time.Parse("2006-01-02", s); err == nil {
				eod := time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC)
				if eod.After(base) {
					base = eod
				}
			}
		}
	}
	return base.AddDate(0, 0, days).UTC().Format(time.RFC3339)
}

func (s *Server) handleExtendUserExpiry(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	id, err := parsePathUserID(r, "/api/v1/users/", "/extend")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var body struct {
		Days int `json:"days"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Days < 1 || body.Days > 3650 {
		writeError(w, http.StatusBadRequest, "days must be between 1 and 3650")
		return
	}
	now := time.Now().UTC()
	var newExpires string
	err = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var role, curExpires string
		if qerr := tx.QueryRowContext(r.Context(), "SELECT role, expires_at FROM users WHERE id = ?", id).Scan(&role, &curExpires); qerr != nil {
			return qerr
		}
		if strings.EqualFold(role, "owner") {
			return errors.New("owner accounts cannot have an expiration date")
		}
		// A blank expiry means the account never expires; extending it must not start a countdown.
		newExpires = curExpires
		if strings.TrimSpace(curExpires) != "" {
			newExpires = computeExtendedExpiry(curExpires, body.Days, now)
		}
		_, uerr := tx.ExecContext(
			r.Context(),
			"UPDATE users SET expires_at = ?, renewal_requested_at = '', renewal_note = '' WHERE id = ?",
			newExpires, id,
		)
		return uerr
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	summary, err := s.auth.GetHouseholdUser(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load updated user")
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.expiry_extended", map[string]any{
		"user_id":    id,
		"username":   summary.Username,
		"days":       body.Days,
		"expires_at": newExpires,
		"by":         owner.Username,
	}, "user", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, summary)
}

func parseWebhookTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(sec, 0).UTC(), true
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (s *Server) handleInboundRenewalWebhook(w http.ResponseWriter, r *http.Request) {
	if s.isLockdownEnabled(r.Context()) {
		writeLockdownError(w)
		return
	}
	cfg := s.loadSupporterConfig(r.Context())
	secret := s.supporterWebhookSecret(cfg)
	if !cfg.WebhookEnabled || secret == "" {
		writeError(w, http.StatusForbidden, "inbound renewal webhook is disabled")
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	tsHdr := strings.TrimSpace(r.Header.Get("X-Vibarr-Timestamp"))
	tsTime, ok := parseWebhookTimestamp(tsHdr)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid or missing X-Vibarr-Timestamp")
		return
	}
	now := time.Now().UTC()
	skew := now.Sub(tsTime)
	if skew < -300*time.Second || skew > 300*time.Second {
		writeError(w, http.StatusUnauthorized, "webhook timestamp outside allowed 300s window")
		return
	}

	sigHdr := strings.TrimSpace(r.Header.Get("X-Vibarr-Signature"))
	if !strings.HasPrefix(sigHdr, "sha256=") {
		writeError(w, http.StatusUnauthorized, "invalid X-Vibarr-Signature format")
		return
	}
	gotSig, err := hex.DecodeString(strings.TrimPrefix(sigHdr, "sha256="))
	if err != nil || len(gotSig) != sha256.Size {
		writeError(w, http.StatusUnauthorized, "invalid X-Vibarr-Signature digest")
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsHdr))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}

	replayKey := s.serverScopePrefix() + "whsig:" + hex.EncodeToString(expectedSig)
	if !renewalWebhookReplay.claim(replayKey, now, 10*time.Minute) {
		writeError(w, http.StatusConflict, "duplicate webhook delivery rejected")
		return
	}

	var payload struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Days     int    `json:"days"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		renewalWebhookReplay.release(replayKey)
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if payload.Days < 1 || payload.Days > 730 {
		renewalWebhookReplay.release(replayKey)
		writeError(w, http.StatusBadRequest, "days must be between 1 and 730")
		return
	}
	uname := strings.TrimSpace(payload.Username)
	email := strings.TrimSpace(payload.Email)
	if uname == "" && email == "" {
		renewalWebhookReplay.release(replayKey)
		writeError(w, http.StatusBadRequest, "username or email is required")
		return
	}

	var uid int64
	var dbUsername, newExpires string
	var isOwnerErr bool
	err = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var role, curExpires string
		var qerr error
		if uname != "" {
			qerr = tx.QueryRowContext(
				r.Context(),
				"SELECT id, username, role, expires_at FROM users WHERE LOWER(username) = LOWER(?) ORDER BY id ASC LIMIT 1",
				uname,
			).Scan(&uid, &dbUsername, &role, &curExpires)
		}
		if (uname == "" || errors.Is(qerr, sql.ErrNoRows)) && email != "" {
			qerr = tx.QueryRowContext(
				r.Context(),
				"SELECT id, username, role, expires_at FROM users WHERE email != '' AND LOWER(email) = LOWER(?) ORDER BY id ASC LIMIT 1",
				email,
			).Scan(&uid, &dbUsername, &role, &curExpires)
		}
		if qerr != nil {
			return qerr
		}
		if strings.EqualFold(role, "owner") {
			isOwnerErr = true
			return errors.New("owner accounts cannot be renewed via webhook")
		}
		// A blank expiry means the account never expires; a payment must not start a countdown.
		newExpires = curExpires
		if strings.TrimSpace(curExpires) != "" {
			newExpires = computeExtendedExpiry(curExpires, payload.Days, now)
		}
		_, uerr := tx.ExecContext(
			r.Context(),
			"UPDATE users SET expires_at = ?, renewal_requested_at = '', renewal_note = '' WHERE id = ?",
			newExpires, uid,
		)
		return uerr
	})
	if err != nil {
		renewalWebhookReplay.release(replayKey)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		if isOwnerErr {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "could not apply renewal")
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.renewed_webhook", map[string]any{
		"user_id":    uid,
		"username":   dbUsername,
		"days":       payload.Days,
		"expires_at": newExpires,
	}, "user", strconv.FormatInt(uid, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"user_id":    uid,
		"username":   dbUsername,
		"days":       payload.Days,
		"expires_at": newExpires,
	})
}

// ── User Playback Preferences ──────────────────────────────────────────────

func (s *Server) handleGetAuthPreferences(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	var raw string
	_ = s.db.ReadMain().QueryRowContext(r.Context(), "SELECT prefs_json FROM users WHERE id = ?", user.ID).Scan(&raw)
	writeJSON(w, http.StatusOK, parseUserPlaybackPreferences(raw))
}

func (s *Server) handlePatchAuthPreferences(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	var in struct {
		SleepMinutes     *int    `json:"sleep_minutes"`
		StopAfterEpisode *bool   `json:"stop_after_episode"`
		SubtitlePreset   *string `json:"subtitle_preset"`
		HideSpoilers     *bool   `json:"hide_spoilers"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	var curRaw string
	if err := s.db.ReadMain().QueryRowContext(r.Context(), "SELECT prefs_json FROM users WHERE id = ?", user.ID).Scan(&curRaw); err != nil {
		writeError(w, http.StatusInternalServerError, "could not load user preferences")
		return
	}
	prefs := parseUserPlaybackPreferences(curRaw)

	if in.SleepMinutes != nil {
		sm := *in.SleepMinutes
		if sm < 0 || sm > 720 {
			writeError(w, http.StatusBadRequest, "sleep_minutes must be between 0 and 720")
			return
		}
		supCfg := s.loadSupporterConfig(r.Context())
		if supCfg.SleepPolicy.Enabled && supCfg.SleepPolicy.MinMinutes > 0 && sm > 0 && sm < supCfg.SleepPolicy.MinMinutes {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("sleep_minutes cannot be lower than %d minutes (set 0 to turn off your personal timer)", supCfg.SleepPolicy.MinMinutes))
			return
		}
		prefs.SleepMinutes = sm
	}
	if in.StopAfterEpisode != nil {
		prefs.StopAfterEpisode = *in.StopAfterEpisode
	}
	if in.SubtitlePreset != nil {
		preset := strings.ToLower(strings.TrimSpace(*in.SubtitlePreset))
		if !allowedSubtitlePresets[preset] {
			writeError(w, http.StatusBadRequest, "subtitle_preset must be one of default, cinema_yellow, high_contrast, large_tv, clean_outline, or cyan_safe")
			return
		}
		prefs.SubtitlePreset = preset
	}
	if in.HideSpoilers != nil {
		prefs.HideSpoilers = *in.HideSpoilers
	}

	encoded, err := json.Marshal(prefs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not encode preferences")
		return
	}
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "UPDATE users SET prefs_json = ? WHERE id = ?", string(encoded), user.ID)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save preferences")
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// ── Server Announcement Banner ─────────────────────────────────────────────

type SystemAnnouncement struct {
	Enabled     bool   `json:"enabled"`
	ID          string `json:"id"`
	Level       string `json:"level"`
	Message     string `json:"message"`
	ExpiresAt   string `json:"expires_at"`
	Dismissible *bool  `json:"dismissible,omitempty"`
}

func (a SystemAnnouncement) isDismissible() bool {
	if a.Dismissible == nil {
		return true
	}
	return *a.Dismissible
}

func (s *Server) loadSystemAnnouncement(ctx context.Context) SystemAnnouncement {
	ann := SystemAnnouncement{Level: "info"}
	if s == nil || s.db == nil || s.db.Main == nil {
		return ann
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'system' AND key = 'announcement'",
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return ann
	}
	_ = json.Unmarshal([]byte(raw), &ann)
	switch ann.Level {
	case "info", "warn", "maintenance":
	default:
		ann.Level = "info"
	}
	if ann.ExpiresAt != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, ann.ExpiresAt); err == nil {
				if !time.Now().UTC().Before(t.UTC()) {
					ann.Enabled = false
				}
				break
			}
		}
	}
	return ann
}

func (s *Server) activeStreamsAndUnpacking(ctx context.Context) (activeStreams int, activeUnpacking int) {
	if s == nil {
		return 0, 0
	}
	streams, _ := s.liveWatchSnapshot(ctx)
	activeStreams = len(streams)
	if ws := s.activeWatchSessions(); ws > activeStreams {
		activeStreams = ws
	}
	s.playerStreamsMu.Lock()
	var psTotal int
	for _, n := range s.playerStreams {
		psTotal += n
	}
	s.playerStreamsMu.Unlock()
	if psTotal > activeStreams {
		activeStreams = psTotal
	}

	if s.downloads != nil {
		view := s.downloads.SharedLiveView(ctx)
		for _, it := range view.Items {
			if it.State == "unpacking" || it.State == "checking" {
				activeUnpacking++
			}
		}
	}
	if s.db != nil && s.db.Main != nil {
		var dbUnpacking int
		if err := s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM downloads WHERE state IN ('unpacking', 'checking')",
		).Scan(&dbUnpacking); err == nil && dbUnpacking > activeUnpacking {
			activeUnpacking = dbUnpacking
		}
	}
	return activeStreams, activeUnpacking
}

func (s *Server) announcementPayload(ctx context.Context, ann SystemAnnouncement, isOwner bool) map[string]any {
	out := map[string]any{
		"enabled":         ann.Enabled,
		"id":              ann.ID,
		"level":           ann.Level,
		"message":         ann.Message,
		"expires_at":      ann.ExpiresAt,
		"dismissible":     ann.isDismissible(),
		"lockdown_active": s.isLockdownEnabled(ctx),
	}
	if isOwner {
		activeStreams, activeUnpacking := s.activeStreamsAndUnpacking(ctx)
		out["active_streams"] = activeStreams
		out["safe_to_restart"] = activeStreams == 0 && activeUnpacking == 0
	}
	return out
}

func (s *Server) handleGetSystemAnnouncement(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	ann := s.loadSystemAnnouncement(r.Context())
	writeJSON(w, http.StatusOK, s.announcementPayload(r.Context(), ann, hasOwnerPrivilege(user)))
}

func (s *Server) handlePutSystemAnnouncement(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled     bool   `json:"enabled"`
		ID          string `json:"id"`
		Level       string `json:"level"`
		Message     string `json:"message"`
		ExpiresAt   string `json:"expires_at"`
		Dismissible *bool  `json:"dismissible"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	level := strings.ToLower(strings.TrimSpace(in.Level))
	if level == "" {
		level = "info"
	}
	if level != "info" && level != "warn" && level != "maintenance" {
		writeError(w, http.StatusBadRequest, "level must be info, warn, or maintenance")
		return
	}
	msg, err := cleanMultilineText(in.Message, 320)
	if err != nil {
		writeError(w, http.StatusBadRequest, "message must be 320 characters or fewer")
		return
	}
	if in.Enabled && msg == "" {
		writeError(w, http.StatusBadRequest, "message is required when announcement is enabled")
		return
	}
	expiresAt := ""
	if rawExp := strings.TrimSpace(in.ExpiresAt); rawExp != "" {
		var parsed time.Time
		var okExp bool
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, perr := time.Parse(layout, rawExp); perr == nil {
				parsed = t.UTC()
				okExp = true
				break
			}
		}
		if !okExp {
			writeError(w, http.StatusBadRequest, "expires_at must be a valid RFC3339 timestamp")
			return
		}
		expiresAt = parsed.Format(time.RFC3339)
	}
	id, err := cleanSingleLineText(in.ID, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be 64 characters or fewer")
		return
	}
	if id == "" && in.Enabled {
		var rb [6]byte
		_, _ = rand.Read(rb[:])
		id = "ann_" + hex.EncodeToString(rb[:])
	}

	dismissible := true
	if in.Dismissible != nil {
		dismissible = *in.Dismissible
	}
	ann := SystemAnnouncement{
		Enabled:     in.Enabled,
		ID:          id,
		Level:       level,
		Message:     msg,
		ExpiresAt:   expiresAt,
		Dismissible: &dismissible,
	}
	encoded, err := json.Marshal(ann)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not serialize announcement")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			r.Context(),
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('system', 'announcement', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(encoded), now,
		)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save announcement")
		return
	}
	_, _ = s.events.Publish(r.Context(), "system.announcement_updated", map[string]any{
		"enabled": ann.Enabled,
		"id":      ann.ID,
		"level":   ann.Level,
		"by":      owner.Username,
	}, "settings", "announcement")
	writeJSON(w, http.StatusOK, s.announcementPayload(r.Context(), s.loadSystemAnnouncement(r.Context()), true))
}

// ── 1-Click Panic / Lockdown Mode ──────────────────────────────────────────

type LockdownState struct {
	Enabled      bool   `json:"enabled"`
	Reason       string `json:"reason"`
	KickSessions bool   `json:"kick_sessions"`
	UpdatedAt    string `json:"updated_at"`
}

func (s *Server) loadLockdownState(ctx context.Context) LockdownState {
	var st LockdownState
	if s == nil || s.db == nil || s.db.Main == nil {
		return st
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'security' AND key = 'lockdown'",
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return st
	}
	_ = json.Unmarshal([]byte(raw), &st)
	return st
}

func (s *Server) isLockdownEnabled(ctx context.Context) bool {
	return s.loadLockdownState(ctx).Enabled
}

func writeLockdownError(w http.ResponseWriter) {
	writeJSON(w, http.StatusLocked, map[string]string{
		"error":  "lockdown",
		"code":   "lockdown",
		"detail": lockdownMessage,
	})
}

// withLockdownGuard blocks public non-owner endpoints such as invite signup while Lockdown Mode is active.
func (s *Server) withLockdownGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.isLockdownEnabled(r.Context()) {
			writeLockdownError(w)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleAcceptInviteWithLockdown(w http.ResponseWriter, r *http.Request) {
	if s.isLockdownEnabled(r.Context()) {
		writeLockdownError(w)
		return
	}
	s.handleAcceptInvite(w, r)
}

func (s *Server) handleGetSecurityLockdown(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !hasOwnerPrivilege(user) {
		writeError(w, http.StatusForbidden, "Owner permission required")
		return
	}
	writeJSON(w, http.StatusOK, s.loadLockdownState(r.Context()))
}

func (s *Server) handlePostSecurityLockdown(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled        bool   `json:"enabled"`
		Reason         string `json:"reason"`
		KickSessions   bool   `json:"kick_sessions"`
		RevokeSessions bool   `json:"revoke_sessions"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	reason, err := cleanSingleLineText(in.Reason, 320)
	if err != nil {
		writeError(w, http.StatusBadRequest, "reason "+err.Error())
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := LockdownState{
		Enabled:      in.Enabled,
		Reason:       reason,
		KickSessions: in.KickSessions || in.RevokeSessions,
		UpdatedAt:    now,
	}
	encoded, err := json.Marshal(st)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not serialize lockdown state")
		return
	}

	var nonOwnerIDs []int64
	var revokedSessions int64
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(
			r.Context(),
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('security', 'lockdown', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(encoded), now,
		); err != nil {
			return err
		}
		if st.Enabled && st.KickSessions {
			rows, err := tx.QueryContext(r.Context(), "SELECT id FROM users WHERE LOWER(role) != 'owner'")
			if err != nil {
				return err
			}
			for rows.Next() {
				var uid int64
				if rows.Scan(&uid) == nil {
					nonOwnerIDs = append(nonOwnerIDs, uid)
				}
			}
			_ = rows.Close()
			res, err := tx.ExecContext(
				r.Context(),
				"DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE LOWER(role) != 'owner')",
			)
			if err != nil {
				return err
			}
			revokedSessions, _ = res.RowsAffected()
			_, _ = tx.ExecContext(
				r.Context(),
				"DELETE FROM watch_pair_codes WHERE user_id IN (SELECT id FROM users WHERE LOWER(role) != 'owner')",
			)
			_, _ = tx.ExecContext(
				r.Context(),
				"DELETE FROM api_keys WHERE user_id IN (SELECT id FROM users WHERE LOWER(role) != 'owner')",
			)
			_, _ = tx.ExecContext(
				r.Context(),
				"UPDATE watch_devices SET revoked_at = ? WHERE revoked_at = '' AND user_id IN (SELECT id FROM users WHERE LOWER(role) != 'owner')",
				st.UpdatedAt,
			)
		}
		return nil
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save lockdown state")
		return
	}

	if st.Enabled && s.exchange != nil {
		s.exchange.CancelAllPeerStreams()
	}
	if st.Enabled && st.KickSessions {
		for _, uid := range nonOwnerIDs {
			if s.ondemand != nil {
				s.ondemand.StopUserSessions(uid)
			}
			if s.liveTranscode != nil {
				s.liveTranscode.StopUserSessions(uid)
			}
			s.stopUserWatchStreams(uid)
			s.cancelUserDownloads(uid)
		}
	}

	_, _ = s.events.Publish(r.Context(), "security.lockdown_updated", map[string]any{
		"enabled":          st.Enabled,
		"reason":           st.Reason,
		"kick_sessions":    st.KickSessions,
		"revoked_sessions": revokedSessions,
		"by":               owner.Username,
	}, "security", "lockdown")
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":          st.Enabled,
		"reason":           st.Reason,
		"kick_sessions":    st.KickSessions,
		"updated_at":       st.UpdatedAt,
		"revoked_sessions": revokedSessions,
	})
}

// ── Kid Bedtime & Screen-Time Curfew + Lockdown Policy ─────────────────────

type CurfewPolicy struct {
	Enabled       bool   `json:"enabled"`
	StartHHMM     string `json:"start_hhmm"`
	EndHHMM       string `json:"end_hhmm"`
	DailyLimitMin int    `json:"daily_limit_min"`
	TZ            string `json:"tz"`
}

type curfewClockKey struct{}

// WithCurfewClock overrides the wall-clock time used by CheckPlaybackPolicy in tests.
func WithCurfewClock(ctx context.Context, now time.Time) context.Context {
	return context.WithValue(ctx, curfewClockKey{}, now)
}

func parseMinutesHHMM(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	hh, err1 := strconv.Atoi(s[:2])
	mm, err2 := strconv.Atoi(s[3:])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// EvaluateCurfew checks a parsed CurfewPolicy against local wall-clock bedtime and today's watched seconds.
func EvaluateCurfew(policy CurfewPolicy, watchedTodaySec int, localNow time.Time) (blocked bool, code string, detail string) {
	if !policy.Enabled {
		return false, "", ""
	}
	startMin, hasStart := parseMinutesHHMM(policy.StartHHMM)
	endMin, hasEnd := parseMinutesHHMM(policy.EndHHMM)
	if hasStart && hasEnd && startMin != endMin {
		curMin := localNow.Hour()*60 + localNow.Minute()
		inBedtime := false
		if startMin < endMin {
			inBedtime = curMin >= startMin && curMin < endMin
		} else {
			// Overnight span (e.g. 20:30 -> 07:00).
			inBedtime = curMin >= startMin || curMin < endMin
		}
		if inBedtime {
			return true, "curfew_bedtime", fmt.Sprintf("Playback is paused during bedtime hours (%s–%s).", strings.TrimSpace(policy.StartHHMM), strings.TrimSpace(policy.EndHHMM))
		}
	}
	if policy.DailyLimitMin > 0 && watchedTodaySec >= policy.DailyLimitMin*60 {
		return true, "curfew_daily_limit", fmt.Sprintf("Daily screen-time limit of %d minutes has been reached.", policy.DailyLimitMin)
	}
	return false, "", ""
}

func (s *Server) resolveCurfewLocation(ctx context.Context, tz string) *time.Location {
	if trimmed := strings.TrimSpace(tz); trimmed != "" {
		if loc, err := time.LoadLocation(trimmed); err == nil {
			return loc
		}
	}
	if s != nil && s.db != nil && s.db.Main != nil {
		var raw, name string
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'timezone'").Scan(&raw); err == nil {
			if json.Unmarshal([]byte(raw), &name) == nil && strings.TrimSpace(name) != "" {
				if loc, err := time.LoadLocation(strings.TrimSpace(name)); err == nil {
					return loc
				}
			}
		}
	}
	return time.Local
}

func (s *Server) watchedSecondsToday(ctx context.Context, userID int64, localNow time.Time) int {
	if s == nil || s.db == nil || s.db.Main == nil || userID <= 0 {
		return 0
	}
	loc := localNow.Location()
	dayStartLocal := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	dayEndUTC := dayStartLocal.AddDate(0, 0, 1).UTC()
	dayStartUTC := dayStartLocal.UTC()
	indexFloor := dayStartUTC.Add(-time.Second).Format(time.RFC3339)

	rows, err := s.db.ReadMain().QueryContext(
		ctx,
		"SELECT started_at, updated_at, watched_sec FROM watch_history WHERE user_id = ? AND updated_at >= ?",
		userID, indexFloor,
	)
	if err != nil {
		return 0
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var startedRaw, updatedRaw string
		var sec int
		if rows.Scan(&startedRaw, &updatedRaw, &sec) != nil || sec <= 0 {
			continue
		}
		var ts time.Time
		var ok bool
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, perr := time.Parse(layout, strings.TrimSpace(updatedRaw)); perr == nil {
				ts = parsed.UTC()
				ok = true
				break
			}
		}
		if ok && !ts.Before(dayStartUTC) && ts.Before(dayEndUTC) {
			// A session that began before midnight adds at most the time since midnight.
			if started, perr := time.Parse(time.RFC3339, strings.TrimSpace(startedRaw)); perr == nil && started.Before(dayStartUTC) {
				sec = min(sec, int(ts.Sub(dayStartUTC).Seconds()))
			}
			total += sec
		}
	}
	return total
}

// CheckPlaybackPolicy enforces Lockdown Mode and per-user bedtime/screen-time curfews for non-owners.
func (s *Server) CheckPlaybackPolicy(ctx context.Context, user *auth.User) (blocked bool, status int, code string, detail string) {
	if user == nil {
		return true, http.StatusUnauthorized, "unauthorized", "Authentication required"
	}
	if user.Role == "owner" {
		return false, 0, "", ""
	}
	if s.isLockdownEnabled(ctx) {
		return true, http.StatusLocked, "lockdown", lockdownMessage
	}

	rawCurfew := strings.TrimSpace(user.CurfewJSON)
	if s != nil && s.db != nil && s.db.Main != nil && user.ID > 0 {
		var dbCurfew string
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT curfew_json FROM users WHERE id = ?", user.ID).Scan(&dbCurfew); err == nil {
			rawCurfew = strings.TrimSpace(dbCurfew)
		}
	}
	if rawCurfew == "" || rawCurfew == "{}" {
		return false, 0, "", ""
	}
	var policy CurfewPolicy
	if err := json.Unmarshal([]byte(rawCurfew), &policy); err != nil || !policy.Enabled {
		return false, 0, "", ""
	}

	now := time.Now().UTC()
	if customNow, ok := ctx.Value(curfewClockKey{}).(time.Time); ok && !customNow.IsZero() {
		now = customNow
	}
	loc := s.resolveCurfewLocation(ctx, policy.TZ)
	localNow := now.In(loc)
	watchedSec := 0
	if policy.DailyLimitMin > 0 {
		watchedSec = s.watchedSecondsToday(ctx, user.ID, localNow)
	}
	if b, c, d := EvaluateCurfew(policy, watchedSec, localNow); b {
		return true, http.StatusForbidden, c, d
	}
	return false, 0, "", ""
}

// ── Fast Household Switcher & Numeric PIN ──────────────────────────────────

func isNumericPIN(pin string) bool {
	if len(pin) < 4 || len(pin) > 8 {
		return false
	}
	for i := 0; i < len(pin); i++ {
		if pin[i] < '0' || pin[i] > '9' {
			return false
		}
	}
	return true
}

func (s *Server) handlePutAuthPIN(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with a browser password session to manage your household PIN.")
		return
	}
	var body struct {
		PIN             string `json:"pin"`
		Password        string `json:"password"`
		CurrentPassword string `json:"current_password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	pin := strings.TrimSpace(body.PIN)
	pw := body.Password
	if pw == "" {
		pw = body.CurrentPassword
	}

	if pin != "" && !isNumericPIN(pin) {
		writeError(w, http.StatusBadRequest, "PIN must be 4 to 8 numeric digits")
		return
	}

	if user.Role == "owner" && pin != "" {
		if user.AuthMethod != "session" {
			writeError(w, http.StatusForbidden, "Sign in with your owner password session to set or change your PIN.")
			return
		}
		ipKey := s.requestClientIPKey(r)
		if s.loginRL != nil {
			if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(waitSec))
				writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many attempts. Try again in %d seconds.", waitSec))
				return
			}
		}
		var pwHash string
		err := s.db.Main.QueryRowContext(r.Context(), "SELECT password_hash FROM users WHERE id = ? AND disabled = 0", user.ID).Scan(&pwHash)
		if err != nil || pw == "" || bcrypt.CompareHashAndPassword([]byte(pwHash), []byte(pw)) != nil {
			if err != nil {
				_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(pw))
			}
			writeJSON(w, http.StatusForbidden, map[string]string{
				"detail": "Current password is required to set or change an owner PIN",
				"code":   "password_required",
			})
			return
		}
		if s.loginRL != nil {
			s.loginRL.ForgiveAndResetUser(ipKey, s.signInLimitName(r, user.Username), user.Username)
		}
	}

	pinHashStr := ""
	if pin != "" {
		hashed, err := bcrypt.GenerateFromPassword([]byte(pin), bcrypt.DefaultCost)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not hash PIN")
			return
		}
		pinHashStr = string(hashed)
	}

	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "UPDATE users SET pin_hash = ? WHERE id = ?", pinHashStr, user.ID)
		return err
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save PIN")
		return
	}
	householdPINLimiter.forgiveIPAndResetUser("", fmt.Sprintf("%spin_uid:%d", s.serverScopePrefix(), user.ID))
	ownerPINFailures.reset(fmt.Sprintf("%spin_uid:%d", s.serverScopePrefix(), user.ID))
	_, _ = s.events.Publish(r.Context(), "auth.pin_updated", map[string]any{
		"username": user.Username,
		"has_pin":  pinHashStr != "",
	}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"has_pin": pinHashStr != "",
	})
}

type householdCookieClaims struct {
	V   int    `json:"v"`
	IAT int64  `json:"iat"`
	EXP int64  `json:"exp"`
	JTI string `json:"jti"`
}

func (s *Server) householdHMACKey(ctx context.Context) ([]byte, error) {
	var raw string
	err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'auth' AND key = 'household_secret'",
	).Scan(&raw)
	if err == nil && strings.TrimSpace(raw) != "" {
		var sealed string
		if json.Unmarshal([]byte(raw), &sealed) == nil && sealed != "" {
			if plain, derr := s.db.DecryptSecret(householdCookieSecretAAD, sealed); derr == nil {
				if kb, berr := base64.RawURLEncoding.DecodeString(plain); berr == nil && len(kb) == 32 {
					return kb, nil
				}
			}
		}
	}

	var kb [32]byte
	if _, err := rand.Read(kb[:]); err != nil {
		return nil, err
	}
	sealed := s.db.EncryptSecret(householdCookieSecretAAD, base64.RawURLEncoding.EncodeToString(kb[:]))
	valJSON, err := json.Marshal(sealed)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var existing string
		if tx.QueryRowContext(
			ctx,
			"SELECT value_json FROM settings WHERE namespace = 'auth' AND key = 'household_secret'",
		).Scan(&existing) == nil && existing != "" {
			var s2 string
			if json.Unmarshal([]byte(existing), &s2) == nil {
				if plain, derr := s.db.DecryptSecret(householdCookieSecretAAD, s2); derr == nil {
					if k2, berr := base64.RawURLEncoding.DecodeString(plain); berr == nil && len(k2) == 32 {
						copy(kb[:], k2)
						return nil
					}
				}
			}
		}
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('auth', 'household_secret', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(valJSON), now,
		)
		return err
	}); err != nil {
		return nil, err
	}
	return kb[:], nil
}

// householdCookieKey ties the signing key to every owner's password, so a new
// owner password makes earlier household cookies useless.
func (s *Server) householdCookieKey(ctx context.Context, secret []byte) ([]byte, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT id, password_hash FROM users WHERE role = 'owner' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mac := hmac.New(sha256.New, secret)
	for rows.Next() {
		var id int64
		var hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, err
		}
		fmt.Fprintf(mac, "%d:%s\n", id, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return mac.Sum(nil), nil
}

func (s *Server) signHouseholdCookie(ctx context.Context, now time.Time) (string, time.Time, error) {
	secret, err := s.householdHMACKey(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	key, err := s.householdCookieKey(ctx, secret)
	if err != nil {
		return "", time.Time{}, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", time.Time{}, err
	}
	exp := now.UTC().Add(time.Duration(householdCookieMaxAgeSec) * time.Second)
	claims := householdCookieClaims{
		V:   1,
		IAT: now.UTC().Unix(),
		EXP: exp.Unix(),
		JTI: hex.EncodeToString(nonce[:]),
	}
	rawJSON, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(rawJSON)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payloadB64))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadB64 + "." + sigB64, exp, nil
}

func (s *Server) hasValidHouseholdCookie(r *http.Request) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	c, err := r.Cookie(HouseholdEnrollCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	var rawSetting string
	if err := s.db.ReadMain().QueryRowContext(
		r.Context(),
		"SELECT value_json FROM settings WHERE namespace = 'auth' AND key = 'household_secret'",
	).Scan(&rawSetting); err != nil || strings.TrimSpace(rawSetting) == "" {
		return false
	}
	var sealed string
	if json.Unmarshal([]byte(rawSetting), &sealed) != nil || sealed == "" {
		return false
	}
	plain, err := s.db.DecryptSecret(householdCookieSecretAAD, sealed)
	if err != nil {
		return false
	}
	secret, err := base64.RawURLEncoding.DecodeString(plain)
	if err != nil || len(secret) != 32 {
		return false
	}
	key, err := s.householdCookieKey(r.Context(), secret)
	if err != nil {
		return false
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(gotSig) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(gotSig, mac.Sum(nil)) {
		return false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var claims householdCookieClaims
	if json.Unmarshal(payloadBytes, &claims) != nil || claims.V != 1 {
		return false
	}
	return time.Now().UTC().Unix() < claims.EXP
}

func (s *Server) handleEnrollHousehold(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	token, exp, err := s.signHouseholdCookie(r.Context(), time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not enroll household browser")
		return
	}
	secure := s.cfg.CookieSecure
	if s.hosting != nil {
		secure = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     HouseholdEnrollCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   householdCookieMaxAgeSec,
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	// This browser is shared from now on, so the sign-in it already holds must end when it closes too.
	if c, cerr := r.Cookie(auth.SessionCookieName); cerr == nil && c.Value != "" {
		s.writeSessionCookie(w, r, c.Value, 0)
	}
	_, _ = s.events.Publish(r.Context(), "auth.household_enrolled", map[string]any{
		"by":         owner.Username,
		"expires_at": exp.Format(time.RFC3339),
	}, "auth", "household")
	writeJSON(w, http.StatusOK, map[string]any{
		"enrolled":   true,
		"expires_at": exp.Format(time.RFC3339),
	})
}

func (s *Server) handleUnenrollHousehold(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireInteractiveOwnerSession(w, r)
	if !ok {
		return
	}
	_ = s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "DELETE FROM settings WHERE namespace = 'auth' AND key = 'household_secret'")
		return err
	})
	secure := s.cfg.CookieSecure
	if s.hosting != nil {
		secure = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     HouseholdEnrollCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	_, _ = s.events.Publish(r.Context(), "auth.household_unenrolled", map[string]any{
		"by": owner.Username,
	}, "auth", "household")
	writeJSON(w, http.StatusOK, map[string]bool{"enrolled": false})
}

type HouseholdProfile struct {
	ID                int64  `json:"id"`
	Username          string `json:"username"`
	Role              string `json:"role"`
	RequiresPIN       bool   `json:"requires_pin"`
	HasPIN            bool   `json:"has_pin"`
	RequiresFullLogin bool   `json:"requires_full_login,omitempty"`
}

func (s *Server) handleGetHouseholdProfiles(w http.ResponseWriter, r *http.Request) {
	if !s.hasValidHouseholdCookie(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"enrolled": false,
			"profiles": []HouseholdProfile{},
		})
		return
	}
	// Read before the user list is opened: asking for a second connection while holding one can
	// leave requests waiting for each other.
	var hasActiveKid int
	_ = s.db.ReadMain().QueryRowContext(
		r.Context(),
		"SELECT EXISTS(SELECT 1 FROM users WHERE LOWER(role) = 'kid' AND disabled = 0)",
	).Scan(&hasActiveKid)
	defaultGrace := s.auth.EffectiveGraceDays(r.Context(), -1)
	rows, err := s.db.ReadMain().QueryContext(
		r.Context(),
		"SELECT id, username, role, expires_at, grace_days, totp_enabled, pin_hash FROM users WHERE disabled = 0 ORDER BY id ASC",
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load household profiles")
		return
	}
	defer rows.Close()

	now := time.Now().UTC()
	profiles := []HouseholdProfile{}
	for rows.Next() {
		var p HouseholdProfile
		var expiresAt, pinHash string
		var graceDays, totpEnabled int
		if err := rows.Scan(&p.ID, &p.Username, &p.Role, &expiresAt, &graceDays, &totpEnabled, &pinHash); err != nil {
			continue
		}
		effGrace := defaultGrace
		if graceDays >= 0 {
			effGrace = graceDays
		}
		hardExp, _, _ := auth.EvaluateAccountExpiry(p.Role, expiresAt, effGrace, now)
		if hardExp {
			continue
		}
		hasPIN := strings.TrimSpace(pinHash) != ""
		mustHaveCredential := p.Role == "owner" || totpEnabled != 0 || (hasActiveKid != 0 && p.Role != "kid")
		p.HasPIN = hasPIN
		p.RequiresPIN = hasPIN || mustHaveCredential
		p.RequiresFullLogin = mustHaveCredential && !hasPIN
		profiles = append(profiles, p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enrolled": true,
		"profiles": profiles,
	})
}

func (s *Server) removeGuessedOwnerPIN(ctx context.Context, uid int64, uname, pinHash, tallyKey string) {
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET pin_hash = '' WHERE id = ? AND pin_hash = ?", uid, pinHash)
		return err
	}); err != nil {
		return
	}
	ownerPINFailures.reset(tallyKey)
	_, _ = s.events.Publish(ctx, "auth.owner_pin_removed", map[string]any{
		"username": uname,
		"reason":   "too_many_wrong_pins",
	}, "user", strconv.FormatInt(uid, 10))
}

func (s *Server) handleHouseholdSwitch(w http.ResponseWriter, r *http.Request) {
	if !s.hasValidHouseholdCookie(r) {
		writeError(w, http.StatusForbidden, "This browser is not enrolled for household profile switching")
		return
	}
	var body struct {
		UserID int64  `json:"user_id"`
		PIN    string `json:"pin"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.UserID <= 0 {
		writeError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}

	prefix := s.serverScopePrefix()
	ipBucket := prefix + "pin_ip:" + s.requestClientIPKey(r)
	userBucket := fmt.Sprintf("%spin_uid:%d", prefix, body.UserID)
	if allowed, waitSec := householdPINLimiter.acquire(ipBucket, userBucket); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(waitSec))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed PIN attempts. Try again in %d seconds.", waitSec))
		return
	}

	var uid int64
	var uname, role, expiresAt, pinHash string
	var disabled, graceDays, totpEnabled int
	err := s.db.Main.QueryRowContext(
		r.Context(),
		"SELECT id, username, role, disabled, expires_at, grace_days, totp_enabled, pin_hash FROM users WHERE id = ?",
		body.UserID,
	).Scan(&uid, &uname, &role, &disabled, &expiresAt, &graceDays, &totpEnabled, &pinHash)
	if err != nil || disabled != 0 {
		_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(body.PIN))
		writeError(w, http.StatusForbidden, "Profile is not available")
		return
	}

	hardExp, _, _ := auth.EvaluateAccountExpiry(role, expiresAt, s.auth.EffectiveGraceDays(r.Context(), graceDays), time.Now().UTC())
	if hardExp {
		_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(body.PIN))
		writeError(w, http.StatusForbidden, "Profile access has expired")
		return
	}

	if role != "owner" && s.isLockdownEnabled(r.Context()) {
		householdPINLimiter.forgive(ipBucket, userBucket)
		writeLockdownError(w)
		return
	}

	var hasActiveKid int
	_ = s.db.ReadMain().QueryRowContext(
		r.Context(),
		"SELECT EXISTS(SELECT 1 FROM users WHERE LOWER(role) = 'kid' AND disabled = 0)",
	).Scan(&hasActiveKid)

	if role == "owner" && totpEnabled != 0 {
		_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(body.PIN))
		householdPINLimiter.forgive(ipBucket, userBucket)
		writeError(w, http.StatusForbidden, "Owner accounts with two-factor authentication require full sign-in")
		return
	}

	hasPIN := strings.TrimSpace(pinHash) != ""
	if (role == "owner" || totpEnabled != 0 || (hasActiveKid != 0 && role != "kid")) && !hasPIN {
		_ = bcrypt.CompareHashAndPassword(supporterDummyBcryptHash, []byte(body.PIN))
		householdPINLimiter.forgive(ipBucket, userBucket)
		writeError(w, http.StatusForbidden, "Full password sign-in is required for this account; configure a household PIN first")
		return
	}

	if hasPIN {
		candidate := strings.TrimSpace(body.PIN)
		if candidate == "" || bcrypt.CompareHashAndPassword([]byte(pinHash), []byte(candidate)) != nil {
			if role == "owner" && candidate != "" && ownerPINFailures.add(userBucket) >= ownerPINMaxFailures {
				s.removeGuessedOwnerPIN(context.WithoutCancel(r.Context()), uid, uname, pinHash, userBucket)
			}
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"detail": "Invalid PIN",
				"code":   "invalid_pin",
			})
			return
		}
		ownerPINFailures.reset(userBucket)
		householdPINLimiter.forgiveIPAndResetUser(ipBucket, userBucket)
	} else {
		householdPINLimiter.forgive(ipBucket, userBucket)
	}

	token, err := s.auth.CreateSessionVia(r.Context(), uid, "pin")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	fullUser, err := s.auth.VerifySession(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify switched session")
		return
	}
	s.endReplacedSession(r)
	s.setSessionCookie(w, r, token)
	s.markHouseholdBrowser(w, r, fullUser)
	_, _ = s.events.Publish(r.Context(), "auth.household_switched", map[string]any{
		"user_id":  uid,
		"username": uname,
		"role":     role,
	}, "user", strconv.FormatInt(uid, 10))
	writeJSON(w, http.StatusOK, s.buildAuthMePayload(r.Context(), fullUser))
}
