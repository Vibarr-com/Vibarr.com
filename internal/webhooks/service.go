package webhooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

const (
	maxWebhookBodyBytes = 64 << 10 // 64 KiB cap on webhook response bodies
	maxDiscordContent   = 1900
	maxNtfyBodyBytes    = 4000 // ntfy treats bodies > 4096 bytes as attachments
	maxConcurrentHooks  = 4
	maxSanitizedErrLen  = 300
)

var (
	ErrEmptyPatch       = errors.New("no fields to update")
	errPermanent        = errors.New("permanent webhook error")
	slackEscaper        = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	nat64Prefix         = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalUsePrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	reservedV4Prefix    = netip.MustParsePrefix("240.0.0.0/4")
	ietfProtocolPrefix  = netip.MustParsePrefix("192.0.0.0/24")
	sixToFourPrefix     = netip.MustParsePrefix("2002::/16")
	awsIMDS6Addr        = netip.MustParseAddr("fd00:ec2::254")
	alibabaIMDS4Addr    = netip.MustParseAddr("100.100.100.200")
	azurePlatformAddr   = netip.MustParseAddr("168.63.129.16")
)

type Webhook struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"` // generic | discord | slack | telegram | ntfy | gotify | pushover | apprise | homeassistant | email
	URL        string   `json:"url"`
	HasSecret  bool     `json:"has_secret,omitempty"`
	Events     []string `json:"events"`
	Enabled    bool     `json:"enabled"`
	LastStatus int      `json:"last_status"`
	LastError  string   `json:"last_error"`
	LastSentAt string   `json:"last_sent_at"`
	CreatedAt  string   `json:"created_at"`
	storedURL  string
}

// RedactedURL masks embedded path tokens (Discord/Slack/Telegram/Home Assistant/Apprise),
// ntfy topics, everything after the first path segment of other webhooks, and secret query
// parameters (token, user, key, apikey, auth, secret) so raw secrets are never echoed back
// to the browser after save.
func RedactedURL(kind, rawURL string) string {
	if strings.EqualFold(strings.TrimSpace(kind), "email") {
		addr, err := ValidateEmailTarget(rawURL)
		if err != nil {
			return "••••••••"
		}
		at := strings.LastIndexByte(addr, '@')
		local, domain := addr[:at], addr[at+1:]
		if len(local) <= 1 {
			return "•••@" + domain
		}
		return local[:1] + "•••@" + domain
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "••••••••"
	}
	// Mask sensitive query parameters while preserving non-secret params like chat_id.
	if u.RawQuery != "" {
		q := u.Query()
		for k, vals := range q {
			switch {
			case len(k) >= 16 && strings.Join(vals, "") == "":
				q.Del(k)
				q.Set("••••••••", "")
			case secretQueryName(k) || longQueryValue(vals):
				q.Set(k, "••••••••")
			}
		}
		u.RawQuery = q.Encode()
	}
	// Mask path-embedded webhook tokens by provider format.
	segs := strings.Split(u.Path, "/")
	kind = strings.ToLower(strings.TrimSpace(kind))
	masked := false
	// Segments after the provider's route name are masked, apart from the public ids that follow it.
	maskAfter := func(marker string, keep int) {
		for i := range segs {
			if !strings.EqualFold(segs[i], marker) {
				continue
			}
			for j := i + 1; j < len(segs); j++ {
				if segs[j] == "" {
					continue
				}
				if keep > 0 {
					keep--
					continue
				}
				segs[j] = "••••••••"
				masked = true
			}
			return
		}
	}
	switch kind {
	case "discord":
		// /api/webhooks/<id>/<token>
		maskAfter("webhooks", 1)
	case "slack":
		// /services/T.../B.../<secret>
		maskAfter("services", 2)
	case "telegram":
		// /bot<TOKEN>/sendMessage
		for i := range segs {
			if strings.HasPrefix(strings.ToLower(segs[i]), "bot") && len(segs[i]) > 3 {
				segs[i] = "bot••••••••"
				masked = true
			}
		}
	case "homeassistant":
		// /api/webhook/<webhook_id>
		maskAfter("webhook", 0)
	case "apprise":
		// /notify/<key>
		maskAfter("notify", 0)
	}
	if !masked {
		// No known token position: only the leading route name stays readable. An ntfy path is the
		// private topic, and Gotify and Pushover keep their secrets in the query.
		first := true
		for i, seg := range segs {
			if seg == "" {
				continue
			}
			readable := (first && kind != "ntfy") || kind == "gotify" || kind == "pushover"
			if !readable || len(seg) >= 16 {
				segs[i] = "••••••••"
			}
			first = false
		}
	}
	u.Path = strings.Join(segs, "/")
	return u.String()
}

// secretQueryName reports whether a query parameter name looks like it carries a credential.
// It errs on the side of masking: the saved URL itself is never changed by it.
func secretQueryName(name string) bool {
	lk := strings.ToLower(name)
	if lk == "user" || lk == "code" {
		return true
	}
	for _, part := range []string{"token", "key", "secret", "auth", "pass", "pwd", "sig", "cred", "jwt", "bearer", "hmac"} {
		if strings.Contains(lk, part) {
			return true
		}
	}
	return false
}

// longQueryValue reports whether a query value is long enough to be a token under any name.
func longQueryValue(vals []string) bool {
	for _, v := range vals {
		if len(v) >= 16 {
			return true
		}
	}
	return false
}

// scrubURLSecrets masks, inside text that came back from the target, every part of the webhook
// URL that RedactedURL hides, so a reply that repeats the request cannot put it in last_error or logs.
func scrubURLSecrets(kind, rawURL, text string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || text == "" {
		return text
	}
	var secrets []string
	for name, vals := range u.Query() {
		if len(name) >= 16 && strings.Join(vals, "") == "" {
			secrets = append(secrets, name)
		} else if secretQueryName(name) || longQueryValue(vals) {
			secrets = append(secrets, vals...)
		}
	}
	if red, rerr := url.Parse(RedactedURL(kind, rawURL)); rerr == nil {
		rawSegs, redSegs := strings.Split(u.Path, "/"), strings.Split(red.Path, "/")
		if len(rawSegs) == len(redSegs) {
			for i := range rawSegs {
				if rawSegs[i] != redSegs[i] {
					secrets = append(secrets, rawSegs[i])
					if rest, ok := strings.CutPrefix(rawSegs[i], "bot"); ok {
						secrets = append(secrets, rest)
					}
				}
			}
		}
	}
	// Longest first, so a short segment cannot break up a longer token that contains it.
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range secrets {
		if len(secret) < 4 {
			continue
		}
		text = strings.ReplaceAll(text, secret, "••••••••")
		if esc := url.QueryEscape(secret); esc != secret {
			text = strings.ReplaceAll(text, esc, "••••••••")
		}
	}
	return text
}

// Redacted returns a copy of Webhook safe to return over HTTP APIs (write-only secret URL).
func (w Webhook) Redacted() Webhook {
	w.HasSecret = strings.TrimSpace(w.URL) != ""
	w.URL = RedactedURL(w.Kind, w.URL)
	return w
}

type AddInput struct {
	Name   string   `json:"name"`
	Kind   string   `json:"kind"`
	URL    string   `json:"url"`
	Events []string `json:"events"`
}

type PatchInput struct {
	Name    *string   `json:"name"`
	Kind    *string   `json:"kind"`
	URL     *string   `json:"url"`
	Events  *[]string `json:"events"`
	Enabled *bool     `json:"enabled"`
}

type hookBucket struct {
	tokens           float64
	lastAt           time.Time
	consecutiveFails int
	openUntil        time.Time
}

