package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
)

// sessionUser returns the signed-in user only when the request carries a browser session. Password
// and session management are never available to API keys, proxy sign-in or the local-network bypass.
func sessionUser(w http.ResponseWriter, r *http.Request) (*auth.User, string, bool) {
	user, ok := mustUser(w, r)
	if !ok {
		return nil, "", false
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if user.AuthMethod != "session" || err != nil || c.Value == "" {
		writeError(w, http.StatusForbidden, "Sign in with your password to manage your password and sessions")
		return nil, "", false
	}
	return user, c.Value, true
}

func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	user, token, ok := sessionUser(w, r)
	if !ok {
		return
	}
	if user.Role == "kid" {
		writeError(w, http.StatusForbidden, "Ask the owner to change this password")
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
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
	if s.loginRL != nil {
		if allowed, waitSec := s.loginRL.Acquire(ipKey, s.signInLimitName(r, user.Username)); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many attempts. Try again in %d seconds.", waitSec))
			return
		}
	}
	signedOut, devicesOut, err := s.auth.ChangePassword(r.Context(), user.ID, body.CurrentPassword, body.NewPassword, token)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrWrongPassword):
			writeError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrPasswordTooLong), errors.Is(err, auth.ErrSamePassword):
			if s.loginRL != nil {
				s.loginRL.Forgive(ipKey, s.signInLimitName(r, user.Username))
			}
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "could not change the password")
		}
		return
	}
	if s.loginRL != nil {
		s.loginRL.ForgiveAndResetUser(ipKey, s.signInLimitName(r, user.Username), user.Username)
	}
	_, _ = s.events.Publish(r.Context(), "auth.password_changed", map[string]any{"username": user.Username, "other_sessions_signed_out": signedOut, "paired_devices_signed_out": devicesOut}, "user", strconv.FormatInt(user.ID, 10))
	resp := map[string]any{"changed": true, "other_sessions_signed_out": signedOut, "paired_devices_signed_out": devicesOut}
	if keys, passkeys, err := s.auth.SignInCredentialCounts(r.Context(), user.ID); err == nil {
		resp["api_keys_still_active"] = keys
		resp["passkeys_still_registered"] = passkeys
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	user, token, ok := sessionUser(w, r)
	if !ok {
		return
	}
	signedOut, err := s.auth.RevokeOtherSessions(r.Context(), user.ID, token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not sign out the other sessions")
		return
	}
	_, _ = s.events.Publish(r.Context(), "auth.other_sessions_signed_out", map[string]any{"username": user.Username, "signed_out": signedOut}, "user", strconv.FormatInt(user.ID, 10))
	writeJSON(w, http.StatusOK, map[string]any{"signed_out": signedOut})
}

func (s *Server) handleSetUserPassword(w http.ResponseWriter, r *http.Request) {
	if refuseUnsignedOwner(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var body struct {
		NewPassword string `json:"new_password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.auth.SetHouseholdPassword(r.Context(), id, body.NewPassword); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "user not found")
		case errors.Is(err, auth.ErrOwnerPasswordProtected):
			writeError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrPasswordTooLong):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "could not set the password")
		}
		return
	}
	if s.ondemand != nil {
		s.ondemand.StopUserSessions(id)
	}
	_, _ = s.events.Publish(r.Context(), "user.password_set", map[string]any{"user_id": id}, "user", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// decodeUserUpdate reads the body of a household user update. A field this route does not change
// is refused, so the answer can never say "updated" for something that was ignored; a password is
// pointed at the route that does change it.
func decodeUserUpdate(w http.ResponseWriter, r *http.Request) (auth.UpdateUserInput, bool) {
	var in auth.UpdateUserInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		detail := "invalid JSON"
		if field, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
			detail = "this route cannot change " + field
			if strings.Contains(field, "password") {
				detail = "a password is not changed here; use POST /api/v1/users/{id}/password"
			}
		}
		writeError(w, http.StatusBadRequest, detail)
		return auth.UpdateUserInput{}, false
	}
	return in, true
}
