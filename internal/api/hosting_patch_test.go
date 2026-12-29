package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

type hostingReply struct {
	Config struct {
		BaseURL          string   `json:"base_url"`
		TrustedProxies   []string `json:"trusted_proxies"`
		TrustedOrigins   []string `json:"trusted_origins"`
		CookieSecureMode string   `json:"cookie_secure_mode"`
		ProxyAuthHeader  string   `json:"proxy_auth_header"`
		TrustCloudflare  bool     `json:"trust_cloudflare"`
	} `json:"config"`
}

// A hosting PATCH changes only the fields it names. Sending one field must not clear the trusted
// proxies and origins or reset the cookie mode, the sign-in header and the Cloudflare switch.
func TestHostingPatchKeepsFieldsItDoesNotName(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	full := `{"base_url":"/media","trusted_proxies":["10.1.2.3/32","127.0.0.1/32"],"trusted_origins":["https://tv.example.test"],` +
		`"cookie_secure_mode":"always","proxy_auth_header":"X-Forwarded-User","trust_cloudflare":true}`
	if rec := doAs(h, http.MethodPatch, "/api/v1/system/hosting", full, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("full save: %d %s", rec.Code, rec.Body.String())
	}

	rec := doAs(h, http.MethodPatch, "/api/v1/system/hosting", `{"base_url":"/tv"}`, "", ownerC, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("one-field save: %d %s", rec.Code, rec.Body.String())
	}
	check := func(label, raw string) {
		t.Helper()
		var got hostingReply
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		c := got.Config
		if c.BaseURL != "/tv" {
			t.Errorf("%s: base_url = %q, want /tv", label, c.BaseURL)
		}
		if !slices.Equal(c.TrustedProxies, []string{"10.1.2.3/32", "127.0.0.1/32"}) {
			t.Errorf("%s: trusted_proxies = %v, want them kept", label, c.TrustedProxies)
		}
		if !slices.Equal(c.TrustedOrigins, []string{"https://tv.example.test"}) {
			t.Errorf("%s: trusted_origins = %v, want them kept", label, c.TrustedOrigins)
		}
		if c.CookieSecureMode != "always" || c.ProxyAuthHeader != "X-Forwarded-User" || !c.TrustCloudflare {
			t.Errorf("%s: cookie mode %q, header %q, cloudflare %v were reset", label, c.CookieSecureMode, c.ProxyAuthHeader, c.TrustCloudflare)
		}
	}
	check("PATCH reply", rec.Body.String())
	check("GET after PATCH", doAs(h, http.MethodGet, "/tv/api/v1/system/hosting", "", "", ownerC, nil).Body.String())

	// A field that is named is still replaced, including with an empty list.
	rec = doAs(h, http.MethodPatch, "/tv/api/v1/system/hosting", `{"trusted_origins":[]}`, "", ownerC, nil)
	var cleared hostingReply
	if err := json.Unmarshal(rec.Body.Bytes(), &cleared); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("clear origins: %d %v", rec.Code, err)
	}
	if len(cleared.Config.TrustedOrigins) != 0 || len(cleared.Config.TrustedProxies) != 2 {
		t.Errorf("clearing one list: origins %v proxies %v", cleared.Config.TrustedOrigins, cleared.Config.TrustedProxies)
	}
}
