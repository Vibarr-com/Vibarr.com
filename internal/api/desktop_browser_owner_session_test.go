package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestDesktopBrowserClearAndStopNeedOwnerPasswordSession(t *testing.T) {
	srv, _, _ := newStreamStopServer(t)
	dir := srv.desktopBrowserDataDir()
	login := filepath.Join(dir, "profile", "Cookies")
	if err := os.MkdirAll(filepath.Dir(login), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(login, []byte("saved login"), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(h http.HandlerFunc, method, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: method}))
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code
	}
	for _, method := range []string{"api_key", "local_bypass", "no_auth"} {
		if code := call(srv.handleStopDesktopBrowser, method, ""); code != http.StatusForbidden {
			t.Errorf("stop as %s = %d, want 403", method, code)
		}
		for _, mode := range []string{"history", "all"} {
			if code := call(srv.handleClearDesktopBrowserHistory, method, `{"mode":"`+mode+`"}`); code != http.StatusForbidden {
				t.Errorf("clear %s as %s = %d, want 403", mode, method, code)
			}
		}
	}
	if _, err := os.Stat(login); err != nil {
		t.Errorf("the saved browser profile was deleted: %v", err)
	}
	if code := call(srv.handleStopDesktopBrowser, "session", ""); code != http.StatusOK {
		t.Errorf("stop with a password session = %d, want 200", code)
	}
	if code := call(srv.handleClearDesktopBrowserHistory, "session", `{"mode":"all"}`); code != http.StatusOK {
		t.Errorf("clear with a password session = %d, want 200", code)
	}
}