const (
	hookCircuitFailThreshold = 3
	hookCircuitBaseCooldown  = 60 * time.Second
	hookCircuitMaxCooldown   = 5 * time.Minute
)

func (s *Service) isHookCircuitOpen(hookID int64) (bool, time.Duration) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	b, ok := s.buckets[hookID]
	if !ok || b.openUntil.IsZero() {
		return false, 0
	}
	rem := time.Until(b.openUntil)
	if rem <= 0 {
		return false, 0
	}
	return true, rem
}

func (s *Service) recordHookCircuitResult(hookID int64, ok bool) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.buckets == nil {
		s.buckets = map[int64]*hookBucket{}
	}
	b, exists := s.buckets[hookID]
	if !exists {
		b = &hookBucket{tokens: 4, lastAt: time.Now()}
		s.buckets[hookID] = b
	}
	if ok {
		b.consecutiveFails = 0
		b.openUntil = time.Time{}
		return
	}
	b.consecutiveFails++
	if b.consecutiveFails >= hookCircuitFailThreshold {
		shift := min(b.consecutiveFails-hookCircuitFailThreshold, 3)
		cooldown := hookCircuitBaseCooldown << shift
		if cooldown > hookCircuitMaxCooldown {
			cooldown = hookCircuitMaxCooldown
		}
		b.openUntil = time.Now().Add(cooldown)
	}
}

func (s *Service) resetHookCircuit(hookID int64) {
	s.rateMu.Lock()
	if b, ok := s.buckets[hookID]; ok {
		b.consecutiveFails = 0
		b.openUntil = time.Time{}
	}
	s.rateMu.Unlock()
}

type Service struct {
	db          *db.Manager
	ledger      *movies.Service
	client      *http.Client
	rateMu      sync.Mutex
	buckets     map[int64]*hookBucket
	emailMu     sync.RWMutex
	emailSender func(ctx context.Context, to, subject, body string) error
}

// SetEmailSender wires the built-in SMTP sender used by "email" automation channels.
func (s *Service) SetEmailSender(fn func(ctx context.Context, to, subject, body string) error) {
	s.emailMu.Lock()
	s.emailSender = fn
	s.emailMu.Unlock()
}

func (s *Service) getEmailSender() func(ctx context.Context, to, subject, body string) error {
	s.emailMu.RLock()
	fn := s.emailSender
	s.emailMu.RUnlock()
	return fn
}

// waitHookRateLimit applies a lightweight per-hook token bucket (burst 4, refill 1 req/s)
// so import bursts pace cleanly instead of tripping Discord/Slack 429 rate limits.
func (s *Service) waitHookRateLimit(ctx context.Context, hookID int64) error {
	for {
		s.rateMu.Lock()
		if s.buckets == nil {
			s.buckets = map[int64]*hookBucket{}
		}
		b, ok := s.buckets[hookID]
		now := time.Now()
		if !ok {
			b = &hookBucket{tokens: 4, lastAt: now}
			s.buckets[hookID] = b
		} else {
			elapsed := now.Sub(b.lastAt).Seconds()
			if elapsed > 0 {
				b.tokens = min(4.0, b.tokens+elapsed*1.0)
				b.lastAt = now
			}
		}
		if b.tokens >= 1.0 {
			b.tokens -= 1.0
			s.rateMu.Unlock()
			return nil
		}
		wait := time.Duration((1.0-b.tokens)*1000) * time.Millisecond
		if wait < 50*time.Millisecond {
			wait = 50 * time.Millisecond
		}
		s.rateMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func normalizeKind(raw string) string {
	k, err := parseKind(raw)
	if err != nil {
		return "generic"
	}
	return k
}

func parseKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "generic", "json":
		return "generic", nil
	case "discord":
		return "discord", nil
	case "slack":
		return "slack", nil
	case "telegram":
		return "telegram", nil
	case "ntfy":
		return "ntfy", nil
	case "gotify":
		return "gotify", nil
	case "pushover":
		return "pushover", nil
	case "apprise":
		return "apprise", nil
	case "homeassistant", "home_assistant":
		return "homeassistant", nil
	case "email":
		return "email", nil
	default:
		return "", fmt.Errorf("unsupported notification kind %q", strings.TrimSpace(raw))
	}
}

// ValidateEmailTarget validates and normalizes a recipient email address for "email" channels.
func ValidateEmailTarget(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if len(s) >= 7 && strings.EqualFold(s[:7], "mailto:") {
		s = strings.TrimSpace(s[7:])
	}
	if s == "" {
		return "", errors.New("recipient email address is required")
	}
	if len(s) > 254 {
		return "", errors.New("recipient email address is too long")
	}
	if strings.ContainsRune(s, '•') {
		return "", errors.New("enter the full recipient email address without masked placeholder characters")
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\r' || b == '\n' || b == 0 || b < 0x20 || b == 0x7f || b == ' ' || b == '\t' {
			return "", errors.New("recipient email address contains invalid characters")
		}
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s {
		return "", errors.New("invalid recipient email address")
	}
	at := strings.LastIndexByte(addr.Address, '@')
	if at <= 0 || at >= len(addr.Address)-1 {
		return "", errors.New("invalid recipient email address")
	}
	domain := addr.Address[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", errors.New("invalid recipient email address")
	}
	return strings.ToLower(addr.Address), nil
}

func normalizeTarget(kind, raw string) string {
	if normalizeKind(kind) == "email" {
		if addr, err := ValidateEmailTarget(raw); err == nil {
			return addr
		}
		return strings.TrimSpace(raw)
	}
	return NormalizeWebhookURL(raw)
}

// SanitizeError scrubs any URL/token secrets from webhook delivery errors before returning them to callers.
func SanitizeError(err error) string {
	return sanitizeErr(err)
}

// TestResult captures live delivery timing, HTTP status, and human-friendly diagnostic detail.
type TestResult struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
	Detail    string `json:"detail"`
}

// ValidateURLForKind validates generic URL safety plus provider-specific path/parameter requirements.
func ValidateURLForKind(kind, rawURL string) (*url.URL, error) {
	k := normalizeKind(kind)
	if k == "email" {
		addr, err := ValidateEmailTarget(rawURL)
		if err != nil {
			return nil, err
		}
		return &url.URL{Scheme: "mailto", Opaque: addr}, nil
	}
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	lowHost := strings.ToLower(u.Hostname())
	lowPath := strings.ToLower(u.Path)
	if strings.Contains(rawURL, "<") || strings.Contains(rawURL, ">") {
		return nil, errors.New("replace placeholder tokens like <id> or <token> with real values")
	}
	switch k {
	case "discord":
		if (lowHost == "discord.com" || strings.HasSuffix(lowHost, ".discord.com") || lowHost == "discordapp.com" || strings.HasSuffix(lowHost, ".discordapp.com")) &&
			!strings.Contains(lowPath, "/api/webhooks/") {
			return nil, errors.New("Discord webhook URL must contain /api/webhooks/<id>/<token>")
		}
	case "slack":
		if lowHost == "hooks.slack.com" && !strings.Contains(lowPath, "/services/") {
			return nil, errors.New("Slack Incoming Webhook URL must contain /services/T.../B.../...")
		}
	case "apprise":
		if strings.Trim(u.Path, "/") == "" {
			return nil, errors.New("Apprise URL must include a notify path (e.g. http://apprise:8000/notify/vibarr)")
		}
	case "telegram":
		if lowHost == "api.telegram.org" && !strings.Contains(lowPath, "/bot") {
			return nil, errors.New("Telegram URL must be https://api.telegram.org/bot<TOKEN>/sendMessage?chat_id=<CHAT_ID>")
		}
		if strings.TrimSpace(u.Query().Get("chat_id")) == "" {
			return nil, errors.New("Telegram webhook URL requires ?chat_id=<CHAT_ID>")
		}
	case "ntfy":
		if strings.Trim(u.Path, "/") == "" {
			return nil, errors.New("ntfy URL must include a topic path (e.g. https://ntfy.sh/vibarr-alerts)")
		}
	case "gotify":
		if !strings.Contains(lowPath, "/message") {
			return nil, errors.New("Gotify URL must include /message (e.g. https://gotify.example/message?token=AbC...)")
		}
		if strings.TrimSpace(u.Query().Get("token")) == "" {
			return nil, errors.New("Gotify URL requires ?token=<APP_TOKEN> (e.g. https://gotify.example/message?token=AbC...)")
		}
	case "pushover":
		q := u.Query()
		if strings.TrimSpace(q.Get("token")) == "" || strings.TrimSpace(q.Get("user")) == "" {
			return nil, errors.New("Pushover URL requires ?token=<APP_TOKEN>&user=<USER_KEY>")
		}
	case "homeassistant":
		if !strings.Contains(lowPath, "/api/webhook/") {
			return nil, errors.New("Home Assistant webhook URL must contain /api/webhook/<webhook_id>")
		}
	}
	return u, nil
}

