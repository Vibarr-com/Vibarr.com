package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/web"
)

func TestSPAMissingAssetIs404NotIndex(t *testing.T) {
	h := web.SPAHandlerWithBase(func() string { return "/vibarr" })

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/index-doesnotexist.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing hashed asset: expected 404, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "__VIBARR_BASE__") || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("missing asset must not return index.html: %q", rec.Body.String())
	}

	// Client-side routes still fall back to index.html with the injected base.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/some/client/route", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `window.__VIBARR_BASE__="/vibarr"`) {
		t.Fatalf("SPA fallback broken: %d", rec2.Code)
	}
}
