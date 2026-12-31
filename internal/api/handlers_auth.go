package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/vibarr/vibarr/internal/auth"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Every other account name is held to 32 characters; the owner created at first run is too.
const maxOwnerUsernameChars = 32

func (s *Server) handleAuthBackdrops(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"images": s.meta.TrendingBackdrops(r.Context()),
	})
}

func isDirectLocalSetupHost(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || !strings.Contains(host, ".") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	return false
}

// requiresSetupToken returns false for direct localhost/LAN visits with no reverse-proxy headers
// and a local Host header, so home desktop/Unraid installs never have to hunt through logs.
// Remote IPs, proxied/tunneled traffic, DNS-rebinding public Host headers, or an explicit
// VIBARR_SETUP_TOKEN env var still require the one-time setup token.
func (s *Server) requiresSetupToken(r *http.Request) bool {
	if strings.TrimSpace(os.Getenv("VIBARR_SETUP_TOKEN")) != "" {
		return true
	}
	return !isDirectLocalLAN(r) || !isDirectLocalSetupHost(r.Host)
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	hasUser, err := s.auth.HasAnyUser(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "database error")
		return
	}
	if !hasUser {
		// Restoring a backup without accounts reopens setup; keep a token ready for remote/proxied visits.
		s.ensureSetupToken(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"setup_required":          true,
			"setup_token_required":    s.requiresSetupToken(r),
			"authenticated":           false,
			"user":                    nil,
			"dev_reset_enabled":       s.cfg.DevReset,
			"desktop_disabled_by_env": s.cfg.Features.DisableDesktop,
		})
		return
	}
	var user *auth.User
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		user, _ = s.auth.VerifySession(r.Context(), c.Value)
		s.markHouseholdBrowser(w, r, user)
	}
	if user == nil {
		user, _ = s.resolveAuthMode(r)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"setup_required":    false,
		"authenticated":     user != nil,
		"user":              user,
		"auth_mode":         s.getAuthMode(),
		"bypass_active":     user != nil && user.AuthMethod == "local_bypass",
		"no_auth_active":    user != nil && user.AuthMethod == "no_auth",
		"proxy_auth_active": user != nil && user.AuthMethod == "proxy",
		"dev_reset_enabled": s.cfg.DevReset,
	})
}