// sanitizeErr unwraps *url.Error so secret webhook URL tokens (e.g. Discord webhook path)
// never leak into logs, Live Logs Console, or webhooks.last_error.
func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	msg := strings.TrimSpace(err.Error())
	msg = strings.ReplaceAll(msg, errPermanent.Error()+": ", "")
	return truncateBytesUTF8(msg, maxSanitizedErrLen)
}

// NormalizeWebhookURL trims whitespace and auto-prefixes http:// for local/LAN/Docker hosts
// or https:// for public domains when the user omits a scheme (e.g. "gotify:80/message?token=abc"
// or "ntfy.sh/my-alerts"). Explicit non-http(s) schemes (ftp://, file://, javascript:) and
// relative paths (/path, //host) are left untouched so ValidateURL rejects them cleanly.
func NormalizeWebhookURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, "://") {
		return raw
	}
	authority := raw
	if idx := strings.IndexAny(authority, "/?#"); idx >= 0 {
		authority = authority[:idx]
	}
	if authority == "" {
		return raw
	}
	if colon := strings.IndexByte(authority, ':'); colon > 0 && !strings.HasPrefix(authority, "[") {
		portPart := authority[colon+1:]
		allDigits := len(portPart) > 0
		for i := 0; i < len(portPart); i++ {
			if portPart[i] < '0' || portPart[i] > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			return raw
		}
	}
	host := authority
	if h, _, err := net.SplitHostPort(authority); err == nil {
		host = h
	}
	lowHost := strings.ToLower(strings.Trim(host, "[]"))
	if lowHost == "localhost" || net.ParseIP(lowHost) != nil || !strings.Contains(lowHost, ".") ||
		strings.HasSuffix(lowHost, ".local") || strings.HasSuffix(lowHost, ".lan") ||
		strings.HasSuffix(lowHost, ".internal") || strings.HasSuffix(lowHost, ".home.arpa") {
		return "http://" + raw
	}
	return "https://" + raw
}

// ValidateURL verifies a webhook URL (http/https only, no userinfo, no fragment, valid host).
func ValidateURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("url is required")
	}
	if strings.ContainsAny(rawURL, " \t\r\n") {
		return nil, errors.New("url must not contain whitespace")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("url must be a valid http/https URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("url scheme must be http or https")
	}
	if u.User != nil {
		return nil, errors.New("url must not contain credentials/userinfo")
	}
	if u.Fragment != "" {
		return nil, errors.New("url must not contain a fragment")
	}
	if u.Host == "" || strings.TrimSpace(u.Hostname()) == "" {
		return nil, errors.New("url must include a host")
	}
	return u, nil
}

// CheckDialAddress rejects link-local (including cloud metadata 169.254.169.254 and AWS fd00:ec2::254),
// unspecified (0.0.0.0 / ::), and multicast addresses after DNS resolution (defeats DNS rebinding).
// Loopback and RFC1918 LAN addresses remain allowed so Home Assistant & local LAN webhooks work.
func CheckDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("invalid dial IP %q", host)
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return fmt.Errorf("%w: webhook dial blocked for scoped IPv6 address %s", errPermanent, addr.String())
	}
	if nat64LocalUsePrefix.Contains(addr) {
		return fmt.Errorf("%w: webhook dial blocked for local NAT64 address %s", errPermanent, addr.String())
	}
	if nat64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if embedded.IsLinkLocalUnicast() || embedded.IsLinkLocalMulticast() || embedded.IsMulticast() || embedded.IsUnspecified() ||
			embedded == alibabaIMDS4Addr || embedded == azurePlatformAddr || reservedV4Prefix.Contains(embedded) || ietfProtocolPrefix.Contains(embedded) {
			return fmt.Errorf("%w: webhook dial blocked for NAT64 forbidden address %s (%s)", errPermanent, addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		reservedV4Prefix.Contains(addr) || ietfProtocolPrefix.Contains(addr) || sixToFourPrefix.Contains(addr) {
		return fmt.Errorf("%w: webhook dial blocked for forbidden address %s", errPermanent, addr.String())
	}
	if addr == awsIMDS6Addr || addr == alibabaIMDS4Addr || addr == azurePlatformAddr {
		return fmt.Errorf("%w: webhook dial blocked for metadata address %s", errPermanent, addr.String())
	}
	return nil
}

func newHardenedClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return CheckDialAddress(address)
		},
	}
	return &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			DisableKeepAlives:      true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func NewService(dbm *db.Manager, ledger *movies.Service) *Service {
	return &Service{
		db:     dbm,
		ledger: ledger,
		client: newHardenedClient(),
	}
}

func parseEventsCSV(csv string) []string {
	out := []string{}
	for _, p := range strings.Split(csv, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		out = []string{"*"}
	}
	return out
}

const webhookSelectCols = "id, name, kind, url, events_csv, enabled, COALESCE(last_status, 0), COALESCE(last_error, ''), COALESCE(last_sent_at, ''), created_at"

func (s *Service) scanWebhook(sc interface{ Scan(...any) error }) (Webhook, error) {
	var w Webhook
	var csv string
	var en int
	if err := sc.Scan(&w.ID, &w.Name, &w.Kind, &w.URL, &csv, &en, &w.LastStatus, &w.LastError, &w.LastSentAt, &w.CreatedAt); err != nil {
		return Webhook{}, err
	}
	w.storedURL = w.URL
	w.URL = s.db.MustDecryptSecret("webhooks.url", w.URL)
	w.Enabled = en != 0
	w.Events = parseEventsCSV(csv)
	return w, nil
}

