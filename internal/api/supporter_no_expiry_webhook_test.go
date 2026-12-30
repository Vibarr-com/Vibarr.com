package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestRenewalWebhookLeavesNeverExpiringAccountAlone(t *testing.T) {
	env := newSupporterTestEnv(t)
	st, raw, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", map[string]any{
		"webhook_enabled": true, "rotate_webhook_secret": true,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("supporter config = %d %s", st, raw)
	}
	var cfg struct {
		Secret string `json:"webhook_secret"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Secret == "" {
		t.Fatalf("no webhook secret in %s", raw)
	}
	if _, err := env.srv.db.Main.Exec("UPDATE users SET expires_at = '', renewal_requested_at = '2026-01-01T00:00:00Z', renewal_note = 'paid' WHERE username = 'alice'"); err != nil {
		t.Fatal(err)
	}

	body := []byte(`{"username":"alice","days":30}`)
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(cfg.Secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	st, raw, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", body, map[string]string{
		"X-Vibarr-Timestamp": ts,
		"X-Vibarr-Signature": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("webhook = %d %s", st, raw)
	}

	var expires, requested, note string
	if err := env.srv.db.Main.QueryRow("SELECT expires_at, renewal_requested_at, renewal_note FROM users WHERE username = 'alice'").Scan(&expires, &requested, &note); err != nil {
		t.Fatal(err)
	}
	if expires != "" {
		t.Fatalf("a member who never expires got the expiry date %q", expires)
	}
	if requested != "" || note != "" {
		t.Fatalf("renewal request not cleared: %q %q", requested, note)
	}
}