func (s *Server) handleDevReset(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.DevReset {
		writeError(w, http.StatusForbidden, "dev reset is disabled")
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	// Direct loopback only: a same-host reverse proxy also connects from 127.0.0.1 (so refuse every
	// proxy marker), and a DNS-rebinding page reaches loopback under an outside Host name.
	if ip == nil || !ip.IsLoopback() || hasForwardingHeaders(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "dev reset is restricted to direct localhost connections")
		return
	}
	if s.worker != nil {
		s.worker.CancelAllTranscodes()
	}
	if err := s.db.ResetAllData(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("reset failed: %v", err))
		return
	}
	if s.scheduler != nil {
		if err := s.scheduler.SeedDefaults(r.Context()); err != nil {
			log.Printf("[api] scheduler seed after dev-reset: %v", err)
		}
	}
	if s.vpnGuard != nil {
		s.vpnGuard.Invalidate()
	}
	if s.hunt != nil {
		s.hunt.Purge()
	}
	s.setAuthMode("login")
	if s.hosting != nil {
		_ = s.hosting.apply(DefaultHostingConfig())
	}
	if s.cloudflare != nil {
		s.cloudflare.reset()
	}
	s.progressMu.Lock()
	clear(s.progressThrottle)
	s.progressMu.Unlock()
	s.resetWatchStatsState()
	s.initSetupToken(r.Context())
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"reset": true})
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	// Setup is public, so once an owner exists refuse before parsing input or hashing a password;
	// CreateOwner repeats the check inside its transaction for concurrent first-run requests.
	if has, err := s.auth.HasAnyUser(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "could not check setup state")
		return
	} else if has {
		writeError(w, http.StatusForbidden, auth.ErrSetupAlreadyDone.Error())
		return
	}
	var body struct {
		Username         string                 `json:"username"`
		Password         string                 `json:"password"`
		SetupToken       string                 `json:"setup_token"`
		WorkspaceProfile *setupWorkspaceProfile `json:"workspace_profile"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// An address cannot prove who is calling: a forwarder that adds no headers makes an internet
	// visitor look like someone at home. Only whoever runs the server can read the token.
	ipKey := ""
	if s.hosting != nil {
		ipKey = s.hosting.clientIP(r).String()
	}
	limitName := s.signInLimitName(r, "__setup__")
	if s.setupRL != nil {
		if ok, waitSec := s.setupRL.Acquire(ipKey, limitName); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many setup token attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	if s.requiresSetupToken(r) {
		candidate := strings.TrimSpace(body.SetupToken)
		if candidate == "" {
			candidate = strings.TrimSpace(r.Header.Get("X-Vibarr-Setup-Token"))
		}
		if !s.verifySetupToken(candidate) {
			writeError(w, http.StatusForbidden, "First-run setup requires the one-time Setup Token printed in Vibarr's startup logs.")
			return
		}
	}
	if s.setupRL != nil {
		s.setupRL.Reset(ipKey, limitName)
	}
	// Validate the optional Workspace Profile before creating the owner so a bad value never
	// leaves a half-finished setup behind.
	wsPatch, err := body.WorkspaceProfile.settingsPatch()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.cfg.Features.DisableIPTV {
		wsPatch["module_iptv"] = false
	}
	if utf8.RuneCountInString(strings.TrimSpace(body.Username)) > maxOwnerUsernameChars {
		writeError(w, http.StatusBadRequest, "username must be 32 characters or fewer")
		return
	}
	user, err := s.auth.CreateOwner(r.Context(), body.Username, body.Password)
	if err != nil {
		if errors.Is(err, auth.ErrSetupAlreadyDone) {
			s.clearSetupToken()
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.clearSetupToken()
	if err := s.writeGeneralSettings(r.Context(), wsPatch); err != nil {
		// The owner already exists, so never strand them without a session; the safe defaults
		// (Usenet Only, torrents off) stay in effect and the profile can be set in Settings → General.
		_, _ = s.events.Publish(r.Context(), "settings.workspace_profile_failed", map[string]any{"error": err.Error()}, "settings", "general")
	} else if s.downloads != nil {
		s.downloads.TorrentProtocolChanged(r.Context())
	}
	token, err := s.auth.CreateSession(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	s.setSessionCookie(w, r, token)
	_, _ = s.events.Publish(r.Context(), "auth.owner_created", map[string]any{"username": user.Username}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusCreated, user)
}

// acquireCode checks an account's wrong-code limit and counts this try in one locked step, so
// codes sent at the same moment cannot all pass before the first wrong one is counted.
func (l *loginRateLimiter) acquireCode(bucketKey string) (bool, int) {
	key := normalizeRLUser(bucketKey)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.byCode[key]
	if b == nil {
		evictIfFull(l.byCode, now, userWindow)
		b = &rlBucket{}
		l.byCode[key] = b
	}
	pruneBucket(b, now.Add(-userWindow))
	if len(b.failures) >= userMaxFailures {
		return false, retryAfter(b.failures[0].Add(userWindow), now)
	}
	b.failures = append(b.failures, now)
	b.lastSeen = now
	return true, 0
}

// forgiveCode takes back one try counted by acquireCode.
func (l *loginRateLimiter) forgiveCode(bucketKey string) {
	key := normalizeRLUser(bucketKey)
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.byCode[key]; b != nil {
		if len(b.failures) > 0 {
			b.failures = b.failures[:len(b.failures)-1]
		}
		if len(b.failures) == 0 {
			delete(l.byCode, key)
		}
	}
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ipKey := ""
	if s.hosting != nil {
		ipKey = s.hosting.clientIP(r).String()
	}
	rateUser := body.Username
	if s.isDirectLocalLANRequest(r) {
		// Direct LAN logins remain per-IP rate limited, but skip the cross-IP username bucket so a
		// remote attacker spamming the owner username cannot lock the owner out on their own LAN.
		rateUser = ""
	}
	// Acquire counts this attempt before the slow bcrypt/TOTP check so parallel bursts cannot
	// all slip past the limit; a successful sign-in clears it with Reset.
	twoFAKey := "2fa:" + strings.ToLower(strings.TrimSpace(body.Username))
	hasCode := strings.TrimSpace(body.TOTPCode) != ""
	if s.loginRL != nil {
		if hasCode {
			if ok, waitSec := s.loginRL.acquireCode(twoFAKey); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(waitSec))
				writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed verification attempts. Try again in %d seconds.", waitSec))
				return
			}
		}
		if ok, waitSec := s.loginRL.Acquire(ipKey, rateUser); !ok {
			if hasCode {
				s.loginRL.forgiveCode(twoFAKey)
			}
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed login attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	user, need2FA, err := s.auth.AuthenticateWithTOTP(r.Context(), body.Username, body.Password, body.TOTPCode)
	if err != nil {
		if need2FA {
			// A valid password with no code yet is the normal step-1 2FA prompt, not a failed login.
			// A wrong code after a valid password stays counted in the account's own code limit.
			if s.loginRL != nil && !hasCode {
				s.loginRL.Forgive(ipKey, rateUser)
			}
			writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": err.Error(), "requires_2fa": true, "code": "totp_required"})
			return
		}
		// Without the password the code was never checked, so it must not use up the account's tries.
		if s.loginRL != nil && hasCode {
			s.loginRL.forgiveCode(twoFAKey)
		}
		var expErr *auth.AccountExpiredError
		if errors.As(err, &expErr) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error":      "account expired",
				"code":       "account_expired",
				"detail":     "Your access has expired.",
				"expires_at": expErr.ExpiresAt,
				"supporter":  s.publicSupporterInfo(r.Context()),
			})
			return
		}
		writeError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}
	if user.Role != "owner" && s.isLockdownEnabled(r.Context()) {
		if s.loginRL != nil {
			s.loginRL.Forgive(ipKey, rateUser)
		}
		writeLockdownError(w)
		return
	}
	if s.loginRL != nil {
		s.loginRL.ForgiveAndResetUser(ipKey, rateUser, body.Username)
	}
	if user.RecoveredWithKey {
		_, _ = s.events.Publish(r.Context(), "auth.recovery_key_used", map[string]any{"username": user.Username}, "user", strconv.FormatInt(user.ID, 10))
	}
	token, err := s.auth.CreateSession(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	s.endReplacedSession(r)
	s.setSessionCookie(w, r, token)
	s.markHouseholdBrowser(w, r, user)
	writeJSON(w, http.StatusOK, user)
}

// endReplacedSession ends the session a browser still held when it signed in again: its cookie
// is about to be overwritten, so that session could never be signed out from this browser.
func (s *Server) endReplacedSession(r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := s.endSession(r.Context(), c.Value); err != nil {
			log.Printf("[auth] the session replaced by a new sign-in could not be ended: %v", err)
		}
	}
}

// endSession deletes a session, trying once more without the request's own cancellation: a
// browser that has already left must not keep its session open.
func (s *Server) endSession(ctx context.Context, token string) error {
	if err := s.auth.RevokeSession(ctx, token); err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.auth.RevokeSession(ctx, token)
}

func (s *Server) handle2FASetup(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !canChangeSecondFactor(user) {
		writeError(w, http.StatusForbidden, "Sign in with a password session to configure 2FA")
		return
	}
	var body struct {
		CurrentCode string `json:"current_code"`
		Password    string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// The first authenticator needs the current password so a stolen session alone cannot lock the owner out.
	if !user.TOTPEnabled && !s.confirmSecondFactorChange(w, r, user, body.Password, "") {
		return
	}
	// An active authenticator can only be replaced by someone who holds it: the session alone is
	// not enough. Wrong codes count against the sign-in limiter like a failed login.
	if user.TOTPEnabled {
		ipKey := ""
		if s.hosting != nil {
			ipKey = s.hosting.clientIP(r).String()
		}
		if s.loginRL != nil {
			if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(waitSec))
				writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many verification attempts. Try again in %d seconds.", waitSec))
				return
			}
		}
		if err := s.auth.ConfirmCurrentTOTP(r.Context(), user.ID, body.CurrentCode); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"detail": err.Error(), "code": "current_code_required"})
			return
		}
		if s.loginRL != nil {
			s.loginRL.ForgiveAndResetUser(ipKey, s.signInLimitName(r, user.Username), user.Username)
		}
	}
	secret, uri, err := s.auth.SetupTOTP(r.Context(), user.ID, user.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to initialize 2FA")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"secret":      secret,
		"otpauth_uri": uri,
	})
}

func (s *Server) handle2FAVerify(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !canChangeSecondFactor(user) {
		writeError(w, http.StatusForbidden, "Sign in with a password session to verify 2FA")
		return
	}
	ipKey := ""
	if s.hosting != nil {
		ipKey = s.hosting.clientIP(r).String()
	}
	if s.loginRL != nil {
		if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many verification attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	keepToken := ""
	if c, cerr := r.Cookie(auth.SessionCookieName); cerr == nil {
		keepToken = c.Value
	}
	if err := s.auth.VerifyAndEnableTOTP(r.Context(), user.ID, body.Code, keepToken); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.loginRL != nil {
		s.loginRL.ForgiveAndResetUser(ipKey, s.signInLimitName(r, user.Username), user.Username)
	}
	_, _ = s.events.Publish(r.Context(), "auth.2fa_enabled", map[string]any{"username": user.Username}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"totp_enabled": true})
}

func (s *Server) handle2FADisable(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !canChangeSecondFactor(user) {
		writeError(w, http.StatusForbidden, "Sign in with a password session to disable 2FA")
		return
	}
	if !user.TOTPEnabled {
		writeError(w, http.StatusBadRequest, "Two-factor authentication is not enabled")
		return
	}
	var body struct {
		Password    string `json:"password"`
		CurrentCode string `json:"current_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ipKey := s.passkeyClientIP(r)
	if s.loginRL != nil {
		if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many verification attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	keepToken := ""
	if c, cerr := r.Cookie(auth.SessionCookieName); cerr == nil {
		keepToken = c.Value
	}
	if err := s.auth.DisableTOTP(r.Context(), user.ID, body.Password, body.CurrentCode, keepToken); err != nil {
		if errors.Is(err, auth.ErrTOTPNotEnabled) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"detail": err.Error(), "code": "reconfirm_failed"})
		return
	}
	if s.loginRL != nil {
		s.loginRL.ForgiveAndResetUser(ipKey, s.signInLimitName(r, user.Username), user.Username)
	}
	_, _ = s.events.Publish(r.Context(), "auth.2fa_disabled", map[string]any{"username": user.Username}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"totp_enabled": false})
}

