package iptv

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An upstream stream must never be relayed with a content type a browser renders as a page on
// Vibarr's own origin.
func TestRelayedStreamCannotBeRenderedAsPage(t *testing.T) {
	body := "\x00\x01\x02binary-preamble\r\n--b\r\nContent-Type: text/html\r\n\r\n<script>alert(1)</script>\r\n--b--\r\n"
	for _, ct := range []string{
		"multipart/x-mixed-replace; boundary=b",
		"application/pdf",
		"text/xsl",
		"application/ecmascript",
	} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write([]byte(body))
		}))
		svc, _ := newTestService(t)
		rec := httptest.NewRecorder()
		svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1", nil), StreamTarget{ID: 1, URL: up.URL + "/chan.ts"})
		up.Close()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want relayed 200", ct, rec.Code)
		}
		got := strings.ToLower(rec.Header().Get("Content-Type"))
		if got != "video/mp2t" && got != "application/octet-stream" {
			t.Errorf("%s: relayed as %q, want a non-document media type", ct, got)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "sandbox" {
			t.Errorf("%s: Content-Security-Policy = %q, want sandbox", ct, csp)
		}
	}
}

func TestRelayedStreamKeepsMediaContentType(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("\x00\x00\x00\x18ftypmp42"))
	}))
	defer up.Close()
	svc, _ := newTestService(t)
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, httptest.NewRequest("GET", "/s/1", nil), StreamTarget{ID: 1, URL: up.URL + "/movie.mp4"})
	if got := rec.Header().Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("Content-Type = %q, want video/mp4", got)
	}
}