func (s *Service) List(ctx context.Context) ([]Webhook, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT "+webhookSelectCols+" FROM webhooks ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Webhook{}
	for rows.Next() {
		w, err := s.scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Service) Get(ctx context.Context, id int64) (Webhook, error) {
	row := s.db.Main.QueryRowContext(ctx, "SELECT "+webhookSelectCols+" FROM webhooks WHERE id = ?", id)
	return s.scanWebhook(row)
}

func (s *Service) Add(ctx context.Context, in AddInput) (Webhook, error) {
	name := strings.TrimSpace(in.Name)
	kind, err := parseKind(in.Kind)
	if err != nil {
		return Webhook{}, err
	}
	rawURL := normalizeTarget(kind, in.URL)
	if name == "" || rawURL == "" {
		return Webhook{}, errors.New("name and url are required")
	}
	if _, err := ValidateURLForKind(kind, rawURL); err != nil {
		return Webhook{}, err
	}
	evs, err := NormalizeEvents(in.Events)
	if err != nil {
		return Webhook{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	encURL := s.db.EncryptSecret("webhooks.url", rawURL)
	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			"INSERT INTO webhooks (name, kind, url, events_csv, enabled, last_status, last_error, last_sent_at, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 0, '', '', ?, ?) RETURNING id",
			name, kind, encURL, strings.Join(evs, ","), now, now,
		).Scan(&id)
	})
	if err != nil {
		return Webhook{}, err
	}
	return Webhook{ID: id, Name: name, Kind: kind, URL: rawURL, Events: evs, Enabled: true, CreatedAt: now, storedURL: encURL}, nil
}

func (s *Service) Patch(ctx context.Context, id int64, in PatchInput) (Webhook, error) {
	if in.Name == nil && in.Kind == nil && in.URL == nil && in.Events == nil && in.Enabled == nil {
		return Webhook{}, ErrEmptyPatch
	}

	var updated Webhook
	var resetCircuit bool
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		cur, err := s.scanWebhook(tx.QueryRowContext(ctx, "SELECT "+webhookSelectCols+" FROM webhooks WHERE id = ?", id))
		if err != nil {
			return err
		}

		name := cur.Name
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
			if name == "" {
				return errors.New("name cannot be empty")
			}
		}
		kind := cur.Kind
		kindChanged := false
		if in.Kind != nil {
			parsedKind, kerr := parseKind(*in.Kind)
			if kerr != nil {
				return kerr
			}
			if parsedKind != cur.Kind {
				kind = parsedKind
				kindChanged = true
			}
		}
		rawURL := cur.URL
		urlChanged := false
		if in.URL != nil {
			cand := strings.TrimSpace(*in.URL)
			if cand == "" {
				return errors.New("url is required")
			}
			// Treat an unchanged masked URL echoed back by the client as "keep the saved secret URL".
			if cand != cur.URL && cand != RedactedURL(cur.Kind, cur.URL) {
				if strings.Contains(cand, "•••") || strings.Contains(strings.ToUpper(cand), "%E2%80%A2") {
					return errors.New("enter the full replacement URL without masked placeholder characters")
				}
				rawURL = normalizeTarget(kind, cand)
				urlChanged = true
			}
		}
		if kindChanged && !urlChanged {
			return errors.New("changing the webhook type requires re-entering the full webhook URL")
		}
		if urlChanged || kindChanged {
			if _, err := ValidateURLForKind(kind, rawURL); err != nil {
				return err
			}
		}
		evs := cur.Events
		if in.Events != nil {
			if len(*in.Events) == 0 {
				return errors.New("select at least one event or '*' for all events")
			}
			norm, err := NormalizeEvents(*in.Events)
			if err != nil {
				return err
			}
			evs = norm
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		enInt := 0
		if enabled {
			enInt = 1
		}

		lastStatus, lastErr, lastSent := cur.LastStatus, cur.LastError, cur.LastSentAt
		if urlChanged || kindChanged {
			lastStatus, lastErr, lastSent = 0, "", ""
			resetCircuit = true
		}
		if in.Enabled != nil && *in.Enabled && !cur.Enabled {
			resetCircuit = true
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)

		// An unchanged URL keeps its stored value as is, so a URL the vault cannot read is never
		// replaced by an empty one just because another field was edited.
		var encURL any
		if urlChanged {
			encURL = s.db.EncryptSecret("webhooks.url", rawURL)
		}
		row := tx.QueryRowContext(
			ctx,
			"UPDATE webhooks SET name = ?, kind = ?, url = COALESCE(?, url), events_csv = ?, enabled = ?, last_status = ?, last_error = ?, last_sent_at = ?, updated_at = ? WHERE id = ? RETURNING "+webhookSelectCols,
			name, kind, encURL, strings.Join(evs, ","), enInt, lastStatus, lastErr, lastSent, now, id,
		)
		var serr error
		updated, serr = s.scanWebhook(row)
		return serr
	})
	if err == nil && resetCircuit {
		s.resetHookCircuit(id)
	}
	return updated, err
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM webhooks WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err == nil {
		s.rateMu.Lock()
		delete(s.buckets, id)
		s.rateMu.Unlock()
	}
	return err
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

// truncateBytesUTF8 caps s at maxBytes octets (including a trailing "…") without splitting a rune.
func truncateBytesUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const ell = "…"
	cut := maxBytes - len(ell)
	if cut <= 0 {
		return ""
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ell
}

var (
	telegramHTMLEscaper       = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	telegramMarkdownV2Escaper = strings.NewReplacer(
		`\`, `\\`, "_", `\_`, "*", `\*`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "~", `\~`,
		"`", "\\`", ">", `\>`, "#", `\#`, "+", `\+`, "-", `\-`, "=", `\=`, "|", `\|`,
		"{", `\{`, "}", `\}`, ".", `\.`, "!", `\!`,
	)
	telegramMarkdownEscaper = strings.NewReplacer("_", `\_`, "*", `\*`, "`", "\\`", "[", `\[`)
)

// escapeTelegramText escapes plain text for the Bot API parse_mode configured on the webhook URL.
func escapeTelegramText(parseMode, text string) string {
	switch strings.ToLower(strings.TrimSpace(parseMode)) {
	case "html":
		return telegramHTMLEscaper.Replace(text)
	case "markdownv2":
		return telegramMarkdownV2Escaper.Replace(text)
	case "markdown":
		return telegramMarkdownEscaper.Replace(text)
	default:
		return text
	}
}

