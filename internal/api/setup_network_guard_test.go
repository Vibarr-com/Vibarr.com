package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newFreshSetupTestServer(t *testing.T) (*api.Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	return srv, srv.Handler()
}

func doSetupReq(h http.Handler, method, path, body, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Direct localhost and private LAN visits with a local Host header and zero forwarding headers
// can complete first-run setup without hunting for the log token, while DNS-rebinding public Host
// headers, reverse-proxied visits, and public WAN peers still require the one-time setup token.
func TestFirstRunSetupLocalConvenienceAndRebindGuard(t *testing.T) {
	t.Setenv("VIBARR_SETUP_TOKEN", "")
	_, h := newFreshSetupTestServer(t)

	// Rebound public Host header on loopback MUST still require the token.
	rebindHdr := map[string]string{"Host": "attacker.example.com"}
	var st map[string]any
	rec := doSetupReq(h, http.MethodGet, "/api/v1/auth/status", "", "127.0.0.1:43210", rebindHdr)
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("auth/status = %d %s", rec.Code, rec.Body.String())
	}
	if st["setup_required"] != true || st["setup_token_required"] != true {
		t.Errorf("rebound host auth/status = %v, want setup_token_required=true", st)
	}
	rec = doSetupReq(h, http.MethodPost, "/api/v1/auth/setup", `{"username":"attacker","password":"StrongPassword!1"}`, "127.0.0.1:43210", rebindHdr)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rebound host setup without token = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Direct localhost and private LAN visits do not require the token.
	for _, tc := range []struct{ name, peer, host string }{
		{"this machine", "127.0.0.1:43210", "localhost:9705"},
		{"home network", "192.168.1.50:43210", "192.168.1.10:9705"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var localSt map[string]any
			r := doSetupReq(h, http.MethodGet, "/api/v1/auth/status", "", tc.peer, map[string]string{"Host": tc.host})
			if err := json.Unmarshal(r.Body.Bytes(), &localSt); err != nil {
				t.Fatalf("auth/status = %d %s", r.Code, r.Body.String())
			}
			if localSt["setup_required"] != true || localSt["setup_token_required"] != false {
				t.Errorf("direct local auth/status = %v, want setup_token_required=false", localSt)
			}
		})
	}

	// Direct localhost setup completes cleanly without a token.
	rec = doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
		`{"username":"owner","password":"StrongPassword!1"}`,
		"127.0.0.1:43210", map[string]string{"Host": "localhost:9705"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("direct local setup without token = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func TestSetupTokenIsMadeAgainWhenTheAccountsAreGone(t *testing.T) {
	t.Setenv("VIBARR_SETUP_TOKEN", "")
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	if _, err := authSvc.CreateOwner(t.Context(), "owner", "StrongPassword!1"); err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	if tok := srv.SetupToken(); tok != "" {
		t.Fatalf("setup token with an owner = %q, want none", tok)
	}
	if err := dbm.WriteMain(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "DELETE FROM users")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	doSetupReq(srv.Handler(), http.MethodGet, "/api/v1/auth/status", "", "127.0.0.1:43210", nil)
	if srv.SetupToken() == "" {
		t.Fatal("the setup asks for a token, but none exists")
	}
}

func TestFirstRunSetupRemoteAndProxiedRequireToken(t *testing.T) {
	const fixedToken = "test-one-time-setup-token-0123456789abcdef"
	t.Setenv("VIBARR_SETUP_TOKEN", fixedToken)

	_, h := newFreshSetupTestServer(t)

	cases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
	}{
		{
			name:       "public WAN IP",
			remoteAddr: "203.0.113.10:54321",
		},
		{
			name:       "proxied via X-Forwarded-For",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.10"},
		},
		{
			name:       "tunneled via CF-Connecting-IP",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"CF-Connecting-IP": "198.51.100.7"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stRec := doSetupReq(h, http.MethodGet, "/api/v1/auth/status", "", tc.remoteAddr, tc.headers)
			if stRec.Code != http.StatusOK {
				t.Fatalf("auth/status = %d %s", stRec.Code, stRec.Body.String())
			}
			if strings.Contains(stRec.Body.String(), fixedToken) {
				t.Fatalf("auth/status leaked setup token in response body")
			}
			var st map[string]any
			if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
				t.Fatalf("decode auth/status: %v", err)
			}
			if st["setup_token_required"] != true {
				t.Fatalf("setup_token_required = %v, want true", st["setup_token_required"])
			}

			// Missing token must be rejected.
			noTok := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup", `{"username":"attacker","password":"StrongPassword!1"}`, tc.remoteAddr, tc.headers)
			if noTok.Code != http.StatusForbidden {
				t.Fatalf("remote setup without token = %d %s, want 403", noTok.Code, noTok.Body.String())
			}

			// Wrong token must be rejected.
			badTok := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup", `{"username":"attacker","password":"StrongPassword!1","setup_token":"wrong-token"}`, tc.remoteAddr, tc.headers)
			if badTok.Code != http.StatusForbidden {
				t.Fatalf("remote setup with wrong token = %d %s, want 403", badTok.Code, badTok.Body.String())
			}
		})
	}

	// Valid token over a proxied/public connection must succeed.
	okRec := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
		`{"username":"owner","password":"StrongPassword!1","setup_token":"`+fixedToken+`"}`,
		"203.0.113.10:54321", nil)
	if okRec.Code != http.StatusCreated {
		t.Fatalf("remote setup with valid token = %d %s, want 201", okRec.Code, okRec.Body.String())
	}

	// Reusing the token after owner creation must be refused.
	again := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
		`{"username":"owner2","password":"StrongPassword!1","setup_token":"`+fixedToken+`"}`,
		"203.0.113.10:54321", nil)
	if again.Code != http.StatusForbidden {
		t.Fatalf("second setup after completion = %d %s, want 403", again.Code, again.Body.String())
	}
}

