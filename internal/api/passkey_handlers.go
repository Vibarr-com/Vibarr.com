package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
)

const (
	// passkeyBrowserCookie holds a random value that ties an anonymous browser to the passkey
	// challenges it asked for. It grants nothing by itself.
	passkeyBrowserCookie    = "vibarr_passkey"
	passkeyBrowserSecretLen = 43
	passkeyLoginBodyLimit   = 16 << 10
	passkeyCreateBodyLimit  = 64 << 10
	passkeyFailedDetail     = "Passkey sign-in failed. Try again, or sign in with your password."
	passkeyUnavailable      = "Passkeys are not available at this address"
)

func (s *Server) registerPasskeyRoutes() {
	s.handlePublic("GET /api/v1/auth/passkeys/status", s.handlePasskeyStatus)
	s.handlePublic("POST /api/v1/auth/passkeys/login/begin", s.handlePasskeyLoginBegin)
	s.handlePublic("POST /api/v1/auth/passkeys/login/finish", s.handlePasskeyLoginFinish)
	s.handleAuth("GET /api/v1/auth/passkeys", s.handleListPasskeys)
	s.handleAuth("POST /api/v1/auth/passkeys/register/begin", s.handlePasskeyRegisterBegin)
	s.handleAuth("POST /api/v1/auth/passkeys/register/finish", s.handlePasskeyRegisterFinish)
	s.handleAuth("PATCH /api/v1/auth/passkeys/{id}", s.handleRenamePasskey)
	s.handleAuth("DELETE /api/v1/auth/passkeys/{id}", s.handleDeletePasskey)
	s.handleOwner("POST /api/v1/auth/passkeys/address-impact", s.handlePasskeyAddressImpact)
}

// allTrustedOrigins returns the saved trusted origins plus those from VIBARR_TRUSTED_ORIGINS.
func (h *hostingState) allTrustedOrigins() []string {
	cfgOrigins := h.getConfig().TrustedOrigins
	envValid := parseEnvTrustedOrigins(os.Getenv("VIBARR_TRUSTED_ORIGINS"))
	if len(envValid) == 0 {
		return cfgOrigins
	}
	out := make([]string, 0, len(cfgOrigins)+len(envValid))
	out = append(out, cfgOrigins...)
	out = append(out, envValid...)
	return out
}

// passkeyOriginOf turns a configured origin into the exact form a browser reports, and says
// whether passkeys can exist there: browsers only allow them on https, or on http://localhost,
// and the relying-party ID has to be a host name, never an IP address.
func passkeyOriginOf(raw string) (origin, host string, ok bool) {
	u, err := url.Parse(strings.ToLower(strings.TrimSpace(raw)))
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	host = u.Hostname()
	if host == "" || strings.ContainsAny(host, ":%") {
		return "", "", false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", "", false
	}
	port := u.Port()
	switch u.Scheme {
	case "https":
		if port == "443" {
			port = ""
		}
	case "http":
		if host != "localhost" {
			return "", "", false
		}
		if port == "80" {
			port = ""
		}
	default:
		return "", "", false
	}
	origin = u.Scheme + "://" + host
	if port != "" {
		origin += ":" + port
	}
	return origin, host, true
}

// passkeyOriginsFrom lists the addresses passkeys work at for a set of trusted origins, plus
// http://localhost on the listening port for use on the machine Vibarr runs on.
func passkeyOriginsFrom(trusted []string, listenPort int) map[string]string {
	out := map[string]string{}
	for _, raw := range trusted {
		if origin, host, ok := passkeyOriginOf(raw); ok {
			out[origin] = host
		}
	}
	if listenPort > 0 {
		if origin, host, ok := passkeyOriginOf("http://localhost:" + strconv.Itoa(listenPort)); ok {
			out[origin] = host
		}
	}
	return out
}

// passkeyOrigins maps every address passkeys work at to its relying-party ID. It is built only
// from configuration the owner controls, never from a request.
func (s *Server) passkeyOrigins() map[string]string {
	var trusted []string
	if s.hosting != nil {
		trusted = s.hosting.allTrustedOrigins()
	}
	port := 0
	if s.cfg != nil {
		port = s.cfg.Port
	}
	return passkeyOriginsFrom(trusted, port)
}

// passkeyRelyingParty picks the configured address a browser says it is on. An address that is
// not configured gets no relying party, so a caller-chosen host can never mint or use a passkey.
func (s *Server) passkeyRelyingParty(claimed string) (auth.PasskeyRelyingParty, bool) {
	if claimed == "" || len(claimed) > 300 {
		return auth.PasskeyRelyingParty{}, false
	}
	host, ok := s.passkeyOrigins()[claimed]
	if !ok {
		return auth.PasskeyRelyingParty{}, false
	}
	return auth.PasskeyRelyingParty{ID: host, Origin: claimed}, true
}