func strField(data map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := data[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

func summarizeEvent(eventType string, data map[string]any) (title, body string, highPriority bool) {
	switch eventType {
	case "download.imported":
		path := strField(data, "final_path", "release_title")
		method := strField(data, "method")
		if eps := strField(data, "episodes_imported"); eps != "" && eps != "0" {
			return "Vibarr · Season Pack Imported", fmt.Sprintf("Imported %s episodes (%s) → %s", eps, method, path), false
		}
		if subs := strField(data, "subtitles_imported"); subs != "" && subs != "0" {
			return "Vibarr · Media Imported", fmt.Sprintf("Imported %s (%s · %s subtitles)", path, method, subs), false
		}
		return "Vibarr · Media Imported", fmt.Sprintf("Imported %s (%s)", path, method), false
	case "download.partially_imported":
		path := strField(data, "final_path", "id")
		left := strField(data, "left_behind")
		note := strField(data, "note")
		if note != "" {
			return "Vibarr · Media Partially Imported", note, false
		}
		return "Vibarr · Media Partially Imported", fmt.Sprintf("Imported %s (%s video file(s) left in download folder)", path, left), false
	case "download.import_failed":
		rel := strField(data, "release_title", "id")
		reason := strField(data, "reason")
		return "Vibarr · Import Failed", fmt.Sprintf("%s — %s", rel, reason), true
	case "download.grabbed":
		rel := strField(data, "release_title", "release")
		client := strField(data, "client", "client_name")
		if client != "" {
			return "Vibarr · Release Grabbed", fmt.Sprintf("Sent %s to %s", rel, client), false
		}
		return "Vibarr · Release Grabbed", fmt.Sprintf("Grabbed %s", rel), false
	case "download.push_failed":
		rel := strField(data, "release_title")
		proto := strField(data, "protocol")
		return "Vibarr · Client Push Failed", fmt.Sprintf("No %s client accepted %s", proto, rel), true
	case "swaparr.swapped":
		n := strField(data, "swapped")
		return "Vibarr · Queue Guard Swapped", fmt.Sprintf("Removed and blocklisted %s stalled download(s)", n), false
	case "vpn.kill_switch_blocked":
		rel := strField(data, "release", "release_title")
		reason := strField(data, "reason", "status")
		return "Vibarr · VPN Kill-Switch Engaged", fmt.Sprintf("Blocked torrent %s (%s)", rel, reason), true
	case "vpn.kill_switch_bypassed_fail_open":
		rel := strField(data, "release", "release_title")
		reason := strField(data, "reason")
		return "Vibarr · VPN Fail-Open Bypass", fmt.Sprintf("Allowed torrent %s while Gluetun was unreachable (%s)", rel, reason), true
	case "vpn.recovered":
		ip := strField(data, "public_ip")
		country := strField(data, "country")
		if ip != "" && country != "" {
			return "Vibarr · VPN Tunnel Recovered", fmt.Sprintf("VPN reconnected (%s · %s)", ip, country), false
		}
		return "Vibarr · VPN Tunnel Recovered", "VPN tunnel reconnected cleanly", false
	case "vpn.port_synced":
		client := strField(data, "client")
		port := strField(data, "port")
		return "Vibarr · VPN Port Synced", fmt.Sprintf("Synced forwarded port %s to %s", port, client), false
	case "request.created":
		t := strField(data, "title")
		by := strField(data, "requested_by", "username")
		return "Vibarr · New Request", fmt.Sprintf("%s requested by %s", t, by), false
	case "request.approved":
		t := strField(data, "title")
		return "Vibarr · Request Approved", fmt.Sprintf("Approved: %s", t), false
	case "request.denied":
		t := strField(data, "title")
		return "Vibarr · Request Denied", fmt.Sprintf("Denied: %s", t), false
	case "media.transcode_completed":
		src := strField(data, "source", "rel_path")
		preset := strField(data, "preset")
		return "Vibarr · Transcode Finished", fmt.Sprintf("Converted %s (%s)", src, preset), false
	case "media.transcode_failed":
		src := strField(data, "source", "rel_path")
		errMsg := strField(data, "error", "reason")
		return "Vibarr · Transcode Failed", fmt.Sprintf("%s — %s", src, errMsg), true
	case "system.low_disk_brake":
		free := strField(data, "free_gb")
		floor := strField(data, "floor_gb")
		trig := strField(data, "trigger")
		if trig != "" {
			return "Vibarr · Low-Disk Safety Brake", fmt.Sprintf("Downloads paused (%s volume: %s GB free < %s GB floor)", trig, free, floor), true
		}
		return "Vibarr · Low-Disk Safety Brake", fmt.Sprintf("Downloads paused (%s GB free < %s GB floor)", free, floor), true
	case "system.low_disk_cleared":
		free := strField(data, "free_gb")
		return "Vibarr · Disk Space Recovered", fmt.Sprintf("Low-disk safety brake released (%s GB free)", free), false
	case "system.backup_created":
		fn := strField(data, "filename")
		return "Vibarr · Backup Created", fmt.Sprintf("Verified SQLite snapshot saved: %s", fn), false
	case "movie.added":
		t := strField(data, "title", "name")
		if t == "" {
			summary, _ := json.Marshal(data)
			return "Vibarr · Movie Added", truncateRunes(string(summary), 1600), false
		}
		if yr := strField(data, "year"); yr != "" && yr != "0" {
			return "Vibarr · Movie Added", fmt.Sprintf("Added %s (%s) to Movie Hunt", t, yr), false
		}
		return "Vibarr · Movie Added", fmt.Sprintf("Added %s to Movie Hunt", t), false
	case "movie.slot_deleted":
		lbl := strField(data, "label", "slot_id")
		return "Vibarr · Quality Slot Removed", fmt.Sprintf("Removed quality slot %s", lbl), false
	case "tv.added":
		t := strField(data, "title", "name")
		return "Vibarr · Series Added", fmt.Sprintf("Added %s to TV Hunt", t), false
	case "title.monitored":
		t := strField(data, "title", "id")
		st := strField(data, "monitored")
		return "Vibarr · Monitoring Updated", fmt.Sprintf("Updated monitoring for %s (%s)", t, st), false
	case "title.pinned":
		t := strField(data, "title", "id")
		st := strField(data, "pinned")
		return "Vibarr · Title Pin Updated", fmt.Sprintf("Updated cleanup pin for %s (%s)", t, st), false
	case "bridge.imported":
		app := strField(data, "app")
		imp := strField(data, "imported")
		return "Vibarr · Migration Imported", fmt.Sprintf("Imported %s item(s) from %s", imp, app), false
	case "event.grabbed":
		rel := strField(data, "release_title", "title")
		return "Vibarr · Sports Event Grabbed", fmt.Sprintf("Grabbed %s", rel), false
	case "channel.archived":
		ch := strField(data, "channel", "title", "handle")
		return "Vibarr · Channel Archived", fmt.Sprintf("Archived latest videos for %s", ch), false
	case "cleanup.applied":
		n := strField(data, "deleted", "removed", "count")
		freed := strField(data, "freed_gb")
		if freed != "" {
			return "Vibarr · Storage Cleanup Applied", fmt.Sprintf("Cleaned %s file(s), freed %s GB", n, freed), false
		}
		return "Vibarr · Storage Cleanup Applied", fmt.Sprintf("Cleaned %s expired file(s)", n), false
	case "system.backup_failed":
		return "Vibarr · Backup Failed", "The scheduled database backup could not be created. Open the scheduled tasks in Vibarr to see why.", true
	case "system.db_integrity_failed":
		return "Vibarr · Database Damaged", fmt.Sprintf("The daily check found damage in %s. Keep your existing backups and restore one soon.", strField(data, "database")), true
	case "system.backup_restored":
		return "Vibarr · Backup Restored", "Database restored cleanly from encrypted backup.", true
	case "system.db_recovered":
		if from := strField(data, "main_restored_from"); from != "" {
			return "Vibarr · Database Auto-Recovered", fmt.Sprintf("Quarantined corrupt main.db and automatically restored verified backup: %s", from), true
		}
		return "Vibarr · Database Auto-Recovered", "Quarantined corrupt database file and recovered cleanly on startup.", true
	default:
		summary, _ := json.Marshal(data)
		return "Vibarr · " + eventType, truncateRunes(string(summary), 1600), false
	}
}

var discordEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`,
	"[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`, "#", `\#`,
)

// escapeDiscordText keeps names literal in Discord (underscores would turn into italics and
// "[text](url)" into a masked link). A plain link is left as it is so it stays clickable.
func escapeDiscordText(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		end := strings.IndexAny(s, " \t\r\n")
		word, sep := s, ""
		if end >= 0 {
			word, sep = s[:end], s[end:end+1]
			s = s[end+1:]
		} else {
			s = ""
		}
		if plainLinkWord(word) {
			b.WriteString(word)
		} else {
			b.WriteString(discordEscaper.Replace(word))
		}
		b.WriteString(sep)
	}
	return b.String()
}

// plainLinkWord reports whether word is a bare link made of visible ASCII only. Anything else is
// escaped: Discord ends a link at any Unicode space, and a masked link could follow it.
func plainLinkWord(word string) bool {
	low := strings.ToLower(word)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return false
	}
	for _, r := range word {
		if r <= ' ' || r > '~' || r == '<' {
			return false
		}
	}
	return true
}

