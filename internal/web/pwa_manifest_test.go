package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServeManifestRootAndSubpath(t *testing.T) {
	cases := []struct {
		name      string
		basePath  string
		wantRoot  string
		wantIcon0 string
		wantIcon3 string
	}{
		{
			name:      "empty base defaults to root",
			basePath:  "",
			wantRoot:  "/",
			wantIcon0: "/logo/32.png",
			wantIcon3: "/logo/256.png",
		},
		{
			name:      "slash base defaults to root",
			basePath:  "/",
			wantRoot:  "/",
			wantIcon0: "/logo/32.png",
			wantIcon3: "/logo/256.png",
		},
		{
			name:      "subpath without trailing slash",
			basePath:  "/vibarr",
			wantRoot:  "/vibarr/",
			wantIcon0: "/vibarr/logo/32.png",
			wantIcon3: "/vibarr/logo/256.png",
		},
		{
			name:      "subpath with trailing slash",
			basePath:  "/vibarr/",
			wantRoot:  "/vibarr/",
			wantIcon0: "/vibarr/logo/32.png",
			wantIcon3: "/vibarr/logo/256.png",
		},
		{
			name:      "nested subpath without leading slash",
			basePath:  "apps/vibarr/",
			wantRoot:  "/apps/vibarr/",
			wantIcon0: "/apps/vibarr/logo/32.png",
			wantIcon3: "/apps/vibarr/logo/256.png",
		},
		{
			name:      "protocol-relative or traversal input is sanitized",
			basePath:  "//vibarr/../vibarr/?foo=bar",
			wantRoot:  "/vibarr/",
			wantIcon0: "/vibarr/logo/32.png",
			wantIcon3: "/vibarr/logo/256.png",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := ServeManifest(tc.basePath)
			req := httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/manifest+json; charset=utf-8" {
				t.Fatalf("Content-Type = %q, want application/manifest+json; charset=utf-8", got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
				t.Fatalf("Cache-Control = %q, want public, max-age=3600", got)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
			}

			var m webManifest
			if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
				t.Fatalf("invalid manifest JSON: %v", err)
			}
			if m.StartURL != tc.wantRoot {
				t.Errorf("start_url = %q, want %q", m.StartURL, tc.wantRoot)
			}
			if m.Scope != tc.wantRoot {
				t.Errorf("scope = %q, want %q", m.Scope, tc.wantRoot)
			}
			if m.ID != tc.wantRoot {
				t.Errorf("id = %q, want %q", m.ID, tc.wantRoot)
			}
			if m.Display != "standalone" {
				t.Errorf("display = %q, want standalone", m.Display)
			}
			if m.Name != "Vibarr" || m.ShortName != "Vibarr" {
				t.Errorf("name=%q short_name=%q, want Vibarr", m.Name, m.ShortName)
			}
			if len(m.Icons) != 4 {
				t.Fatalf("len(icons) = %d, want 4", len(m.Icons))
			}
			if m.Icons[0].Src != tc.wantIcon0 {
				t.Errorf("icons[0].src = %q, want %q", m.Icons[0].Src, tc.wantIcon0)
			}
			if m.Icons[3].Src != tc.wantIcon3 {
				t.Errorf("icons[3].src = %q, want %q", m.Icons[3].Src, tc.wantIcon3)
			}
			for _, ic := range m.Icons {
				if !strings.HasPrefix(ic.Src, tc.wantRoot) {
					t.Errorf("icon %q is outside scope %q", ic.Src, tc.wantRoot)
				}
			}
		})
	}
}

func TestServeManifestHeadAndMethodRejection(t *testing.T) {
	h := ServeManifest("/vibarr")

	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/manifest.webmanifest", nil))
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Fatalf("HEAD body len = %d, want 0", headRec.Body.Len())
	}
	if headRec.Header().Get("Content-Length") == "" || headRec.Header().Get("Content-Length") == "0" {
		t.Fatalf("HEAD Content-Length = %q, want non-zero", headRec.Header().Get("Content-Length"))
	}

	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/manifest.webmanifest", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", postRec.Code)
	}
	if allow := postRec.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", allow)
	}
}

func TestServeManifestDynamicUpdatesWithBasePath(t *testing.T) {
	current := ""
	h := ServeManifestDynamic(func() string { return current })

	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	var m1 webManifest
	if err := json.Unmarshal(rec1.Body.Bytes(), &m1); err != nil {
		t.Fatal(err)
	}
	if m1.Scope != "/" {
		t.Fatalf("initial scope = %q, want /", m1.Scope)
	}

	current = "/vibarr"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	var m2 webManifest
	if err := json.Unmarshal(rec2.Body.Bytes(), &m2); err != nil {
		t.Fatal(err)
	}
	if m2.Scope != "/vibarr/" || m2.StartURL != "/vibarr/" {
		t.Fatalf("updated scope=%q start_url=%q, want /vibarr/", m2.Scope, m2.StartURL)
	}
}
