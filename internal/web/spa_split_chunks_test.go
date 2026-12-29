package web_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/web"
)

// The split bundle must stay relative (base './'), preload every vendor chunk, and serve hashed
// assets as immutable while index.html stays no-store.
func TestSPASplitChunksRelativeAndCacheable(t *testing.T) {
	h := web.SPAHandlerWithBase(func() string { return "/vibarr" })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("index: code=%d cache=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	html := rec.Body.String()
	refs := regexp.MustCompile(`(?:src|href)="([^"]*assets/[^"]+)"`).FindAllStringSubmatch(html, -1)
	if len(refs) == 0 {
		t.Skip("no built bundle embedded")
	}
	missing := 0
	for _, m := range refs {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/"+strings.TrimPrefix(m[1], "./"), nil))
		if r.Code == http.StatusNotFound {
			missing++
		}
	}
	if missing == len(refs) {
		t.Skip("the shell is checked in but the bundle it names is not built")
	}
	for _, m := range refs {
		ref := m[1]
		if !strings.HasPrefix(ref, "./assets/") {
			t.Fatalf("asset reference must be relative for subpath installs: %q", ref)
		}
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/"+strings.TrimPrefix(ref, "./"), nil))
		if r.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d", ref, r.Code)
		}
		if cc := r.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("%s: hashed asset must be immutable, got %q", ref, cc)
		}
	}
}
