package api_test

import (
	"net/http"
	"testing"
)

func TestDesktopBrowserWSRejectsCrossOriginAndMissingOrigin(t *testing.T) {
	h := newExchangeHarness(t, "ws_owner", "WsSecret123!")

	cases := []struct {
		name      string
		origin    string
		fetchSite string
		wantCode  int
	}{
		{"missing origin rejected", "", "", http.StatusForbidden},
		{"other port same host rejected", "http://127.0.0.1:8080", "same-site", http.StatusForbidden},
		{"cross-site origin rejected", "https://evil.example.com", "cross-site", http.StatusForbidden},
		{"same origin passes origin check", h.ts.URL, "same-origin", http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, h.ts.URL+"/api/v1/desktop/browser/session/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(h.ownerCookie)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantCode {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantCode)
			}
		})
	}
}
