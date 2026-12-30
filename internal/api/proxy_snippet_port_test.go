package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/config"
)

// The generated config has to point at the port Vibarr really listens on.
func TestHostingSnippetUsesTheRunningPort(t *testing.T) {
	for _, tc := range []struct {
		port int
		want string
	}{{8080, ":8080"}, {0, ":9705"}} {
		for _, base := range []string{"", "/vibarr"} {
			s := &Server{cfg: &config.Config{Port: tc.port}, hosting: &hostingState{cfg: HostingConfig{BaseURL: base}}}
			for _, kind := range []string{"nginx", "caddy", "traefik", "cloudflare"} {
				rec := httptest.NewRecorder()
				s.handleHostingSnippet(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/hosting/snippet",
					strings.NewReader(`{"proxy":"`+kind+`","domain":"media.example.com"}`)))
				var out struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.Content, tc.want) {
					t.Errorf("%s, base %q, port %d: config does not point at %s:\n%s", kind, base, tc.port, tc.want, out.Content)
				}
				if tc.port != 0 && strings.Contains(out.Content, "9705") {
					t.Errorf("%s, base %q: config still names the default port:\n%s", kind, base, out.Content)
				}
				if strings.Contains(out.Content, "%!") {
					t.Errorf("%s, base %q: config is badly formatted:\n%s", kind, base, out.Content)
				}
			}
		}
	}
}
