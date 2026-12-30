package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/email"
)

func (s *Server) publicOrigin(r *http.Request) string {
	if s.hosting != nil {
		cfg := s.hosting.getConfig()
		if len(cfg.TrustedOrigins) > 0 && strings.TrimSpace(cfg.TrustedOrigins[0]) != "" {
			return strings.TrimRight(strings.TrimSpace(cfg.TrustedOrigins[0]), "/")
		}
	}
	scheme := "http"
	if r.TLS != nil || (s.hosting != nil && s.hosting.shouldUseSecureCookie(r, false)) {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if !isPlainHostPort(host) {
		host = net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	}
	return scheme + "://" + host
}

// isPlainHostPort reports whether host is a bare host name or IP address with an optional
// port, and nothing else. A link that is shown to the owner or emailed to an invited person is
// built from it, so anything that could smuggle in a path, credentials or markup is refused.
func isPlainHostPort(host string) bool {
	if host == "" || len(host) > 261 {
		return false
	}
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if n, perr := strconv.Atoi(port); perr != nil || n < 1 || n > 65535 {
			return false
		}
		name = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		name = host[1 : len(host)-1]
	}
	if name == "" {
		return false
	}
	if strings.HasPrefix(host, "[") || strings.Contains(name, ":") {
		return net.ParseIP(name) != nil
	}
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.':
		default:
			return false
		}
	}
	return !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "-") && !strings.Contains(name, "..")
}

func (s *Server) publicJoinURL(r *http.Request, code string) string {
	base := ""
	if s.hosting != nil {
		base = s.hosting.getConfig().BaseURL
	}
	return fmt.Sprintf("%s%s/#join/%s", s.publicOrigin(r), base, code)
}