// escapeDiscordLimited escapes s and cuts it to maxRunes without splitting an escape pair.
func escapeDiscordLimited(s string, maxRunes int) string {
	esc := escapeDiscordText(s)
	if utf8.RuneCountInString(esc) <= maxRunes {
		return esc
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	for len(runes) > 0 {
		esc = escapeDiscordText(string(runes))
		over := utf8.RuneCountInString(esc) - (maxRunes - 1)
		if over <= 0 {
			break
		}
		runes = runes[:max(len(runes)-over, 0)]
	}
	if len(runes) == 0 {
		return "…"
	}
	return esc + "…"
}

func formatDiscordMessage(eventType string, data map[string]any) string {
	title, body, _ := summarizeEvent(eventType, data)
	head := "**" + escapeDiscordLimited(title, 200) + "**\n"
	return head + escapeDiscordLimited(body, maxDiscordContent-utf8.RuneCountInString(head))
}

func formatPlainTextMessage(eventType string, data map[string]any) string {
	title, body, _ := summarizeEvent(eventType, data)
	return truncateRunes(fmt.Sprintf("%s\n%s", title, body), 1800)
}

func stripHeaderControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func buildDeliveryRequest(ctx context.Context, kind, rawURL, eventType string, data map[string]any, isTest bool) (*http.Request, error) {
	k := normalizeKind(kind)
	title, summaryBody, highPriority := summarizeEvent(eventType, data)
	plain := formatPlainTextMessage(eventType, data)
	if isTest {
		title = "Vibarr Notification Test"
		summaryBody = "Vibarr notification connection verified!"
		plain = "Vibarr notification connection verified!"
		highPriority = false
	}

	var body []byte
	contentType := "application/json"
	targetURL := rawURL
	extraHeaders := map[string]string{}

	switch k {
	case "discord":
		txt := formatDiscordMessage(eventType, data)
		if isTest {
			txt = "**Vibarr** — notification connection verified!"
		}
		body, _ = json.Marshal(map[string]any{
			"content":          txt,
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
	case "slack":
		escTitle := slackEscaper.Replace(title)
		escBody := slackEscaper.Replace(summaryBody)
		txt := truncateRunes(fmt.Sprintf("*%s*\n%s", escTitle, escBody), 1800)
		if isTest {
			txt = "*Vibarr* — Slack notification connection verified!"
		}
		body, _ = json.Marshal(map[string]string{"text": txt})
	case "telegram":
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		// Telegram's 4096 limit counts the text after entity parsing, so truncate first and escape
		// afterwards for whichever parse_mode the owner put on the URL (titles like "Tom & Jerry" or
		// "S01_E02" would otherwise make Telegram reject the whole message with HTTP 400).
		payload := map[string]any{
			"chat_id": q.Get("chat_id"),
			"text":    escapeTelegramText(q.Get("parse_mode"), truncateRunes(plain, 4096)),
		}
		for paramKey, vals := range q {
			if paramKey == "chat_id" || paramKey == "text" || len(vals) == 0 {
				continue
			}
			v := strings.TrimSpace(vals[0])
			switch paramKey {
			case "disable_notification", "protect_content", "disable_web_page_preview":
				if b, berr := strconv.ParseBool(v); berr == nil {
					payload[paramKey] = b
					continue
				}
			}
			payload[paramKey] = vals[0]
		}
		u.RawQuery = ""
		targetURL = u.String()
		body, _ = json.Marshal(payload)
	case "ntfy":
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		if tok := stripHeaderControlChars(q.Get("token")); tok != "" {
			extraHeaders["Authorization"] = "Bearer " + tok
			q.Del("token")
		}
		customTags := stripHeaderControlChars(q.Get("tags"))
		if customTags != "" {
			q.Del("tags")
		}
		customPrio := stripHeaderControlChars(q.Get("priority"))
		if customPrio != "" {
			q.Del("priority")
		}
		u.RawQuery = q.Encode()
		targetURL = u.String()

		contentType = "text/plain; charset=utf-8"
		// ntfy turns bodies over 4096 bytes into file attachments (or rejects them when attachments
		// are disabled), so keep the message under that on a UTF-8 boundary.
		body = []byte(truncateBytesUTF8(summaryBody, maxNtfyBodyBytes))
		cleanTitle := strings.NewReplacer("\r", " ", "\n", " ").Replace(title)
		extraHeaders["Title"] = mime.QEncoding.Encode("utf-8", cleanTitle)
		extraHeaders["Tags"] = "tv,clapper"
		if highPriority {
			extraHeaders["Priority"] = "high"
			extraHeaders["Tags"] = "warning,rotating_light"
		}
		if customTags != "" {
			extraHeaders["Tags"] = customTags
		}
		if customPrio != "" {
			extraHeaders["Priority"] = customPrio
		}
	case "gotify":
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		if tok := stripHeaderControlChars(q.Get("token")); tok != "" {
			// Pass Gotify app token in X-Gotify-Key header so it does not leak into proxy access logs.
			extraHeaders["X-Gotify-Key"] = tok
			q.Del("token")
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
		prio := 5
		if highPriority {
			prio = 8
		}
		body, _ = json.Marshal(map[string]any{
			"title":    title,
			"message":  summaryBody,
			"priority": prio,
		})
	case "pushover":
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		tok := q.Get("token")
		usr := q.Get("user")
		device := strings.TrimSpace(q.Get("device"))
		sound := strings.TrimSpace(q.Get("sound"))
		customPrio := strings.TrimSpace(q.Get("priority"))
		u.RawQuery = ""
		targetURL = u.String()
		prio := 0
		if highPriority {
			prio = 1
		}
		if customPrio != "" {
			if p, perr := strconv.Atoi(customPrio); perr == nil && p >= -2 && p <= 1 {
				prio = p
			}
		}
		poPayload := map[string]any{
			"token":    tok,
			"user":     usr,
			"title":    truncateRunes(title, 250),
			"message":  truncateRunes(summaryBody, 1024),
			"priority": prio,
		}
		if device != "" {
			poPayload["device"] = device
		}
		if sound != "" {
			poPayload["sound"] = sound
		}
		body, _ = json.Marshal(poPayload)
	case "apprise":
		msgType := "info"
		if highPriority {
			msgType = "failure"
		}
		body, _ = json.Marshal(map[string]any{
			"title": title,
			"body":  summaryBody,
			"type":  msgType,
		})
	default:
		if isTest {
			body, _ = json.Marshal(map[string]any{"app": "Vibarr", "event": "webhook.test", "message": "Connection verified"})
		} else {
			body, _ = json.Marshal(map[string]any{"app": "Vibarr", "event": eventType, "data": data, "ts": time.Now().UTC().Format(time.RFC3339)})
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New(sanitizeErr(err))
	}
	req.Header.Set("Content-Type", contentType)
	for hk, hv := range extraHeaders {
		req.Header.Set(hk, hv)
	}
	return req, nil
}

// plainNetworkError turns the common connection failures into a sentence an owner can act on,
// without the resolved address. Anything it does not recognise is returned unchanged.
func plainNetworkError(msg string) string {
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "blocked for"):
		return msg
	case strings.Contains(low, "no such host"), strings.Contains(low, "server misbehaving"):
		return "That host name could not be found. Check the address for typos."
	case strings.Contains(low, "connection refused"):
		return "Nothing answered at that address and port. Check the port and that the service is running."
	case strings.Contains(low, "x509"), strings.Contains(low, "certificate"):
		return "The server's security certificate was not accepted (self-signed, expired or for another name). Use a trusted certificate, or the service's http:// address on your own network."
	case strings.Contains(low, "http response to https client"), strings.Contains(low, "does not look like a tls handshake"):
		return "That address does not use HTTPS. Try http:// instead of https://."
	case strings.Contains(low, "deadline exceeded"), strings.Contains(low, "timeout"), strings.Contains(low, "timed out"):
		return "The server did not answer in time. Check the address, or try again later."
	case strings.Contains(low, "no route to host"), strings.Contains(low, "network is unreachable"), strings.Contains(low, "host is down"):
		return "That address could not be reached from this server."
	case strings.Contains(low, "connection reset"), strings.Contains(low, "broken pipe"), strings.HasSuffix(low, "eof"):
		return "The server closed the connection without answering."
	default:
		return msg
	}
}

func humanizeWebhookStatus(kind string, code int) string {
	switch code {
	case http.StatusUnauthorized:
		return fmt.Sprintf("HTTP 401 — check your %s token/credentials", kind)
	case http.StatusForbidden:
		return fmt.Sprintf("HTTP 403 — %s rejected access (check webhook permissions)", kind)
	case http.StatusNotFound:
		return fmt.Sprintf("HTTP 404 — %s webhook URL not found (was it deleted?)", kind)
	case http.StatusTooManyRequests:
		return fmt.Sprintf("HTTP 429 — %s rate-limited this request; retry in a few seconds", kind)
	default:
		return fmt.Sprintf("webhook returned HTTP %d", code)
	}
}

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	// Support both integer seconds ("2") and fractional seconds ("1.5", as sent by Discord 429s).
	if secs, err := strconv.ParseFloat(val, 64); err == nil && secs > 0 {
		if secs > 10 {
			return 10 * time.Second
		}
		return time.Duration(secs * float64(time.Second))
	}
	if when, err := http.ParseTime(val); err == nil {
		d := time.Until(when)
		if d <= 0 {
			return 0
		}
		if d > 10*time.Second {
			return 10 * time.Second
		}
		return d
	}
	return 0
}

// extractProviderError pulls a short, safe diagnostic reason from JSON error replies returned by
// Telegram (description), Pushover (errors[0]), Gotify (errorDescription/error), Discord/ntfy (message/error).
// Secrets are masked in the decoded reason, so a path part named like a JSON field cannot hide it.
func extractProviderError(kind, rawURL string, raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var obj struct {
		Description      string   `json:"description"`
		ErrorDescription string   `json:"errorDescription"`
		Message          string   `json:"message"`
		Error            string   `json:"error"`
		Errors           []string `json:"errors"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return ""
	}
	for _, cand := range []string{obj.Description, obj.ErrorDescription, obj.Message, obj.Error} {
		if s := strings.TrimSpace(scrubURLSecrets(kind, rawURL, cand)); s != "" {
			return truncateRunes(strings.NewReplacer("\r", " ", "\n", " ").Replace(s), 160)
		}
	}
	if len(obj.Errors) > 0 {
		if s := strings.TrimSpace(scrubURLSecrets(kind, rawURL, obj.Errors[0])); s != "" {
			return truncateRunes(strings.NewReplacer("\r", " ", "\n", " ").Replace(s), 160)
		}
	}
	return ""
}

// extractRetryAfterFromBody parses provider JSON 429 retry hints when the HTTP Retry-After header
// is omitted (e.g. Telegram {"parameters":{"retry_after":3}} or Discord {"retry_after":1.5}).
func extractRetryAfterFromBody(raw []byte) time.Duration {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return 0
	}
	var obj struct {
		RetryAfter float64 `json:"retry_after"`
		Parameters struct {
			RetryAfter float64 `json:"retry_after"`
		} `json:"parameters"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return 0
	}
	secs := obj.RetryAfter
	if secs <= 0 {
		secs = obj.Parameters.RetryAfter
	}
	if secs <= 0 {
		return 0
	}
	if secs > 10 {
		return 10 * time.Second
	}
	return time.Duration(secs * float64(time.Second))
}

func (s *Service) deliver(ctx context.Context, kind, rawURL, eventType string, data map[string]any, isTest bool) (int, int64, time.Duration, error) {
	if normalizeKind(kind) == "email" {
		addr, err := ValidateEmailTarget(rawURL)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("%w: %s", errPermanent, err.Error())
		}
		sender := s.getEmailSender()
		if sender == nil {
			return 0, 0, 0, fmt.Errorf("%w: Built-in Email (SMTP) delivery is unavailable", errPermanent)
		}
		title, summaryBody, _ := summarizeEvent(eventType, data)
		if isTest {
			title = "Notification Test"
			summaryBody = "Vibarr email notification connection verified!"
		}
		cleanTitle := strings.TrimSpace(strings.TrimPrefix(title, "Vibarr ·"))
		if cleanTitle == "" {
			cleanTitle = title
		}
		subject := "[Vibarr] " + cleanTitle
		start := time.Now()
		sendErr := sender(ctx, addr, subject, summaryBody)
		latency := time.Since(start).Milliseconds()
		if sendErr != nil {
			return 0, latency, 0, fmt.Errorf("%w: %s", errPermanent, sanitizeErr(sendErr))
		}
		return http.StatusOK, latency, 0, nil
	}
	if _, err := ValidateURLForKind(kind, rawURL); err != nil {
		return 0, 0, 0, fmt.Errorf("%w: %s", errPermanent, err.Error())
	}
	req, err := buildDeliveryRequest(ctx, kind, rawURL, eventType, data, isTest)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%w: %s", errPermanent, err.Error())
	}
	start := time.Now()
	resp, err := s.client.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		if errors.Is(err, errPermanent) {
			return 0, latency, 0, fmt.Errorf("%w: %s", errPermanent, sanitizeErr(err))
		}
		return 0, latency, 0, errors.New(plainNetworkError(sanitizeErr(err)))
	}
	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	if retryAfter == 0 {
		retryAfter = parseRetryAfter(resp.Header.Get("X-RateLimit-Reset-After"))
	}
	var errSnippet []byte
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errSnippet, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxWebhookBodyBytes))
	_ = resp.Body.Close()

	if retryAfter == 0 && resp.StatusCode == http.StatusTooManyRequests {
		retryAfter = extractRetryAfterFromBody(errSnippet)
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, latency, 0, fmt.Errorf("webhook refused HTTP redirect (%d) — use the direct https:// URL", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		baseMsg := humanizeWebhookStatus(normalizeKind(kind), resp.StatusCode)
		if detail := extractProviderError(kind, rawURL, errSnippet); detail != "" {
			baseMsg = baseMsg + " (" + detail + ")"
		}
		return resp.StatusCode, latency, retryAfter, errors.New(baseMsg)
	}
	return resp.StatusCode, latency, 0, nil
}