func (s *Server) passkeyOriginAllowed(origin string) bool {
	_, ok := s.passkeyOrigins()[origin]
	return ok
}

func (s *Server) passkeyAddressList() []string {
	origins := s.passkeyOrigins()
	out := make([]string, 0, len(origins))
	for o := range origins {
		out = append(out, o)
	}
	sortStrings(out)
	return out
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func (s *Server) passkeyClientIP(r *http.Request) string {
	if s.hosting == nil {
		return ""
	}
	return s.hosting.clientIP(r).String()
}

func (s *Server) setPasskeyBrowserCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	secure := s.cfg.CookieSecure
	if s.hosting != nil {
		secure = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     passkeyBrowserCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	})
}

func passkeyBrowserSecret(r *http.Request) string {
	c, err := r.Cookie(passkeyBrowserCookie)
	if err != nil || len(c.Value) != passkeyBrowserSecretLen {
		return ""
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(c.Value); err != nil {
		return ""
	}
	return c.Value
}

func writePasskeyError(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail, "code": code})
}

// passkeyAccount returns the signed-in user when the account may hold passkeys: a member or owner
// in a browser session. Kid profiles, API keys and proxy or LAN-bypass identities may not.
func passkeyAccount(w http.ResponseWriter, r *http.Request) (*auth.User, string, bool) {
	user, ok := mustUser(w, r)
	if !ok {
		return nil, "", false
	}
	if user.Role == "kid" {
		writePasskeyError(w, http.StatusForbidden, "passkeys_not_for_kids", "Passkeys are not available for Child profiles")
		return nil, "", false
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if user.AuthMethod != "session" || err != nil || c.Value == "" {
		writePasskeyError(w, http.StatusForbidden, "passkeys_need_session", "Sign in with your password to manage passkeys")
		return nil, "", false
	}
	return user, c.Value, true
}

func (s *Server) handlePasskeyStatus(w http.ResponseWriter, r *http.Request) {
	rp, available := s.passkeyRelyingParty(r.URL.Query().Get("origin"))
	here, anywhere, err := s.auth.PasskeyPresence(r.Context(), rp.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "database error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"available":     available,
		"enrolled_here": available && here,
		"enrolled":      anywhere,
	})
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	rp, ok := s.passkeyRelyingParty(r.Header.Get("Origin"))
	if !ok {
		writePasskeyError(w, http.StatusBadRequest, "passkey_unavailable", passkeyUnavailable)
		return
	}
	secret := passkeyBrowserSecret(r)
	if secret == "" {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			writeError(w, http.StatusInternalServerError, "could not start passkey sign-in")
			return
		}
		secret = base64.RawURLEncoding.EncodeToString(raw)
	}
	opts, err := s.auth.BeginPasskeyLogin(s.passkeyClientIP(r), secret, rp)
	if err != nil {
		if errors.Is(err, auth.ErrPasskeyBusy) {
			w.Header().Set("Retry-After", "30")
			writePasskeyError(w, http.StatusTooManyRequests, "passkey_busy", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "could not start passkey sign-in")
		return
	}
	s.setPasskeyBrowserCookie(w, r, secret, 2*int(auth.PasskeyCeremonyTTL.Seconds()))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, opts)
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ceremony   string                         `json:"ceremony"`
		Credential auth.PasskeyCredentialResponse `json:"credential"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, passkeyLoginBodyLimit)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	ipKey := s.passkeyClientIP(r)
	// The limiter key is derived from the credential ID in the request, so it behaves the same
	// whether or not that credential exists. The attempt is counted before any signature work.
	credKey, _ := auth.PasskeyCredentialKey(body.Credential)
	if s.loginRL != nil {
		if ok, waitSec := s.loginRL.Acquire(ipKey, credKey); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed login attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	login, err := s.auth.FinishPasskeyLogin(r.Context(), body.Ceremony, passkeyBrowserSecret(r), s.passkeyOriginAllowed, body.Credential)
	if errors.Is(err, auth.ErrPasskeyCeremony) {
		// A stale challenge says nothing about any credential and is not a guess at one.
		if s.loginRL != nil {
			s.loginRL.Forgive(ipKey, credKey)
		}
		writePasskeyError(w, http.StatusBadRequest, "passkey_expired", err.Error())
		return
	}
	if err != nil {
		if login != nil && errors.Is(err, auth.ErrPasskeyCounter) {
			_, _ = s.events.Publish(r.Context(), "auth.passkey_blocked", map[string]any{
				"username": login.User.Username, "passkey": login.Passkey.Name, "address": login.Passkey.Origin,
				"reason": err.Error(),
			}, "user", strconv.FormatInt(login.User.ID, 10))
		}
		writePasskeyError(w, http.StatusUnauthorized, "passkey_failed", passkeyFailedDetail)
		return
	}
	if login.User.Role != "owner" && s.isLockdownEnabled(r.Context()) {
		if s.loginRL != nil {
			s.loginRL.Forgive(ipKey, credKey)
		}
		writeLockdownError(w)
		return
	}
	token, err := s.auth.CreateSession(r.Context(), login.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	if s.loginRL != nil {
		s.loginRL.ForgiveAndResetUser(ipKey, credKey, credKey)
	}
	// Answer with the account as the new session sees it, the same as a password sign-in does.
	user := login.User
	if full, verr := s.auth.VerifySession(r.Context(), token); verr == nil {
		user = full
	}
	s.endReplacedSession(r)
	s.setSessionCookie(w, r, token)
	s.markHouseholdBrowser(w, r, user)
	s.setPasskeyBrowserCookie(w, r, "", -1)
	_, _ = s.events.Publish(r.Context(), "auth.passkey_used", map[string]any{
		"username": login.User.Username, "passkey": login.Passkey.Name, "address": login.Passkey.Origin,
	}, "user", strconv.FormatInt(login.User.ID, 10))
	writeJSON(w, http.StatusOK, s.buildAuthMePayload(r.Context(), user))
}

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	user, _, ok := passkeyAccount(w, r)
	if !ok {
		return
	}
	items, err := s.auth.ListPasskeys(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list passkeys")
		return
	}
	rp, available := s.passkeyRelyingParty(r.URL.Query().Get("origin"))
	writeJSON(w, http.StatusOK, map[string]any{
		"items":     s.describePasskeys(items, rp, available),
		"limit":     auth.PasskeyMaxPerUser,
		"available": available,
		"addresses": s.passkeyAddressList(),
	})
}

// passkeyView is a stored passkey plus where it stands against the current configuration.
type passkeyView struct {
	auth.Passkey
	UsableHere     bool `json:"usable_here"`
	AddressTrusted bool `json:"address_trusted"`
}

func (s *Server) describePasskeys(items []auth.Passkey, here auth.PasskeyRelyingParty, available bool) []passkeyView {
	trustedHosts := map[string]bool{}
	for _, host := range s.passkeyOrigins() {
		trustedHosts[host] = true
	}
	out := make([]passkeyView, 0, len(items))
	for _, pk := range items {
		out = append(out, passkeyView{
			Passkey:        pk,
			UsableHere:     available && pk.RPID == here.ID && !pk.CloneWarning,
			AddressTrusted: trustedHosts[pk.RPID],
		})
	}
	return out
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	user, sessionToken, ok := passkeyAccount(w, r)
	if !ok {
		return
	}
	rp, ok := s.passkeyRelyingParty(r.Header.Get("Origin"))
	if !ok {
		writePasskeyError(w, http.StatusBadRequest, "passkey_unavailable", passkeyUnavailable)
		return
	}
	var body struct {
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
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
	if err := s.auth.ConfirmIdentity(r.Context(), user.ID, body.Password, body.TOTPCode); err != nil {
		detail := "Current password is not correct"
		if user.TOTPEnabled {
			detail = "A fresh 6-digit authenticator code is required while two-factor authentication is enabled"
		}
		writePasskeyError(w, http.StatusForbidden, "reconfirm_failed", detail)
		return
	}
	if s.loginRL != nil {
		s.loginRL.Forgive(ipKey, s.signInLimitName(r, user.Username))
	}
	opts, err := s.auth.BeginPasskeyRegistration(r.Context(), user, sessionToken, rp)
	if err != nil {
		s.writePasskeyRegistrationError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, opts)
}

func (s *Server) writePasskeyRegistrationError(w http.ResponseWriter, err error) {
	var refused *auth.PasskeyError
	switch {
	case errors.Is(err, auth.ErrPasskeyBusy):
		w.Header().Set("Retry-After", "30")
		writePasskeyError(w, http.StatusTooManyRequests, "passkey_busy", err.Error())
	case errors.Is(err, auth.ErrPasskeyCeremony):
		writePasskeyError(w, http.StatusBadRequest, "passkey_expired", err.Error())
	case errors.Is(err, auth.ErrPasskeyLimit):
		writePasskeyError(w, http.StatusConflict, "passkey_limit", fmt.Sprintf("This account already has %d passkeys. Remove one before adding another.", auth.PasskeyMaxPerUser))
	case errors.Is(err, auth.ErrPasskeyDuplicate):
		writePasskeyError(w, http.StatusConflict, "passkey_duplicate", "This passkey is already registered")
	case errors.Is(err, auth.ErrPasskeyNotAllowed):
		writePasskeyError(w, http.StatusForbidden, "passkeys_need_session", "Passkeys are not available for this account")
	case errors.Is(err, auth.ErrPasskeyAlgorithm):
		writePasskeyError(w, http.StatusBadRequest, "passkey_algorithm", "This device creates a kind of passkey Vibarr does not support (supported: ES256, EdDSA with Ed25519, RS256)")
	case errors.As(err, &refused):
		writePasskeyError(w, http.StatusBadRequest, "passkey_rejected", "The passkey could not be verified: "+refused.Reason)
	default:
		writeError(w, http.StatusInternalServerError, "could not save the passkey")
	}
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	user, sessionToken, ok := passkeyAccount(w, r)
	if !ok {
		return
	}
	var body struct {
		Ceremony   string                         `json:"ceremony"`
		Name       string                         `json:"name"`
		Credential auth.PasskeyCredentialResponse `json:"credential"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, passkeyCreateBodyLimit)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	pk, err := s.auth.FinishPasskeyRegistration(r.Context(), user, sessionToken, body.Ceremony, body.Name, s.passkeyOriginAllowed, body.Credential)
	if err != nil {
		s.writePasskeyRegistrationError(w, err)
		return
	}
	_, _ = s.events.Publish(r.Context(), "auth.passkey_added", map[string]any{
		"username": user.Username, "passkey": pk.Name, "address": pk.Origin, "algorithm": pk.Algorithm,
	}, "user", strconv.FormatInt(user.ID, 10))
	rp, available := s.passkeyRelyingParty(pk.Origin)
	writeJSON(w, http.StatusCreated, s.describePasskeys([]auth.Passkey{pk}, rp, available)[0])
}

func passkeyPathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

func (s *Server) handleRenamePasskey(w http.ResponseWriter, r *http.Request) {
	user, _, ok := passkeyAccount(w, r)
	if !ok {
		return
	}
	id, ok := passkeyPathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	pk, err := s.auth.RenamePasskey(r.Context(), user.ID, id, body.Name)
	switch {
	case errors.Is(err, auth.ErrPasskeyNotFound):
		writeError(w, http.StatusNotFound, "passkey not found")
	case errors.Is(err, auth.ErrPasskeyNameRequired):
		writeError(w, http.StatusBadRequest, "Give the passkey a name")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not rename the passkey")
	default:
		writeJSON(w, http.StatusOK, pk)
	}
}

func (s *Server) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	user, sessionToken, ok := passkeyAccount(w, r)
	if !ok {
		return
	}
	id, ok := passkeyPathID(w, r, "id")
	if !ok {
		return
	}
	s.removePasskey(w, r, user.ID, id, user.Username, sessionToken)
}

// removePasskey also signs out the account's other sessions, keeping the one named by keepToken.
func (s *Server) removePasskey(w http.ResponseWriter, r *http.Request, accountID, passkeyID int64, removedBy, keepToken string) {
	pk, signedOut, err := s.auth.DeletePasskey(r.Context(), accountID, passkeyID, keepToken)
	switch {
	case errors.Is(err, auth.ErrPasskeyNotFound):
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	case errors.Is(err, auth.ErrPasskeyOnlySignIn):
		writePasskeyError(w, http.StatusConflict, "passkey_only_sign_in", "This passkey is the only way to sign in to the account, so it cannot be removed")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not remove the passkey")
		return
	}
	_, _ = s.events.Publish(r.Context(), "auth.passkey_removed", map[string]any{
		"username": pk.Username, "passkey": pk.Name, "address": pk.Origin, "removed_by": removedBy,
		"other_sessions_signed_out": signedOut,
	}, "user", strconv.FormatInt(accountID, 10))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "other_sessions_signed_out": signedOut})
}

