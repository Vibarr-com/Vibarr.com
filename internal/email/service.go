package email

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

const (
	TLSModeStartTLS = "starttls"
	TLSModeTLS      = "tls"
	TLSModePlain    = "plain"

	defaultDialTimeout = 8 * time.Second
	defaultSendTimeout = 15 * time.Second

	// Automatic request notifications are capped per mailbox so a burst of requests or approvals
	// cannot flood an inbox or burn through a mail provider's daily quota.
	maxNotificationsPerRecipient = 30
	notificationWindow           = time.Hour
)

// ErrNotificationRateLimited is returned when an automatic notification is skipped because its
// recipient already received the maximum number of notification emails in the current window.
var ErrNotificationRateLimited = errors.New("email notification skipped: too many notification emails to this address in the last hour")

// ErrSetup marks local SMTP configuration or address validation errors (distinct from upstream mail server failures).
var ErrSetup = errors.New("email setup invalid")

type setupError struct{ msg string }

func (e setupError) Error() string        { return e.msg }
func (e setupError) Is(target error) bool { return target == ErrSetup }

type Preset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Badge   string `json:"badge"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	TLSMode string `json:"tls_mode"`
	Hint    string `json:"hint"`
}

func BuiltinPresets() []Preset {
	return []Preset{
		{
			ID:      "gmail",
			Name:    "Gmail",
			Badge:   "Popular",
			Host:    "smtp.gmail.com",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use a 16-character Google App Password (requires 2-Step Verification on your Google Account).",
		},
		{
			ID:      "fastmail",
			Name:    "Fastmail",
			Badge:   "Privacy",
			Host:    "smtp.fastmail.com",
			Port:    465,
			TLSMode: TLSModeTLS,
			Hint:    "Generate an App Password under Fastmail → Settings → Privacy & Security → Integrations.",
		},
		{
			ID:      "outlook",
			Name:    "Outlook / M365",
			Badge:   "Popular",
			Host:    "smtp-mail.outlook.com",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use your Outlook/Microsoft 365 email address and an App Password (with SMTP AUTH enabled).",
		},
		{
			ID:      "icloud",
			Name:    "iCloud Mail",
			Badge:   "Apple",
			Host:    "smtp.mail.me.com",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use your Apple Account email and an App-Specific Password from account.apple.com.",
		},
		{
			ID:      "zoho",
			Name:    "Zoho Mail",
			Badge:   "Business",
			Host:    "smtp.zoho.com",
			Port:    465,
			TLSMode: TLSModeTLS,
			Hint:    "Use your Zoho email address and a Zoho App Password (smtppro.zoho.com for custom domains).",
		},
		{
			ID:      "proton",
			Name:    "Proton Mail",
			Badge:   "Encrypted",
			Host:    "smtp.protonmail.ch",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use a Proton SMTP Submission token (Business/Visionary) or Proton Mail Bridge on 127.0.0.1.",
		},
		{
			ID:      "yahoo",
			Name:    "Yahoo Mail",
			Badge:   "Personal",
			Host:    "smtp.mail.yahoo.com",
			Port:    465,
			TLSMode: TLSModeTLS,
			Hint:    "Use your Yahoo email address and a generated Yahoo App Password under Account Security.",
		},
		{
			ID:      "brevo",
			Name:    "Brevo",
			Badge:   "Free Tier",
			Host:    "smtp-relay.brevo.com",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use your Brevo SMTP login email and SMTP key (free tier sends up to 300 emails/day).",
		},
		{
			ID:      "resend",
			Name:    "Resend",
			Badge:   "Modern",
			Host:    "smtp.resend.com",
			Port:    465,
			TLSMode: TLSModeTLS,
			Hint:    "Set Username to 'resend' and Password to your Resend API key (re_...).",
		},
		{
			ID:      "mailgun",
			Name:    "Mailgun",
			Badge:   "Transactional",
			Host:    "smtp.mailgun.org",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Use your verified domain SMTP login (e.g. postmaster@mg.yourdomain.com).",
		},
		{
			ID:      "ses",
			Name:    "Amazon SES",
			Badge:   "Cloud",
			Host:    "email-smtp.us-east-1.amazonaws.com",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Match your AWS region endpoint and use IAM SMTP credentials.",
		},
		{
			ID:      "custom",
			Name:    "Custom SMTP",
			Badge:   "Self-Hosted",
			Host:    "",
			Port:    587,
			TLSMode: TLSModeStartTLS,
			Hint:    "Works with Mailcow, Stalwart, Postfix, or a local relay (plain on 127.0.0.1:25/2525).",
		},
	}
}

type storedConfig struct {
	Enabled               bool   `json:"enabled"`
	Provider              string `json:"provider"`
	Host                  string `json:"host"`
	Port                  int    `json:"port"`
	TLSMode               string `json:"tls_mode"`
	Username              string `json:"username"`
	Password              string `json:"password"`
	FromAddress           string `json:"from_address"`
	FromName              string `json:"from_name"`
	NotifyRequestApproved bool   `json:"notify_request_approved"`
	NotifyRequestDenied   bool   `json:"notify_request_denied"`
	NotifyOwnerNewRequest bool   `json:"notify_owner_new_request"`
}

// ConfigView is the safe owner-visible projection of SMTP settings (never echoes the password).
type ConfigView struct {
	Enabled               bool   `json:"enabled"`
	Provider              string `json:"provider"`
	Host                  string `json:"host"`
	Port                  int    `json:"port"`
	TLSMode               string `json:"tls_mode"`
	Username              string `json:"username"`
	HasPassword           bool   `json:"has_password"`
	FromAddress           string `json:"from_address"`
	FromName              string `json:"from_name"`
	NotifyRequestApproved bool   `json:"notify_request_approved"`
	NotifyRequestDenied   bool   `json:"notify_request_denied"`
	NotifyOwnerNewRequest bool   `json:"notify_owner_new_request"`
}

type ConfigPatch struct {
	Enabled               *bool   `json:"enabled"`
	Provider              *string `json:"provider"`
	Host                  *string `json:"host"`
	Port                  *int    `json:"port"`
	TLSMode               *string `json:"tls_mode"`
	Username              *string `json:"username"`
	Password              *string `json:"password"`
	ClearPassword         *bool   `json:"clear_password"`
	FromAddress           *string `json:"from_address"`
	FromName              *string `json:"from_name"`
	NotifyRequestApproved *bool   `json:"notify_request_approved"`
	NotifyRequestDenied   *bool   `json:"notify_request_denied"`
	NotifyOwnerNewRequest *bool   `json:"notify_owner_new_request"`
}

type InviteEmail struct {
	To           string
	InstanceName string
	JoinURL      string
	Role         string
	MaxRating    string
	Label        string
	ExpiresAt    string
}

type RequestEmail struct {
	To           string
	Username     string
	InstanceName string
	Title        string
	Year         int
	MediaType    string
	Status       string // approved | denied | created
	Notes        string
}

type SendResult struct {
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

type Service struct {
	db     *db.Manager
	movies *movies.Service

	mu          sync.RWMutex
	dialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	tlsConfigFn func(host string) *tls.Config

	now        func() time.Time
	notifyMu   sync.Mutex
	notifySent map[string][]time.Time
}

func NewService(dbm *db.Manager, movieSvc *movies.Service) *Service {
	return &Service{db: dbm, movies: movieSvc, now: time.Now, notifySent: map[string][]time.Time{}}
}

// allowNotification records one automatic notification to recipient and reports whether it is
// still within the per-mailbox rolling limit.
func (s *Service) allowNotification(recipient string) (time.Time, bool) {
	key := strings.ToLower(strings.TrimSpace(recipient))
	now := s.now()
	cutoff := now.Add(-notificationWindow)
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	for k, sent := range s.notifySent {
		kept := sent[:0]
		for _, at := range sent {
			if at.After(cutoff) {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(s.notifySent, k)
		} else {
			s.notifySent[k] = kept
		}
	}
	if len(s.notifySent[key]) >= maxNotificationsPerRecipient {
		return time.Time{}, false
	}
	s.notifySent[key] = append(s.notifySent[key], now)
	return now, true
}

func (s *Service) refundNotification(recipient string, stamp time.Time) {
	key := strings.ToLower(strings.TrimSpace(recipient))
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	sent := s.notifySent[key]
	for i := len(sent) - 1; i >= 0; i-- {
		if sent[i].Equal(stamp) {
			sent = append(sent[:i], sent[i+1:]...)
			break
		}
	}
	if len(sent) == 0 {
		delete(s.notifySent, key)
	} else {
		s.notifySent[key] = sent
	}
}

// SetDialContextForTest overrides outbound dialing for deterministic in-process SMTP tests.
func (s *Service) SetDialContextForTest(fn func(ctx context.Context, network, addr string) (net.Conn, error)) {
	s.mu.Lock()
	s.dialContext = fn
	s.mu.Unlock()
}

// SetTLSConfigForTest overrides TLS verification settings for self-signed test servers.
func (s *Service) SetTLSConfigForTest(fn func(host string) *tls.Config) {
	s.mu.Lock()
	s.tlsConfigFn = fn
	s.mu.Unlock()
}

func defaultStoredConfig() storedConfig {
	return storedConfig{
		Enabled:               false,
		Provider:              "gmail",
		Host:                  "",
		Port:                  587,
		TLSMode:               TLSModeStartTLS,
		FromName:              "Vibarr",
		NotifyRequestApproved: true,
		NotifyRequestDenied:   true,
		NotifyOwnerNewRequest: false,
	}
}

func (c storedConfig) view() ConfigView {
	return ConfigView{
		Enabled:               c.Enabled,
		Provider:              c.Provider,
		Host:                  c.Host,
		Port:                  c.Port,
		TLSMode:               c.TLSMode,
		Username:              c.Username,
		HasPassword:           c.Password != "",
		FromAddress:           c.FromAddress,
		FromName:              c.FromName,
		NotifyRequestApproved: c.NotifyRequestApproved,
		NotifyRequestDenied:   c.NotifyRequestDenied,
		NotifyOwnerNewRequest: c.NotifyOwnerNewRequest,
	}
}

func rejectControlChars(field, val string) error {
	for i := 0; i < len(val); i++ {
		b := val[i]
		if b == '\r' || b == '\n' || b == 0 || (b < 0x20 && b != '\t') {
			return fmt.Errorf("%s contains invalid control characters", field)
		}
	}
	return nil
}

func ValidateAddress(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("email address is required")
	}
	if len(s) > 254 {
		return "", errors.New("email address is too long")
	}
	if err := rejectControlChars("email address", s); err != nil {
		return "", err
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s || !strings.Contains(addr.Address, "@") {
		return "", errors.New("invalid email address")
	}
	return strings.ToLower(addr.Address), nil
}

func allowedSMTPPort(port int) bool {
	switch port {
	case 25, 465, 587, 2525:
		return true
	default:
		return false
	}
}

func normalizeTLSMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TLSModeStartTLS, "":
		return TLSModeStartTLS, nil
	case TLSModeTLS:
		return TLSModeTLS, nil
	case TLSModePlain:
		return TLSModePlain, nil
	default:
		return "", errors.New("tls_mode must be starttls, tls, or plain")
	}
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func validateHost(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", nil
	}
	if len(h) > 253 {
		return "", errors.New("SMTP host is too long")
	}
	if err := rejectControlChars("SMTP host", h); err != nil {
		return "", err
	}
	if strings.ContainsAny(h, " /\\:@?#") && net.ParseIP(h) == nil {
		return "", errors.New("SMTP host must be a hostname or IP without scheme or port")
	}
	return strings.ToLower(h), nil
}

func (s *Service) loadStored(ctx context.Context) storedConfig {
	cfg := defaultStoredConfig()
	if s.db == nil || s.db.Main == nil {
		return cfg
	}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT key, value_json FROM settings WHERE namespace = 'email'")
	if err != nil {
		return cfg
	}
	defer rows.Close()
	for rows.Next() {
		var k, raw string
		if rows.Scan(&k, &raw) != nil {
			continue
		}
		switch k {
		case "enabled":
			_ = json.Unmarshal([]byte(raw), &cfg.Enabled)
		case "provider":
			_ = json.Unmarshal([]byte(raw), &cfg.Provider)
		case "host":
			_ = json.Unmarshal([]byte(raw), &cfg.Host)
		case "port":
			_ = json.Unmarshal([]byte(raw), &cfg.Port)
		case "tls_mode":
			_ = json.Unmarshal([]byte(raw), &cfg.TLSMode)
		case "username":
			_ = json.Unmarshal([]byte(raw), &cfg.Username)
		case "password":
			_ = json.Unmarshal([]byte(raw), &cfg.Password)
			cfg.Password = s.db.MustDecryptSecret("email.password", cfg.Password)
		case "from_address":
			_ = json.Unmarshal([]byte(raw), &cfg.FromAddress)
		case "from_name":
			_ = json.Unmarshal([]byte(raw), &cfg.FromName)
		case "notify_request_approved":
			_ = json.Unmarshal([]byte(raw), &cfg.NotifyRequestApproved)
		case "notify_request_denied":
			_ = json.Unmarshal([]byte(raw), &cfg.NotifyRequestDenied)
		case "notify_owner_new_request":
			_ = json.Unmarshal([]byte(raw), &cfg.NotifyOwnerNewRequest)
		}
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = TLSModeStartTLS
	}
	if cfg.FromName == "" {
		cfg.FromName = "Vibarr"
	}
	return cfg
}

func (s *Service) GetConfig(ctx context.Context) ConfigView {
	return s.loadStored(ctx).view()
}

func (s *Service) IsEnabled(ctx context.Context) bool {
	c := s.loadStored(ctx)
	return c.Enabled && c.Host != "" && c.FromAddress != ""
}

func (s *Service) SaveConfig(ctx context.Context, patch ConfigPatch) (ConfigView, error) {
	cur := s.loadStored(ctx)
	prevHost := cur.Host
	prevTLSMode := cur.TLSMode
	prevPassword := cur.Password

	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	if patch.Provider != nil {
		p := strings.ToLower(strings.TrimSpace(*patch.Provider))
		if p == "" {
			p = "custom"
		}
		if err := rejectControlChars("provider", p); err != nil {
			return ConfigView{}, err
		}
		cur.Provider = p
	}
	if patch.Host != nil {
		h, err := validateHost(*patch.Host)
		if err != nil {
			return ConfigView{}, err
		}
		cur.Host = h
	}
	if patch.Port != nil {
		if !allowedSMTPPort(*patch.Port) {
			return ConfigView{}, errors.New("SMTP port must be 25, 465, 587, or 2525")
		}
		cur.Port = *patch.Port
	}
	if patch.TLSMode != nil {
		m, err := normalizeTLSMode(*patch.TLSMode)
		if err != nil {
			return ConfigView{}, err
		}
		cur.TLSMode = m
	}
	if patch.Username != nil {
		u := strings.TrimSpace(*patch.Username)
		if err := rejectControlChars("username", u); err != nil {
			return ConfigView{}, err
		}
		cur.Username = u
	}
	// Clear saved password when SMTP host changes or TLS downgrades to plain unless a replacement password is sent.
	hostChanged := prevHost != "" && !strings.EqualFold(cur.Host, prevHost)
	tlsDowngraded := prevTLSMode != TLSModePlain && cur.TLSMode == TLSModePlain
	if (hostChanged || tlsDowngraded) && (patch.Password == nil || *patch.Password == "") {
		cur.Password = ""
	}
	if patch.ClearPassword != nil && *patch.ClearPassword {
		cur.Password = ""
	}
	if patch.Password != nil && *patch.Password != "" {
		if err := rejectControlChars("password", *patch.Password); err != nil {
			return ConfigView{}, err
		}
		cur.Password = *patch.Password
	}
	if patch.FromAddress != nil {
		fa := strings.TrimSpace(*patch.FromAddress)
		if fa == "" {
			cur.FromAddress = ""
		} else {
			norm, err := ValidateAddress(fa)
			if err != nil {
				return ConfigView{}, fmt.Errorf("from_address: %w", err)
			}
			cur.FromAddress = norm
		}
	}
	if patch.FromName != nil {
		fn := strings.TrimSpace(*patch.FromName)
		if len(fn) > 80 {
			return ConfigView{}, errors.New("from_name must be 80 characters or fewer")
		}
		if err := rejectControlChars("from_name", fn); err != nil {
			return ConfigView{}, err
		}
		if fn == "" {
			fn = "Vibarr"
		}
		cur.FromName = fn
	}
	if patch.NotifyRequestApproved != nil {
		cur.NotifyRequestApproved = *patch.NotifyRequestApproved
	}
	if patch.NotifyRequestDenied != nil {
		cur.NotifyRequestDenied = *patch.NotifyRequestDenied
	}
	if patch.NotifyOwnerNewRequest != nil {
		cur.NotifyOwnerNewRequest = *patch.NotifyOwnerNewRequest
	}

	if cur.Enabled {
		if cur.Host == "" {
			return ConfigView{}, errors.New("SMTP host is required when email delivery is enabled")
		}
		if cur.FromAddress == "" {
			return ConfigView{}, errors.New("From email address is required when email delivery is enabled")
		}
		if !allowedSMTPPort(cur.Port) {
			return ConfigView{}, errors.New("SMTP port must be 25, 465, 587, or 2525")
		}
		if cur.TLSMode == TLSModePlain && (cur.Username != "" || cur.Password != "") && !isLoopbackHost(cur.Host) {
			return ConfigView{}, errors.New("Refusing to send SMTP credentials over unencrypted plain connections to a non-local host; use STARTTLS (587) or TLS (465)")
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	kvs := map[string]any{
		"enabled":                  cur.Enabled,
		"provider":                 cur.Provider,
		"host":                     cur.Host,
		"port":                     cur.Port,
		"tls_mode":                 cur.TLSMode,
		"username":                 cur.Username,
		"password":                 s.db.EncryptSecret("email.password", cur.Password),
		"from_address":             cur.FromAddress,
		"from_name":                cur.FromName,
		"notify_request_approved":  cur.NotifyRequestApproved,
		"notify_request_denied":    cur.NotifyRequestDenied,
		"notify_owner_new_request": cur.NotifyOwnerNewRequest,
	}
	// An unchanged password on the same host keeps its stored value as is, so a password the vault cannot read is
	// never replaced by an empty one just because another field was edited.
	explicitClear := patch.ClearPassword != nil && *patch.ClearPassword
	if cur.Password == prevPassword && !hostChanged && !tlsDowngraded && !explicitClear {
		delete(kvs, "password")
	}
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for k, v := range kvs {
			raw, _ := json.Marshal(v)
			if _, err := tx.ExecContext(
				ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('email', ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				k, string(raw), now,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ConfigView{}, err
	}
	return cur.view(), nil
}

var (
	smtpNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	smtpNAT64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	smtpReservedV4       = netip.MustParsePrefix("240.0.0.0/4")
	smtpBenchmarkV4      = netip.MustParsePrefix("198.18.0.0/15")
	smtpIETFProtocolV4   = netip.MustParsePrefix("192.0.0.0/24")
	smtpSixToFourV6      = netip.MustParsePrefix("2002::/16")
	smtpAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	smtpAzureWireV4      = netip.MustParseAddr("168.63.129.16")
)

func checkSMTPAddr(addr netip.Addr, allowLoopback bool) error {
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		smtpReservedV4.Contains(addr) || smtpBenchmarkV4.Contains(addr) || smtpIETFProtocolV4.Contains(addr) || smtpSixToFourV6.Contains(addr) {
		return errors.New("SMTP target IP is blocked by security policy")
	}
	if addr == smtpAWSIMDS6 || addr == smtpAzureWireV4 {
		return errors.New("SMTP target IP is blocked by security policy")
	}
	if addr.IsLoopback() && !allowLoopback {
		return errors.New("loopback SMTP relay requires TLS mode set to Plain and a loopback hostname")
	}
	if addr.Is4() {
		v4 := addr.As4()
		// Block CGNAT 100.64.0.0/10 and cloud metadata 169.254.0.0/16
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return errors.New("SMTP target IP is blocked by security policy")
		}
		if v4[0] == 169 && v4[1] == 254 {
			return errors.New("SMTP target IP is blocked by security policy")
		}
	} else if addr.Is6() && (smtpNAT64Prefix.Contains(addr) || smtpNAT64LocalPrefix.Contains(addr)) {
		b := addr.As16()
		v4 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		return checkSMTPAddr(v4, allowLoopback)
	}
	return nil
}

// checkSMTPDialAddr blocks cloud metadata (IPv4/IPv6/NAT64), link-local, CGNAT, multicast, and unspecified destinations.
// Loopback is allowed ONLY when tls_mode is plain (for local mail relays).
func checkSMTPDialAddr(allowLoopback bool) func(network, address string, c syscall.RawConn) error {
	return checkSMTPDialAddrPolicy(allowLoopback, false)
}

func checkSMTPDialAddrPolicy(allowLoopback, requireLoopback bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return errors.New("invalid SMTP target address")
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return errors.New("invalid resolved SMTP IP")
		}
		if requireLoopback && !addr.Unmap().IsLoopback() {
			return errors.New("plaintext local SMTP host must resolve to a loopback address")
		}
		return checkSMTPAddr(addr, allowLoopback)
	}
}

// loginAuth implements RFC 4954 SMTP AUTH LOGIN for providers (e.g. Microsoft 365 / Exchange / ISP relays)
// that advertise AUTH LOGIN without AUTH PLAIN. Enforces TLS unless dialing loopback, matching smtp.PlainAuth.
type plainAuth struct {
	username, password, host string
}

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *plainAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

type loginAuth struct {
	username, password, host string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "username"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP LOGIN challenge: %q", prompt)
	}
}

func smtpHasMech(mechList, want string) bool {
	for _, f := range strings.Fields(mechList) {
		if strings.EqualFold(f, want) {
			return true
		}
	}
	return false
}

func (s *Service) dial(ctx context.Context, cfg storedConfig) (net.Conn, error) {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s.mu.RLock()
	customDial := s.dialContext
	s.mu.RUnlock()
	if customDial != nil {
		return customDial(ctx, "tcp", addr)
	}
	localPlain := cfg.TLSMode == TLSModePlain && isLoopbackHost(cfg.Host)
	d := &net.Dialer{
		Timeout: defaultDialTimeout,
		Control: checkSMTPDialAddrPolicy(localPlain, localPlain),
	}
	return d.DialContext(ctx, "tcp", addr)
}

func (s *Service) tlsConfig(host string) *tls.Config {
	s.mu.RLock()
	fn := s.tlsConfigFn
	s.mu.RUnlock()
	if fn != nil {
		return fn(host)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func buildMIME(fromAddr, fromName, toAddr, subject, plainBody, htmlBody string) ([]byte, error) {
	if err := rejectControlChars("from", fromAddr); err != nil {
		return nil, err
	}
	if err := rejectControlChars("from_name", fromName); err != nil {
		return nil, err
	}
	if err := rejectControlChars("to", toAddr); err != nil {
		return nil, err
	}
	if err := rejectControlChars("subject", subject); err != nil {
		return nil, err
	}

	domain := "vibarr.local"
	if parts := strings.SplitN(fromAddr, "@", 2); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	boundary := "vbr_" + randomHex(12)
	fromHeader := (&mail.Address{Name: fromName, Address: fromAddr}).String()
	toHeader := (&mail.Address{Address: toAddr}).String()
	encodedSubj := mime.QEncoding.Encode("utf-8", subject)
	if encodedSubj != subject {
		// One encoded word per line: mail servers refuse header lines over 998 bytes.
		encodedSubj = strings.ReplaceAll(encodedSubj, "?= =?", "?=\r\n =?")
	}
	msgID := fmt.Sprintf("<%s.%d@%s>", randomHex(8), time.Now().UnixNano(), domain)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", fromHeader)
	fmt.Fprintf(&buf, "To: %s\r\n", toHeader)
	fmt.Fprintf(&buf, "Subject: %s\r\n", encodedSubj)
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&buf, "Message-ID: %s\r\n", msgID)
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString("Auto-Submitted: auto-generated\r\n")
	fmt.Fprintf(&buf, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary)

	// Plain text part
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	qpw := quotedprintable.NewWriter(&buf)
	_, _ = qpw.Write([]byte(plainBody))
	_ = qpw.Close()
	buf.WriteString("\r\n")

	// HTML part
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	qpwHTML := quotedprintable.NewWriter(&buf)
	_, _ = qpwHTML.Write([]byte(htmlBody))
	_ = qpwHTML.Close()
	buf.WriteString("\r\n")

	fmt.Fprintf(&buf, "--%s--\r\n", boundary)
	return buf.Bytes(), nil
}

// SanitizeError returns a safe, user-readable SMTP failure message without leaking credentials or raw remote banners.
func SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrNotificationRateLimited) {
		return err.Error()
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	// Order matters: TLS/x509 errors ("certificate signed by unknown authority") contain "auth",
	// so certificate/handshake problems are classified before credential failures.
	switch {
	case strings.HasPrefix(low, "recipient: "), strings.HasPrefix(low, "from_address: "), strings.Contains(low, "must be configured"):
		return msg
	case strings.Contains(low, "security policy"), strings.Contains(low, "loopback"), strings.Contains(low, "port must be"), strings.Contains(low, "unencrypted plain"),
		strings.Contains(low, "did not offer auth"), strings.Contains(low, "expects implicit tls"):
		return msg
	case strings.Contains(low, "does not advertise starttls"):
		return "SMTP server does not support STARTTLS — switch TLS mode or verify the port."
	case strings.Contains(low, "x509"), strings.Contains(low, "certificate"), strings.Contains(low, "tls:"), strings.Contains(low, "handshake"):
		return "SMTP TLS handshake failed — verify the hostname, port, and TLS mode (587 STARTTLS vs 465 Implicit TLS)."
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded"):
		return "SMTP connection timed out — verify host, port, and outbound firewall rules."
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host"):
		return "Could not reach SMTP server — check hostname and port."
	case strings.Contains(low, "unencrypted connection"):
		return "SMTP refused to send the password over an unencrypted connection — use STARTTLS (587) or Implicit TLS (465)."
	case strings.HasPrefix(low, "530") || strings.Contains(low, " 530 ") || strings.Contains(low, "authentication required"):
		return "SMTP server requires login — enter the username and App Password for this account."
	case strings.HasPrefix(low, "535") || strings.HasPrefix(low, "534") || strings.Contains(low, "authentication") || strings.Contains(low, "username and password") || strings.Contains(low, "auth"):
		return "SMTP authentication failed — check your username and App Password."
	case strings.Contains(low, "relay") || strings.Contains(low, "sender") || strings.HasPrefix(low, "553") || strings.HasPrefix(low, "550") || strings.HasPrefix(low, "554"):
		return "SMTP server rejected the message — check that the From address is allowed for this account and the recipient is valid."
	default:
		return "SMTP delivery failed — verify server settings, credentials, and From address."
	}
}

func (s *Service) sendWithConfig(ctx context.Context, cfg storedConfig, toAddr, subject, plainBody, htmlBody, purpose string) (SendResult, error) {
	start := time.Now()
	if cfg.Host == "" || cfg.FromAddress == "" {
		return SendResult{}, setupError{"SMTP host and From address must be configured"}
	}
	if !allowedSMTPPort(cfg.Port) {
		return SendResult{}, setupError{"SMTP port must be 25, 465, 587, or 2525"}
	}
	if cfg.TLSMode == TLSModePlain && (cfg.Username != "" || cfg.Password != "") && !isLoopbackHost(cfg.Host) {
		return SendResult{}, setupError{"Refusing to send SMTP credentials over unencrypted plain connections to a non-local host"}
	}
	toNorm, err := ValidateAddress(toAddr)
	if err != nil {
		return SendResult{}, setupError{fmt.Sprintf("recipient: %v", err)}
	}
	fromNorm, err := ValidateAddress(cfg.FromAddress)
	if err != nil {
		return SendResult{}, setupError{fmt.Sprintf("from_address: %v", err)}
	}
	msg, err := buildMIME(fromNorm, cfg.FromName, toNorm, subject, plainBody, htmlBody)
	if err != nil {
		return SendResult{}, setupError{err.Error()}
	}

	sendCtx, cancel := context.WithTimeout(ctx, defaultSendTimeout)
	defer cancel()

	deadline := time.Now().Add(defaultSendTimeout)
	if d, ok := sendCtx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	rawConn, err := s.dial(sendCtx, cfg)
	if err != nil {
		s.logNet(ctx, cfg.Host, purpose, 0, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	_ = rawConn.SetDeadline(deadline)

	var conn net.Conn = rawConn
	if cfg.TLSMode == TLSModeTLS {
		tconn := tls.Client(rawConn, s.tlsConfig(cfg.Host))
		if err := tconn.HandshakeContext(sendCtx); err != nil {
			_ = rawConn.Close()
			s.logNet(ctx, cfg.Host, purpose, 0, time.Since(start))
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
		conn = tconn
	}

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		_ = conn.Close()
		if cfg.Port == 465 && cfg.TLSMode != TLSModeTLS {
			err = errors.New("SMTP port 465 expects Implicit TLS and the server did not answer without it — set the TLS mode to Implicit TLS, or use port 587 with STARTTLS")
		}
		s.logNet(ctx, cfg.Host, purpose, 0, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	defer func() {
		_ = client.Close()
	}()

	if cfg.TLSMode == TLSModeStartTLS {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			err := errors.New("SMTP server does not advertise STARTTLS")
			s.logNet(ctx, cfg.Host, purpose, 0, time.Since(start))
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
		if err := client.StartTLS(s.tlsConfig(cfg.Host)); err != nil {
			s.logNet(ctx, cfg.Host, purpose, 0, time.Since(start))
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
	}

	if cfg.Username != "" || cfg.Password != "" {
		ok, mechList := client.Extension("AUTH")
		if !ok {
			// Never silently drop configured credentials and attempt an anonymous send: that turns a
			// TLS-mode mistake into a confusing "relay denied" bounce. Fail with the actual cause.
			err := errors.New("SMTP server did not offer AUTH, so your username/password could not be used — check the TLS mode (most providers only offer login after STARTTLS on 587 or Implicit TLS on 465)")
			s.logNet(ctx, cfg.Host, purpose, 401, time.Since(start))
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
		var auth smtp.Auth
		if smtpHasMech(mechList, "PLAIN") || !smtpHasMech(mechList, "LOGIN") {
			auth = &plainAuth{username: cfg.Username, password: cfg.Password, host: cfg.Host}
		} else {
			auth = &loginAuth{username: cfg.Username, password: cfg.Password, host: cfg.Host}
		}
		if err := client.Auth(auth); err != nil {
			s.logNet(ctx, cfg.Host, purpose, 401, time.Since(start))
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
	}

	if err := client.Mail(fromNorm); err != nil {
		s.logNet(ctx, cfg.Host, purpose, 500, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	if err := client.Rcpt(toNorm); err != nil {
		s.logNet(ctx, cfg.Host, purpose, 500, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	w, err := client.Data()
	if err != nil {
		s.logNet(ctx, cfg.Host, purpose, 500, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		s.logNet(ctx, cfg.Host, purpose, 500, time.Since(start))
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
	}
	if err := w.Close(); err != nil {
		s.logNet(ctx, cfg.Host, purpose, 500, time.Since(start))
		var tpErr *textproto.Error
		if errors.As(err, &tpErr) {
			return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, err
		}
		return SendResult{OK: false, Detail: SanitizeError(err), ElapsedMs: time.Since(start).Milliseconds()}, uncertainDeliveryError{err: err}
	}
	_ = client.Quit()

	elapsed := time.Since(start)
	s.logNet(ctx, cfg.Host, purpose, 250, elapsed)
	return SendResult{
		OK:        true,
		Detail:    fmt.Sprintf("Delivered to %s via %s:%d", toNorm, cfg.Host, cfg.Port),
		ElapsedMs: elapsed.Milliseconds(),
	}, nil
}

type uncertainDeliveryError struct{ err error }

func (e uncertainDeliveryError) Error() string { return e.err.Error() }
func (e uncertainDeliveryError) Unwrap() error { return e.err }

func (s *Service) logNet(ctx context.Context, host, purpose string, _ int, _ time.Duration) {
	if s.movies != nil && host != "" {
		_ = s.movies.RecordOutboundHost(ctx, host, "smtp:"+purpose)
	}
}

func wrapHTMLCard(instanceName, headline, bodyHTML, ctaLabel, ctaURL, footer string) string {
	inst := html.EscapeString(instanceName)
	head := html.EscapeString(headline)
	foot := html.EscapeString(footer)
	ctaBlock := ""
	if ctaLabel != "" && ctaURL != "" {
		ctaBlock = fmt.Sprintf(
			`<p style="margin:24px 0;"><a href="%s" style="display:inline-block;padding:12px 22px;background:#6366f1;color:#ffffff;text-decoration:none;border-radius:10px;font-weight:600;">%s</a></p>`,
			html.EscapeString(ctaURL), html.EscapeString(ctaLabel),
		)
	}
	return fmt.Sprintf(
		`<!doctype html><html><body style="margin:0;padding:24px;background:#0b1020;color:#e2e8f0;font-family:-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif;">`+
			`<div style="max-width:540px;margin:0 auto;background:#131a2e;border:1px solid #26314f;border-radius:14px;padding:28px;">`+
			`<div style="font-size:13px;letter-spacing:0.08em;text-transform:uppercase;color:#818cf8;font-weight:700;margin-bottom:8px;">%s</div>`+
			`<h2 style="margin:0 0 14px;font-size:20px;color:#f8fafc;">%s</h2>`+
			`<div style="font-size:15px;line-height:1.55;color:#cbd5e1;">%s</div>`+
			`%s`+
			`<hr style="border:none;border-top:1px solid #26314f;margin:24px 0 14px;" />`+
			`<div style="font-size:12px;color:#64748b;">%s</div>`+
			`</div></body></html>`,
		inst, head, bodyHTML, ctaBlock, foot,
	)
}

// SendTest tests the currently saved SMTP settings (even if Enabled is still false so owners can verify before flipping the switch).
func (s *Service) SendTest(ctx context.Context, toAddr, instanceName string) (SendResult, error) {
	cfg := s.loadStored(ctx)
	if strings.TrimSpace(toAddr) == "" {
		toAddr = cfg.FromAddress
	}
	if strings.TrimSpace(instanceName) == "" {
		instanceName = "Vibarr"
	}
	subject := fmt.Sprintf("[%s] SMTP test email", instanceName)
	plain := fmt.Sprintf(
		"Hello from %s!\n\nYour SMTP email settings (%s:%d, %s) are working cleanly.\n\nYou can now send user invite links and automatic request approval/denial updates by email.\n",
		instanceName, cfg.Host, cfg.Port, strings.ToUpper(cfg.TLSMode),
	)
	htmlBody := wrapHTMLCard(
		instanceName,
		"SMTP Connection Verified",
		fmt.Sprintf("<p>Your email delivery settings (<code>%s:%d</code>, <strong>%s</strong>) are working.</p><p>Vibarr can now email invite links and request status updates automatically.</p>",
			html.EscapeString(cfg.Host), cfg.Port, html.EscapeString(strings.ToUpper(cfg.TLSMode))),
		"", "",
		"Sent by "+instanceName+" · Self-hosted media automation",
	)
	return s.sendWithConfig(ctx, cfg, toAddr, subject, plain, htmlBody, "test")
}

// SendInvite emails a one-time #join/<code> invite link to an external friend or family member.
func (s *Service) SendInvite(ctx context.Context, in InviteEmail) (SendResult, error) {
	cfg := s.loadStored(ctx)
	if !cfg.Enabled {
		return SendResult{}, errors.New("SMTP email delivery is not enabled")
	}
	if cfg.TLSMode == TLSModePlain && !isLoopbackHost(cfg.Host) {
		return SendResult{}, errors.New("refusing to email one-time invite link over unencrypted SMTP to a non-local relay; enable STARTTLS or TLS")
	}
	inst := strings.TrimSpace(in.InstanceName)
	if inst == "" {
		inst = "Vibarr"
	}
	if err := rejectControlChars("instance_name", inst); err != nil {
		return SendResult{}, err
	}
	if err := rejectControlChars("label", in.Label); err != nil {
		return SendResult{}, err
	}
	if err := rejectControlChars("join_url", in.JoinURL); err != nil {
		return SendResult{}, err
	}
	if !strings.HasPrefix(in.JoinURL, "http://") && !strings.HasPrefix(in.JoinURL, "https://") {
		return SendResult{}, errors.New("invite join URL must start with http:// or https://")
	}

	roleLine := "Request Portal Member"
	if in.Role == "kid" {
		if in.MaxRating != "" {
			roleLine = fmt.Sprintf("Child-Safe Account (max rating: %s)", in.MaxRating)
		} else {
			roleLine = "Child-Safe Account"
		}
	}
	subject := fmt.Sprintf("You're invited to %s", inst)
	plain := fmt.Sprintf(
		"You've been invited to request Movies & TV Shows on %s.\n\nAccount type: %s\nCreate your account here:\n%s\n\nThis link expires %s.\n",
		inst, roleLine, in.JoinURL, in.ExpiresAt,
	)
	extra := ""
	if strings.TrimSpace(in.Label) != "" {
		extra = fmt.Sprintf("<p><strong>Note:</strong> %s</p>", html.EscapeString(in.Label))
	}
	bodyHTML := fmt.Sprintf(
		"<p>You've been invited to request Movies &amp; TV Shows on <strong>%s</strong>.</p>%s<p><strong>Account type:</strong> %s</p><p style=\"font-size:13px;color:#94a3b8;word-break:break-all;\">Direct link: %s</p>",
		html.EscapeString(inst), extra, html.EscapeString(roleLine), html.EscapeString(in.JoinURL),
	)
	htmlDoc := wrapHTMLCard(
		inst,
		"Create Your Request Account",
		bodyHTML,
		"Accept Invite",
		in.JoinURL,
		fmt.Sprintf("Expires %s · If you didn't expect this invite, you can safely ignore this email.", in.ExpiresAt),
	)
	return s.sendWithConfig(ctx, cfg, in.To, subject, plain, htmlDoc, "invite")
}

// SendRequestStatus notifies a user when their request is approved/denied, or notifies the owner on a new request.
func (s *Service) SendRequestStatus(ctx context.Context, in RequestEmail) (SendResult, error) {
	cfg := s.loadStored(ctx)
	if !cfg.Enabled {
		return SendResult{}, nil
	}
	switch in.Status {
	case "approved":
		if !cfg.NotifyRequestApproved {
			return SendResult{}, nil
		}
	case "denied":
		if !cfg.NotifyRequestDenied {
			return SendResult{}, nil
		}
	case "created":
		if !cfg.NotifyOwnerNewRequest {
			return SendResult{}, nil
		}
	default:
		return SendResult{}, nil
	}
	if strings.TrimSpace(in.To) == "" {
		return SendResult{}, nil
	}
	inst := strings.TrimSpace(in.InstanceName)
	if inst == "" {
		inst = "Vibarr"
	}
	if err := rejectControlChars("instance_name", inst); err != nil {
		return SendResult{}, err
	}
	if err := rejectControlChars("username", in.Username); err != nil {
		return SendResult{}, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "Requested Title"
	}
	if err := rejectControlChars("title", title); err != nil {
		return SendResult{}, err
	}
	labelTitle := title
	if in.Year > 0 {
		labelTitle = fmt.Sprintf("%s (%d)", title, in.Year)
	}
	kindLabel := "Movie"
	if strings.EqualFold(in.MediaType, "tv") {
		kindLabel = "TV Series"
	}

	var subject, headline, plain, bodyHTML string
	switch in.Status {
	case "approved":
		subject = fmt.Sprintf("[%s] Request approved: %s", inst, labelTitle)
		headline = "Request Approved"
		plain = fmt.Sprintf("Good news! Your %s request for %s on %s has been approved and added to the library queue.\n", kindLabel, labelTitle, inst)
		bodyHTML = fmt.Sprintf("<p>Good news! Your <strong>%s</strong> request for <strong>%s</strong> has been approved and added to the library queue.</p>", html.EscapeString(kindLabel), html.EscapeString(labelTitle))
	case "denied":
		subject = fmt.Sprintf("[%s] Request declined: %s", inst, labelTitle)
		headline = "Request Declined"
		plain = fmt.Sprintf("Your %s request for %s on %s was declined by the server owner.\n", kindLabel, labelTitle, inst)
		bodyHTML = fmt.Sprintf("<p>Your <strong>%s</strong> request for <strong>%s</strong> was declined by the server owner.</p>", html.EscapeString(kindLabel), html.EscapeString(labelTitle))
	case "created":
		subject = fmt.Sprintf("[%s] New request from %s: %s", inst, in.Username, labelTitle)
		headline = "New Media Request"
		plain = fmt.Sprintf("%s requested %s (%s) on %s.\n", in.Username, labelTitle, kindLabel, inst)
		bodyHTML = fmt.Sprintf("<p><strong>%s</strong> requested <strong>%s</strong> (%s).</p>", html.EscapeString(in.Username), html.EscapeString(labelTitle), html.EscapeString(kindLabel))
	}
	htmlDoc := wrapHTMLCard(inst, headline, bodyHTML, "", "", "Sent by "+inst+" · Request Portal notifications")
	stamp, ok := s.allowNotification(in.To)
	if !ok {
		return SendResult{}, ErrNotificationRateLimited
	}
	res, err := s.sendWithConfig(ctx, cfg, in.To, subject, plain, htmlDoc, "request_"+in.Status)
	if err != nil {
		var uncertain uncertainDeliveryError
		if !errors.As(err, &uncertain) {
			s.refundNotification(in.To, stamp)
		}
	}
	return res, err
}

// SendAutomationNotification delivers an automation channel alert via the configured SMTP server.
func (s *Service) SendAutomationNotification(ctx context.Context, recipient, subject, body string) error {
	cfg := s.loadStored(ctx)
	if !cfg.Enabled {
		return setupError{"Built-in Email (SMTP) is not enabled yet. Configure and enable it on this page first."}
	}
	to, err := ValidateAddress(recipient)
	if err != nil {
		return setupError{fmt.Sprintf("recipient: %v", err)}
	}
	subj := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(subject))
	if subj == "" {
		subj = "[Vibarr] Notification"
	}
	if err := rejectControlChars("subject", subj); err != nil {
		return setupError{err.Error()}
	}
	plain := strings.TrimSpace(body)
	if plain == "" {
		plain = subj
	}
	inst := strings.TrimSpace(cfg.FromName)
	if inst == "" {
		inst = "Vibarr"
	}
	headline := strings.TrimSpace(strings.TrimPrefix(subj, "[Vibarr]"))
	if headline == "" {
		headline = subj
	}
	escapedBody := strings.ReplaceAll(html.EscapeString(plain), "\n", "<br>")
	htmlDoc := wrapHTMLCard(
		inst,
		headline,
		"<p>"+escapedBody+"</p>",
		"", "",
		"Sent by "+inst+" · Automation notifications",
	)
	stamp, ok := s.allowNotification(to)
	if !ok {
		return ErrNotificationRateLimited
	}
	_, err = s.sendWithConfig(ctx, cfg, to, subj, plain+"\n", htmlDoc, "automation")
	if err != nil {
		var uncertain uncertainDeliveryError
		if !errors.As(err, &uncertain) {
			s.refundNotification(to, stamp)
		}
		if errors.Is(err, ErrSetup) {
			return err
		}
		return errors.New(SanitizeError(err))
	}
	return nil
}