func (s *Server) handleGenerateRecoveryKey(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if !canChangeSecondFactor(user) {
		writeError(w, http.StatusForbidden, "Sign in with a password session to generate a recovery key")
		return
	}
	var body struct {
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if !s.confirmSecondFactorChange(w, r, user, body.Password, body.TOTPCode) {
		return
	}
	key, err := s.auth.GenerateRecoveryKey(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate recovery key")
		return
	}
	_, _ = s.events.Publish(r.Context(), "auth.recovery_key_generated", map[string]any{"username": user.Username}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]string{
		"recovery_key": key,
		"note":         "Store this recovery key safely — it is only shown once.",
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := s.endSession(r.Context(), c.Value); err != nil {
			log.Printf("[auth] sign-out could not be saved: %v", err)
			writeError(w, http.StatusInternalServerError, "could not sign out")
			return
		}
	}
	secureCookie := s.cfg.CookieSecure
	if s.hosting != nil {
		secureCookie = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookie,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.buildAuthMePayload(r.Context(), user))
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your password session to create API keys.")
		return
	}
	var body struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	prefix, fullKey, err := s.auth.CreateAPIKey(r.Context(), user.ID, body.Name, body.Scopes)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create API key")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"prefix":  prefix,
		"api_key": fullKey,
		"note":    "Store this key securely; it will only be shown once.",
	})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.auth.ListAPIKeys(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list API keys")
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	prefix := strings.TrimSpace(r.PathValue("prefix"))
	if err := s.auth.RevokeAPIKey(r.Context(), prefix); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke API key")
		return
	}
	_, _ = s.events.Publish(r.Context(), "auth.api_key_revoked", map[string]any{"prefix": prefix}, "api_key", prefix)
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// refuseUnsignedOwner answers 403 when the caller is the owner only because of where they are, or
// because they typed a short household PIN: neither may leave behind access that works from anywhere.
func refuseUnsignedOwner(w http.ResponseWriter, r *http.Request) bool {
	caller, ok := auth.UserFromContext(r.Context())
	if ok && caller != nil && caller.AuthMethod != "local_bypass" && caller.AuthMethod != "no_auth" && caller.AuthMethod != "pin_session" {
		return false
	}
	writeError(w, http.StatusForbidden, "Sign in with your owner password session to make this change.")
	return true
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if s.getAuthMode() == "no_auth" {
		writeError(w, http.StatusBadRequest, "External accounts are disabled while login is turned off. Re-enable Login Mode in Settings → General first.")
		return
	}
	if refuseUnsignedOwner(w, r) {
		return
	}
	var body struct {
		Username          string `json:"username"`
		Email             string `json:"email"`
		Password          string `json:"password"`
		Role              string `json:"role"`
		WeeklyQuota       *int   `json:"weekly_quota"`
		QuotaPeriod       string `json:"quota_period"`
		MaxStreams        int    `json:"max_streams"`
		ExpiresAt         string `json:"expires_at"`
		AutoApprove       bool   `json:"auto_approve"`
		CanStreamOnDemand bool   `json:"can_stream_ondemand"`
		CanDownload       bool   `json:"can_download"`
		CanViewPhotos     bool   `json:"can_view_photos"`
		MaxRating         string `json:"max_rating"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if caller, ok := auth.UserFromContext(r.Context()); ok && caller != nil && caller.AuthMethod != "session" && strings.EqualFold(strings.TrimSpace(body.Role), "owner") {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to create another owner account.")
		return
	}
	quota := 5
	if body.WeeklyQuota != nil {
		quota = *body.WeeklyQuota
	} else if opts, err := s.requests.Options(r.Context()); err == nil {
		quota = opts.DefaultWeeklyQuota
	}
	in := auth.CreateUserInput{
		Username:          body.Username,
		Email:             body.Email,
		Password:          body.Password,
		Role:              body.Role,
		WeeklyQuota:       quota,
		QuotaPeriod:       body.QuotaPeriod,
		MaxStreams:        body.MaxStreams,
		ExpiresAt:         body.ExpiresAt,
		AutoApprove:       body.AutoApprove,
		CanStreamOnDemand: body.CanStreamOnDemand,
		CanDownload:       body.CanDownload,
		CanViewPhotos:     body.CanViewPhotos,
		MaxRating:         body.MaxRating,
	}
	created, err := s.auth.CreateHouseholdUser(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.created", map[string]any{"username": created.Username, "role": created.Role}, "user", strconv.FormatInt(created.ID, 10))
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	if refuseUnsignedOwner(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	in, ok := decodeUserUpdate(w, r)
	if !ok {
		return
	}
	var targetRole string
	_ = s.db.ReadMain().QueryRowContext(r.Context(), "SELECT role FROM users WHERE id = ?", id).Scan(&targetRole)
	caller, hasCaller := auth.UserFromContext(r.Context())
	if (!hasCaller || caller == nil || caller.AuthMethod != "session") &&
		(strings.EqualFold(strings.TrimSpace(targetRole), "owner") || (in.Role != nil && strings.EqualFold(strings.TrimSpace(*in.Role), "owner"))) {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to modify or promote an owner account.")
		return
	}
	if err := s.auth.UpdateHouseholdUser(r.Context(), id, in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	disabled := in.Disabled != nil && *in.Disabled
	demotedToKid := in.Role != nil && strings.EqualFold(strings.TrimSpace(*in.Role), "kid")
	expired := s.isUserHardExpired(r.Context(), id)
	if s.ondemand != nil && (disabled || demotedToKid || expired || (in.CanStreamOnDemand != nil && !*in.CanStreamOnDemand)) {
		s.ondemand.StopUserSessions(id)
	}
	if disabled || demotedToKid || expired {
		if s.liveTranscode != nil {
			s.liveTranscode.StopUserSessions(id)
		}
		s.stopUserWatchStreams(id)
	}
	if disabled || demotedToKid || expired || (in.CanDownload != nil && !*in.CanDownload) {
		s.cancelUserDownloads(id)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if refuseUnsignedOwner(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var targetRole string
	_ = s.db.ReadMain().QueryRowContext(r.Context(), "SELECT role FROM users WHERE id = ?", id).Scan(&targetRole)
	if caller, hasCaller := auth.UserFromContext(r.Context()); (!hasCaller || caller == nil || caller.AuthMethod != "session") && strings.EqualFold(strings.TrimSpace(targetRole), "owner") {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to delete an owner account.")
		return
	}
	if err := s.auth.DeleteHouseholdUser(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.ondemand != nil {
		s.ondemand.StopUserSessions(id)
	}
	if s.liveTranscode != nil {
		s.liveTranscode.StopUserSessions(id)
	}
	s.stopUserWatchStreams(id)
	s.cancelUserDownloads(id)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleRevokeUserSessions(w http.ResponseWriter, r *http.Request) {
	caller, ok := mustUser(w, r)
	if !ok {
		return
	}
	if caller.Role != "owner" || caller.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to revoke user sessions.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var revokedSessions int64
	if id == caller.ID {
		c, cerr := r.Cookie(auth.SessionCookieName)
		if cerr != nil || c.Value == "" {
			writeError(w, http.StatusForbidden, "Sign in with your owner password session to revoke user sessions.")
			return
		}
		revokedSessions, err = s.auth.RevokeOtherSessions(r.Context(), id, c.Value)
	} else {
		revokedSessions, err = s.auth.RevokeAllUserSessions(r.Context(), id)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke user sessions")
		return
	}
	revokedDevices, _ := s.auth.RevokeUserWatchDevices(r.Context(), id)
	var revokedAPIKeys int64
	if id != caller.ID {
		revokedAPIKeys, _ = s.auth.RevokeAllUserAPIKeys(r.Context(), id)
		if s.ondemand != nil {
			s.ondemand.StopUserSessions(id)
		}
		if s.liveTranscode != nil {
			s.liveTranscode.StopUserSessions(id)
		}
		s.stopUserWatchStreams(id)
		s.cancelUserDownloads(id)
	}
	_, _ = s.events.Publish(r.Context(), "user.sessions_revoked", map[string]any{
		"user_id":          id,
		"by":               caller.Username,
		"revoked_sessions": revokedSessions,
		"revoked_devices":  revokedDevices,
		"revoked_api_keys": revokedAPIKeys,
	}, "user", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"revoked_sessions": revokedSessions,
		"revoked_devices":  revokedDevices,
		"revoked_api_keys": revokedAPIKeys,
	})
}

func (s *Server) handleListKidAllowlist(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	list, err := s.auth.ListKidsAllowlist(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleAddKidAllowlist(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	owner, _ := auth.UserFromContext(r.Context())
	var body struct {
		MediaType string `json:"media_type"`
		TMDBID    int64  `json:"tmdb_id"`
		Title     string `json:"title"`
		Year      int    `json:"year"`
		PosterURL string `json:"poster_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if full, cerr := s.kidPicksFull(r.Context(), id, body.MediaType, body.TMDBID); cerr != nil {
		writeError(w, http.StatusInternalServerError, "could not check this child's picks, try again")
		return
	} else if full {
		writeError(w, http.StatusConflict, fmt.Sprintf("This child already has %d picks, the most allowed. Remove some before adding more.", maxKidPicks))
		return
	}
	added, err := s.auth.AddKidsAllowlist(r.Context(), id, body.MediaType, body.TMDBID, body.Title, body.Year, body.PosterURL, owner.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.syncKidTitlesFromPicks(r.Context(), id)
	writeJSON(w, http.StatusCreated, added)
}

func (s *Server) handleDeleteKidAllowlist(w http.ResponseWriter, r *http.Request) {
	kidID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || kidID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	eid, err := strconv.ParseInt(r.PathValue("entryId"), 10, 64)
	if err != nil || eid <= 0 {
		writeError(w, http.StatusBadRequest, "invalid entry id")
		return
	}
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		var pickType string
		var pickTMDB int64
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COALESCE(media_type, ''), COALESCE(tmdb_id, 0) FROM kids_allowlist WHERE id = ? AND kid_user_id = ?", eid, kidID,
		).Scan(&pickType, &pickTMDB); err != nil {
			return err
		}
		res, err := tx.ExecContext(r.Context(), "DELETE FROM kids_allowlist WHERE id = ? AND kid_user_id = ?", eid, kidID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return sql.ErrNoRows
		}
		return dropKidTitlesForPickTx(r.Context(), tx, kidID, pickType, pickTMDB)
	}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "allowlist entry not found for this user")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.stopKidStreamsOffAllowlist(r.Context(), kidID)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// stopKidStreamsOffAllowlist ends a child's on-demand streams of titles no longer on their list.
