package api

import (
	"net/http"

	"github.com/vibarr/vibarr/internal/auth"
)

// householdBrowserCookieName marks a browser a member or kid has signed in on. Local network
// bypass never signs such a browser in as the owner, so ending that session shows the sign-in page.
const householdBrowserCookieName = "vibarr_household_device"

func (s *Server) markHouseholdBrowser(w http.ResponseWriter, r *http.Request, u *auth.User) {
	if u == nil || u.IsOwner() {
		return
	}
	if c, err := r.Cookie(householdBrowserCookieName); err == nil && c.Value == "1" {
		return
	}
	secure := s.cfg.CookieSecure
	if s.hosting != nil {
		secure = s.hosting.shouldUseSecureCookie(r, s.cfg.CookieSecure)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     householdBrowserCookieName,
		Value:    "1",
		Path:     "/",
		MaxAge:   400 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func isHouseholdBrowser(r *http.Request) bool {
	_, err := r.Cookie(householdBrowserCookieName)
	return err == nil
}
