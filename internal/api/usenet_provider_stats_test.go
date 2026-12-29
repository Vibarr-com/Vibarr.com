package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestUsenetProviderStatsAreOwnerOnlyAndCarryNoCredentials(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	const user, secret = "acct-user-7731", "pw-never-shown-9921"
	if _, err := srv.Downloads().AddClient(context.Background(), downloads.AddClientInput{
		Name: "Main news", Kind: downloads.ClientKindVibarrUsenet,
		BaseURL: "nntps://news.example.invalid:563?conns=4", Username: user, Secret: secret,
	}); err != nil {
		t.Fatalf("add provider: %v", err)
	}
	const path = "/api/v1/downloads/providers/stats"

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: got %d want 401", rec.Code)
	}
	for name, ck := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d want 403", name, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner: got %d want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, user) || strings.Contains(body, secret) {
		t.Fatalf("the answer must not carry the account's user name or password: %s", body)
	}
	var out struct {
		Providers []map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Providers) != 1 {
		t.Fatalf("expected one provider, got %s", body)
	}
	p := out.Providers[0]
	if p["name"] != "Main news" || p["host"] != "news.example.invalid" || p["tls"] != true {
		t.Fatalf("unexpected provider entry: %v", p)
	}
	for _, key := range []string{"bytes_downloaded", "articles_ok", "articles_missing", "auth_errors", "connection_errors", "avg_bytes_per_sec"} {
		if _, ok := p[key]; !ok {
			t.Fatalf("missing %q in %v", key, p)
		}
	}
}