func (s *Server) stopKidStreamsOffAllowlist(ctx context.Context, kidID int64) {
	if s.ondemand == nil {
		return
	}
	// The list is already changed, so finish even if the owner's browser has gone away.
	ctx = context.WithoutCancel(ctx)
	kid := &auth.User{ID: kidID}
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT role FROM users WHERE id = ?", kidID).Scan(&kid.Role); err != nil || kid.Role != "kid" {
		return
	}
	watchingAllowed := false
	for _, sess := range s.ondemand.ListSessions(ctx, kidID, false) {
		if s.kidCanAccessLibraryTitle(ctx, kid, sess.MediaType, sess.TitleID) {
			watchingAllowed = true
			continue
		}
		_ = s.ondemand.StopSession(sess.ID, kidID, false)
	}
	if !watchingAllowed {
		// Also refuses a stream that is still opening and so is not listed yet.
		s.ondemand.StopUserSessions(kidID)
	}
}

func (s *Server) handleAddKidTitleAllowlist(w http.ResponseWriter, r *http.Request) {
	kidID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || kidID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	owner, _ := auth.UserFromContext(r.Context())
	var body struct {
		TitleID int64 `json:"title_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.TitleID <= 0 {
		writeError(w, http.StatusBadRequest, "title_id is required")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(r.Context(),
			"INSERT OR IGNORE INTO kids_title_allowlist (kid_user_id, title_id, added_by, created_at) VALUES (?, ?, ?, ?)",
			kidID, body.TitleID, owner.ID, now,
		); err != nil {
			return err
		}
		return syncWatchViewerForKidTitleTx(r.Context(), tx, kidID, body.TitleID, true)
	}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"kid_user_id": kidID, "title_id": body.TitleID})
}

func (s *Server) handleDeleteKidTitleAllowlist(w http.ResponseWriter, r *http.Request) {
	kidID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	tid, err2 := strconv.ParseInt(r.PathValue("titleId"), 10, 64)
	if err != nil || err2 != nil || kidID <= 0 || tid <= 0 {
		writeError(w, http.StatusBadRequest, "invalid ids")
		return
	}
	if err := s.db.WriteMain(r.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(r.Context(), "DELETE FROM kids_title_allowlist WHERE kid_user_id = ? AND title_id = ?", kidID, tid); err != nil {
			return err
		}
		var mediaType string
		var tmdbID int64
		if err := tx.QueryRowContext(r.Context(), "SELECT COALESCE(media_type, ''), COALESCE(tmdb_id, 0) FROM titles WHERE id = ?", tid).Scan(&mediaType, &tmdbID); err == nil && tmdbID > 0 {
			if _, err := tx.ExecContext(r.Context(), "DELETE FROM kids_allowlist WHERE kid_user_id = ? AND media_type = ? AND tmdb_id = ?", kidID, mediaType, tmdbID); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return syncWatchViewerForKidTitleTx(r.Context(), tx, kidID, tid, false)
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke title allowlist entry")
		return
	}
	s.stopKidStreamsOffAllowlist(r.Context(), kidID)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
