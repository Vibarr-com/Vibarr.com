package webhooks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderErrorNeverRepeatsTheSecretPartsOfTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    404,
			"message": "The requested webhook \"POST " + strings.TrimPrefix(r.URL.Path, "/") + "\" is not registered (" + r.URL.RawQuery + ")",
		})
	}))
	defer srv.Close()
	svc := &Service{client: newHardenedClient()}

	cases := []struct {
		kind, path string
		secrets    []string
	}{
		{"generic", "/webhook/3f9c1c2e-secret-path-0001?api-key=K1SECRETVALUE", []string{"3f9c1c2e-secret-path-0001", "K1SECRETVALUE"}},
		{"telegram", "/bot123456:ABCDEFsecret/sendMessage?chat_id=77", []string{"123456:ABCDEFsecret"}},
		{"homeassistant", "/api/webhook/hasecretid99", []string{"hasecretid99"}},
	}
	for _, c := range cases {
		res, err := svc.TestDraft(context.Background(), c.kind, srv.URL+c.path)
		if err == nil {
			t.Fatalf("%s: a 404 is not a delivery", c.kind)
		}
		if !strings.Contains(res.Detail, "404") || !strings.Contains(res.Detail, "is not registered") {
			t.Errorf("%s: the reason should still be readable, got %q", c.kind, res.Detail)
		}
		for _, secret := range c.secrets {
			if strings.Contains(res.Detail, secret) || strings.Contains(err.Error(), secret) {
				t.Errorf("%s: %q is repeated in %q", c.kind, secret, res.Detail)
			}
		}
	}
}