// handlePasskeyAddressImpact tells the owner, before the trusted origins are changed, which
// existing passkeys would stop working with the proposed list. Nothing is changed or removed:
// a passkey works again as soon as its address is trusted again.
func (s *Server) handlePasskeyAddressImpact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TrustedOrigins []string `json:"trusted_origins"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	proposed, err := validateTrustedOrigins(body.TrustedOrigins)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if envValid := parseEnvTrustedOrigins(os.Getenv("VIBARR_TRUSTED_ORIGINS")); len(envValid) > 0 {
		proposed = append(proposed, envValid...)
	}
	stillTrusted := map[string]bool{}
	for _, host := range passkeyOriginsFrom(proposed, s.cfg.Port) {
		stillTrusted[host] = true
	}
	nowTrusted := map[string]bool{}
	for _, host := range s.passkeyOrigins() {
		nowTrusted[host] = true
	}
	counts, err := s.auth.PasskeyOrigins(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not check passkeys")
		return
	}
	affected := []auth.PasskeyOriginCount{}
	total := 0
	for _, c := range counts {
		_, host, ok := passkeyOriginOf(c.Origin)
		if ok && nowTrusted[host] && !stillTrusted[host] {
			affected = append(affected, c)
			total += c.Count
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"affected": affected, "passkeys": total})
}