func (s *Server) instanceName(r *http.Request) string {
	var raw string
	if err := s.db.Main.QueryRowContext(r.Context(), "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'instance_name'").Scan(&raw); err == nil {
		var name string
		if json.Unmarshal([]byte(raw), &name) == nil && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return "Vibarr"
}

func (s *Server) hasConfiguredTrustedOrigin() bool {
	if s.hosting == nil {
		return false
	}
	cfg := s.hosting.getConfig()
	for _, o := range cfg.TrustedOrigins {
		if strings.TrimSpace(o) != "" {
			return true
		}
	}
	return false
}

func (s *Server) handleListInvites(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListInvites(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list invites")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"invites":            list,
		"public_origin":      s.publicOrigin(r),
		"has_trusted_origin": s.hasConfiguredTrustedOrigin(),
		"base_url":           s.hosting.getConfig().BaseURL,
		"email_enabled":      s.email != nil && s.email.IsEnabled(r.Context()),
	})
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	if s.getAuthMode() == "no_auth" {
		writeError(w, http.StatusBadRequest, "Invite links and external accounts are disabled while login is turned off. Re-enable Login Mode in Settings → General first.")
		return
	}
	if refuseUnsignedOwner(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	owner, _ := auth.UserFromContext(r.Context())
	var req struct {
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
		ExpiresHours       int    `json:"expires_hours"`
		SendEmail          bool   `json:"send_email"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if req.SendEmail && strings.TrimSpace(req.Email) == "" {
		writeError(w, http.StatusBadRequest, "recipient email is required when send_email is enabled")
		return
	}
	in := auth.CreateInviteInput{
		Label:              req.Label,
		Email:              req.Email,
		Role:               req.Role,
		WeeklyQuota:        req.WeeklyQuota,
		QuotaPeriod:        req.QuotaPeriod,
		AutoApprove:        req.AutoApprove,
		CanStreamOnDemand:  req.CanStreamOnDemand,
		CanDownload:        req.CanDownload,
		CanViewPhotos:      req.CanViewPhotos,
		MaxStreams:         req.MaxStreams,
		AccountExpiresDays: req.AccountExpiresDays,
		MaxRating:          req.MaxRating,
		MaxUses:            req.MaxUses,
		ExpiresHours:       req.ExpiresHours,
	}
	res, err := s.auth.CreateInvite(r.Context(), owner.ID, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	joinURL := s.publicJoinURL(r, res.Code)
	emailSent := false
	emailError := ""
	if req.SendEmail {
		if s.email == nil || !s.email.IsEnabled(r.Context()) {
			emailError = "SMTP email delivery is not enabled — copy and share the invite link manually."
		} else {
			sendRes, sendErr := s.email.SendInvite(r.Context(), email.InviteEmail{
				To:           res.Invite.Email,
				InstanceName: s.instanceName(r),
				JoinURL:      joinURL,
				Role:         res.Invite.Role,
				MaxRating:    res.Invite.MaxRating,
				Label:        res.Invite.Label,
				ExpiresAt:    res.Invite.ExpiresAt,
			})
			if sendErr != nil {
				emailError = sendRes.Detail
				if emailError == "" {
					emailError = email.SanitizeError(sendErr)
				}
			} else {
				emailSent = true
			}
		}
	}
	_, _ = s.events.Publish(r.Context(), "user.invite_created", map[string]any{
		"role": res.Invite.Role, "max_uses": res.Invite.MaxUses, "by": owner.Username, "email_sent": emailSent,
	}, "user_invite", strconv.FormatInt(res.Invite.ID, 10))
	writeJSON(w, http.StatusCreated, map[string]any{
		"invite":      res.Invite,
		"code":        res.Code,
		"join_url":    joinURL,
		"email_sent":  emailSent,
		"email_error": emailError,
	})
}

func (s *Server) handleRevokeInvite(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid invite id")
		return
	}
	if err := s.auth.RevokeInvite(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "invite not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke invite")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": id})
}

func (s *Server) handleRevokeAllInvites(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	if user.Role != "owner" || user.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to revoke all invites.")
		return
	}
	revoked, err := s.auth.RevokeAllInvites(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke invites")
		return
	}
	_, _ = s.events.Publish(r.Context(), "user.invites_revoked_all", map[string]any{
		"by": user.Username, "revoked": revoked,
	}, "user_invite", "all")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
}

func (s *Server) handleLookupInvite(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	ipKey := ""
	if s.hosting != nil {
		ipKey = s.hosting.clientIP(r).String()
	}
	if s.inviteRL != nil {
		// Per-IP only: a shared key would let one attacker lock every invitee out. Invite codes
		// carry 128 bits of entropy, so a global cap adds no brute-force protection.
		if ok, waitSec := s.inviteRL.Acquire(ipKey, ""); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many invite checks. Try again in %d seconds.", waitSec))
			return
		}
	}
	var body struct {
		Code string `json:"code"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	prev, err := s.auth.LookupInvite(r.Context(), body.Code)
	if err != nil {
		writeError(w, http.StatusNotFound, auth.ErrInviteInvalid.Error())
		return
	}
	if s.inviteRL != nil {
		s.inviteRL.Forgive(ipKey, "")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":                true,
		"instance_name":        s.instanceName(r),
		"role":                 prev.Role,
		"max_rating":           prev.MaxRating,
		"label":                prev.Label,
		"expires_at":           prev.ExpiresAt,
		"can_stream_ondemand":  prev.CanStreamOnDemand,
		"can_download":         prev.CanDownload,
		"max_streams":          prev.MaxStreams,
		"quota_period":         prev.QuotaPeriod,
		"account_expires_days": prev.AccountExpiresDays,
	})
}

func (s *Server) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	if s.getAuthMode() == "no_auth" {
		writeError(w, http.StatusForbidden, "External account signups are disabled on this server while authentication is turned off.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	ipKey := ""
	if s.hosting != nil {
		ipKey = s.hosting.clientIP(r).String()
	}
	if s.inviteRL != nil {
		// Per-IP only: a shared key would let one attacker lock every invitee out. Invite codes
		// carry 128 bits of entropy, so a global cap adds no brute-force protection.
		if ok, waitSec := s.inviteRL.Acquire(ipKey, ""); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many signup attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	var in auth.AcceptInviteInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	created, err := s.auth.AcceptInvite(r.Context(), in)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInviteInvalid):
			writeError(w, http.StatusNotFound, auth.ErrInviteInvalid.Error())
		case errors.Is(err, auth.ErrUsernameTaken):
			writeError(w, http.StatusConflict, auth.ErrUsernameTaken.Error())
		default:
			if isInternalStoreErr(err) {
				slog.Warn("invite acceptance store error", "error", err)
				writeError(w, http.StatusInternalServerError, "could not complete signup; please try again")
			} else {
				writeError(w, http.StatusBadRequest, err.Error())
			}
		}
		return
	}

	if s.inviteRL != nil {
		s.inviteRL.Forgive(ipKey, "")
	}
	// Revoke any pre-existing session cookie (prevents session fixation) and sign in the new user.
	if oldCookie, cerr := r.Cookie(auth.SessionCookieName); cerr == nil && oldCookie.Value != "" {
		_ = s.auth.RevokeSession(r.Context(), oldCookie.Value)
	}
	tok, err := s.auth.CreateSession(r.Context(), created.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "account created, but failed to start session")
		return
	}
	s.setSessionCookie(w, r, tok)
	s.markHouseholdBrowser(w, r, &auth.User{ID: created.ID, Role: created.Role})
	_, _ = s.events.Publish(r.Context(), "user.joined", map[string]any{
		"username": created.Username, "role": created.Role,
	}, "user", strconv.FormatInt(created.ID, 10))
	writeJSON(w, http.StatusCreated, map[string]any{
		"user": created,
	})
}