func TestFirstRunSetupRejectsOversizedBodyAndRateLimitsBruteForce(t *testing.T) {
	t.Setenv("VIBARR_SETUP_TOKEN", "test-one-time-setup-token-0123456789abcdef")
	_, h := newFreshSetupTestServer(t)

	// >16 KiB body must be rejected before owner creation.
	bigPad := strings.Repeat("a", 20*1024)
	bigRec := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
		`{"username":"owner","password":"StrongPassword!1","setup_token":"`+bigPad+`"}`,
		"127.0.0.1:43210", nil)
	if bigRec.Code != http.StatusRequestEntityTooLarge && bigRec.Code != http.StatusBadRequest {
		t.Fatalf("oversized setup body = %d %s, want 413 or 400", bigRec.Code, bigRec.Body.String())
	}

	// Repeated wrong setup tokens from the same remote IP must be rate-limited.
	got429 := false
	for i := 0; i < 15; i++ {
		rec := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
			`{"username":"attacker","password":"StrongPassword!1","setup_token":"guess"}`,
			"203.0.113.99:55555", nil)
		if rec.Code == http.StatusTooManyRequests {
			got429 = true
			if rec.Header().Get("Retry-After") == "" {
				t.Errorf("429 response missing Retry-After header")
			}
			break
		}
	}
	if !got429 {
		t.Fatalf("expected 429 Too Many Requests after repeated wrong remote setup tokens")
	}
}

func TestFirstRunSetupRandomTokenHeaderAndZeroedOnCompletion(t *testing.T) {
	t.Setenv("VIBARR_SETUP_TOKEN", "")
	srv, h := newFreshSetupTestServer(t)

	tok := srv.SetupToken()
	if len(tok) != 32 {
		t.Fatalf("generated setup token len = %d, want 32 hex chars", len(tok))
	}

	okRec := doSetupReq(h, http.MethodPost, "/api/v1/auth/setup",
		`{"username":"owner","password":"StrongPassword!1"}`,
		"203.0.113.55:44444",
		map[string]string{"X-Vibarr-Setup-Token": tok})
	if okRec.Code != http.StatusCreated {
		t.Fatalf("remote setup with X-Vibarr-Setup-Token header = %d %s, want 201", okRec.Code, okRec.Body.String())
	}
	if after := srv.SetupToken(); after != "" {
		t.Fatalf("SetupToken() after owner creation = %q, want empty", after)
	}
}