// TestDraft tests an unsaved notification provider URL before saving it.
func (s *Service) TestDraft(ctx context.Context, kind, rawURL string) (TestResult, error) {
	k, err := parseKind(kind)
	if err != nil {
		return TestResult{OK: false, Detail: err.Error()}, err
	}
	rawURL = normalizeTarget(k, rawURL)
	u, err := ValidateURLForKind(k, rawURL)
	if err != nil {
		return TestResult{OK: false, Detail: err.Error()}, err
	}
	if s.ledger != nil && u.Host != "" {
		_ = s.ledger.RecordOutboundHost(ctx, u.Host, "Webhook pre-save test ("+k+")")
	}
	code, latency, _, postErr := s.deliver(ctx, k, rawURL, "webhook.test", nil, true)
	if postErr != nil {
		return TestResult{OK: false, Status: code, LatencyMS: latency, Detail: sanitizeErr(postErr)}, postErr
	}
	detail := fmt.Sprintf("Delivered (HTTP %d · %d ms)", code, latency)
	if k == "email" {
		detail = fmt.Sprintf("Email sent (%d ms)", latency)
	}
	return TestResult{
		OK:        true,
		Status:    code,
		LatencyMS: latency,
		Detail:    detail,
	}, nil
}

func (s *Service) recordDelivery(ctx context.Context, id int64, expectedStoredURL, expectedKind string, status int, deliveryErr error) bool {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	errText := sanitizeErr(deliveryErr)
	now := time.Now().UTC().Format(time.RFC3339)
	updated := false
	_ = s.db.WriteMain(writeCtx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if expectedStoredURL != "" && expectedKind != "" {
			res, err = tx.ExecContext(
				writeCtx,
				"UPDATE webhooks SET last_status = ?, last_error = ?, last_sent_at = ? WHERE id = ? AND url = ? AND kind = ?",
				status, errText, now, id, expectedStoredURL, expectedKind,
			)
		} else if expectedStoredURL != "" {
			res, err = tx.ExecContext(
				writeCtx,
				"UPDATE webhooks SET last_status = ?, last_error = ?, last_sent_at = ? WHERE id = ? AND url = ?",
				status, errText, now, id, expectedStoredURL,
			)
		} else {
			res, err = tx.ExecContext(
				writeCtx,
				"UPDATE webhooks SET last_status = ?, last_error = ?, last_sent_at = ? WHERE id = ?",
				status, errText, now, id,
			)
		}
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		updated = n > 0
		return nil
	})
	return updated
}

