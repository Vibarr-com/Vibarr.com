package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A paired device stays signed in after the PIN is changed, so a PIN must not be enough to pair one.
func TestHouseholdPINCannotPairADevice(t *testing.T) {
	env := newSupporterTestEnv(t)
	for _, who := range []struct {
		name, password string
		id             int64
		own            *http.Cookie
	}{
		{"owner", "OwnerPassword123!", env.ownerID, env.ownerCookie},
		{"member", "AlicePassword123!", env.memberID, env.memCookie},
	} {
		t.Run(who.name, func(t *testing.T) {
			pin := []*http.Cookie{env.pinSession(who.id, who.own, who.password)}
			own := []*http.Cookie{who.own}
			st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/connect/v1/quick-code", map[string]any{"device_name": "Phone", "platform": "ios"}, nil)
			var started map[string]any
			_ = json.Unmarshal(raw, &started)
			code, _ := started["display_code"].(string)
			if st != http.StatusCreated || code == "" {
				t.Fatalf("quick code = %d %s", st, raw)
			}
			qr := map[string]any{"server_url": "https://films.example.com"}

			if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/connect/qr", qr, pin); st != http.StatusForbidden {
				t.Errorf("pairing QR with a PIN = %d %s, want 403", st, raw)
			}
			if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/connect/quick-code/approve", map[string]any{"code": code}, pin); st != http.StatusForbidden {
				t.Errorf("approve a device with a PIN = %d %s, want 403", st, raw)
			}
			if t.Failed() {
				return
			}
			if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/connect/qr", qr, own); st != http.StatusCreated {
				t.Errorf("pairing QR with the password = %d %s, want 201", st, raw)
			}
			if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/connect/quick-code/approve", map[string]any{"code": code}, own); st != http.StatusOK {
				t.Errorf("approve a device with the password = %d %s, want 200", st, raw)
			}
		})
	}
}