func (s *Service) Test(ctx context.Context, id int64) error {
	_, err := s.TestWithResult(ctx, id)
	return err
}

func (s *Service) TestWithResult(ctx context.Context, id int64) (TestResult, error) {
	var kind, storedURL, name string
	err := s.db.Main.QueryRowContext(ctx, "SELECT name, kind, url FROM webhooks WHERE id = ?", id).Scan(&name, &kind, &storedURL)
	if err != nil {
		return TestResult{}, err
	}
	rawURL := s.db.MustDecryptSecret("webhooks.url", storedURL)
	u, err := ValidateURLForKind(kind, rawURL)
	if err != nil {
		s.recordDelivery(ctx, id, storedURL, kind, 0, err)
		return TestResult{OK: false, Detail: sanitizeErr(err)}, err
	}
	if s.ledger != nil && u.Host != "" {
		_ = s.ledger.RecordOutboundHost(ctx, u.Host, "Webhook test ("+name+")")
	}
	code, latency, _, postErr := s.deliver(ctx, kind, rawURL, "webhook.test", nil, true)
	s.recordDelivery(ctx, id, storedURL, kind, code, postErr)
	if postErr != nil {
		hostLabel := u.Host
		if hostLabel == "" {
			hostLabel = normalizeKind(kind)
		}
		slog.Warn("webhook test failed", "name", name, "host", hostLabel, "status", code, "error", sanitizeErr(postErr))
		return TestResult{OK: false, Status: code, LatencyMS: latency, Detail: sanitizeErr(postErr)}, postErr
	}
	s.resetHookCircuit(id)
	detail := fmt.Sprintf("Delivered (HTTP %d · %d ms)", code, latency)
	if normalizeKind(kind) == "email" {
		detail = fmt.Sprintf("Email sent (%d ms)", latency)
	}
	return TestResult{
		OK:        true,
		Status:    code,
		LatencyMS: latency,
		Detail:    detail,
	}, nil
}

func (s *Service) deliverWithRetry(ctx context.Context, kind, rawURL, eventType string, data map[string]any) (int, error) {
	backoffs := []time.Duration{1 * time.Second, 3 * time.Second}
	attemptTimeout := 6 * time.Second
	if normalizeKind(kind) == "email" {
		attemptTimeout = 16 * time.Second
	}
	var code int
	var postErr error
	var retryAfter time.Duration
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		hookCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		code, _, retryAfter, postErr = s.deliver(hookCtx, kind, rawURL, eventType, data, false)
		cancel()
		if postErr == nil {
			return code, nil
		}
		if errors.Is(postErr, errPermanent) {
			return code, postErr
		}
		retryable := code == 0 || code == http.StatusTooManyRequests || code >= 500
		if !retryable || attempt == len(backoffs) {
			return code, postErr
		}
		wait := backoffs[attempt]
		if code == http.StatusTooManyRequests && retryAfter > 0 {
			wait = retryAfter
		}
		select {
		case <-ctx.Done():
			return code, postErr
		case <-time.After(wait):
		}
	}
	return code, postErr
}

// DispatchEvent sends a live notification concurrently (bounded to 4 workers) to all enabled
// webhooks subscribed to eventType, retrying transient 429/5xx/network errors cleanly.
func (s *Service) DispatchEvent(ctx context.Context, eventType string, data map[string]any) int {
	if !IsDispatchable(eventType) {
		return 0
	}
	hooks, err := s.List(ctx)
	if err != nil {
		slog.Warn("webhook dispatch failed to list hooks", "event", eventType, "error", sanitizeErr(err))
		return 0
	}
	if len(hooks) == 0 {
		return 0
	}
	var targets []Webhook
	for _, hk := range hooks {
		if !hk.Enabled {
			continue
		}
		for _, ev := range hk.Events {
			if ev == "*" || strings.EqualFold(ev, "all") || ev == eventType {
				targets = append(targets, hk)
				break
			}
		}
	}
	if len(targets) == 0 {
		return 0
	}

	sem := make(chan struct{}, maxConcurrentHooks)
	var mu sync.Mutex
	sent := 0
	var wg sync.WaitGroup

	for _, hk := range targets {
		hk := hk
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if open, rem := s.isHookCircuitOpen(hk.ID); open {
				slog.Debug("webhook dispatch skipped during cooldown", "name", hk.Name, "event", eventType, "retry_in_s", int(rem.Seconds()))
				return
			}
			u, err := ValidateURLForKind(hk.Kind, hk.URL)
			if err != nil {
				if s.recordDelivery(ctx, hk.ID, hk.storedURL, hk.Kind, 0, err) {
					s.recordHookCircuitResult(hk.ID, false)
				}
				slog.Warn("webhook dispatch skipped invalid target", "name", hk.Name, "error", sanitizeErr(err))
				return
			}
			if s.ledger != nil && u.Host != "" {
				_ = s.ledger.RecordOutboundHost(ctx, u.Host, "Webhook event ("+hk.Name+")")
			}
			if rerr := s.waitHookRateLimit(ctx, hk.ID); rerr != nil {
				return
			}
			code, postErr := s.deliverWithRetry(ctx, hk.Kind, hk.URL, eventType, data)
			recorded := s.recordDelivery(ctx, hk.ID, hk.storedURL, hk.Kind, code, postErr)
			if postErr != nil {
				if recorded {
					s.recordHookCircuitResult(hk.ID, false)
				}
				hostLabel := u.Host
				if hostLabel == "" {
					hostLabel = normalizeKind(hk.Kind)
				}
				slog.Warn("webhook delivery failed", "name", hk.Name, "event", eventType, "host", hostLabel, "status", code, "error", sanitizeErr(postErr))
				return
			}
			if recorded {
				s.recordHookCircuitResult(hk.ID, true)
			}
			mu.Lock()
			sent++
			mu.Unlock()
		}()
	}
	wg.Wait()
	return sent
}
