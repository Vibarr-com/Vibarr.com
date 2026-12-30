package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestLocalURLPointsTheBrowserAtThisComputer(t *testing.T) {
	cases := []struct {
		host, base string
		port       int
		want       string
	}{
		{"0.0.0.0", "", 9705, "http://localhost:9705/"},
		{"", "", 9705, "http://localhost:9705/"},
		{"::", "", 9705, "http://localhost:9705/"},
		{"127.0.0.1", "", 19843, "http://127.0.0.1:19843/"},
		{"::1", "", 9705, "http://[::1]:9705/"},
		{"0.0.0.0", "/vibarr", 9705, "http://localhost:9705/vibarr/"},
	}
	for _, c := range cases {
		if got := localURL(c.host, c.port, c.base); got != c.want {
			t.Errorf("localURL(%q, %d, %q) = %q, want %q", c.host, c.port, c.base, got, c.want)
		}
	}
}

func TestBrowserOpensOnlyForSomeoneAtTheComputer(t *testing.T) {
	env := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}
	none := env(nil)
	cases := []struct {
		name        string
		goos        string
		interactive bool
		flag        bool
		getenv      func(string) string
		want        bool
	}{
		{"mac double-click", "darwin", true, false, none, true},
		{"windows double-click", "windows", true, false, none, true},
		{"service or launchd, no terminal", "darwin", false, false, none, false},
		{"--no-browser", "windows", true, true, none, false},
		{"VIBARR_NO_BROWSER", "darwin", true, false, env(map[string]string{"VIBARR_NO_BROWSER": "1"}), false},
		{"over ssh", "darwin", true, false, env(map[string]string{"SSH_CONNECTION": "x"}), false},
		{"linux server", "linux", true, false, none, false},
		{"linux desktop", "linux", true, false, env(map[string]string{"DISPLAY": ":0"}), true},
		{"linux wayland desktop", "linux", true, false, env(map[string]string{"WAYLAND_DISPLAY": "wayland-0"}), true},
	}
	for _, c := range cases {
		if got := shouldOpenBrowser(c.goos, c.interactive, c.flag, c.getenv); got != c.want {
			t.Errorf("%s: shouldOpenBrowser = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBrowserCommandPerSystem(t *testing.T) {
	url := "http://localhost:9705/"
	for goos, want := range map[string]string{
		"darwin":  "open " + url,
		"windows": "rundll32 url.dll,FileProtocolHandler " + url,
		"linux":   "xdg-open " + url,
		"freebsd": "xdg-open " + url,
	} {
		name, args := browserCommand(goos, url)
		if got := strings.Join(append([]string{name}, args...), " "); got != want {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
	}
}

func TestStartBannerSaysWhereToGoAndWhereDataLives(t *testing.T) {
	var buf bytes.Buffer
	printStartBanner(&buf, startInfo{
		Version:   "1.2.3",
		URL:       "http://localhost:9705/",
		ConfigDir: "/cfg/Vibarr",
		MediaDir:  "/home/a/Vibarr/media",
		Staging:   "/home/a/Vibarr/staging",
	})
	out := buf.String()
	for _, want := range []string{"1.2.3", "http://localhost:9705/", "/cfg/Vibarr", "/home/a/Vibarr/media", "/home/a/Vibarr/staging", "Ctrl+C"} {
		if !strings.Contains(out, want) {
			t.Errorf("banner is missing %q:\n%s", want, out)
		}
	}
}

func TestPortInUseMessageIsPlain(t *testing.T) {
	msg := portInUseMessage(9705, "http://localhost:9705/")
	for _, want := range []string{"9705", "http://localhost:9705/", "--port"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message is missing %q: %s", want, msg)
		}
	}
}

func TestAddressInUseIsRecognised(t *testing.T) {
	if !isAddrInUse(&net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}) {
		t.Fatal("EADDRINUSE not recognised")
	}
	if !isAddrInUse(errors.New("listen tcp 0.0.0.0:9705: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.")) {
		t.Fatal("the Windows wording is not recognised")
	}
	if isAddrInUse(errors.New("listen tcp: lookup nosuchhost: no such host")) {
		t.Fatal("a different error was taken for a busy port")
	}
}

func TestSavedFolderFallsBackToDefault(t *testing.T) {
	ctx := context.Background()
	dbm := openDataRootTestDB(t)
	if got := savedFolder(ctx, dbm, "media_dir", "/def/media"); got != "/def/media" {
		t.Fatalf("unset = %q", got)
	}
	if _, err := dbm.Main.Exec(`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', '"/chosen/media"', 'x')`); err != nil {
		t.Fatal(err)
	}
	if got := savedFolder(ctx, dbm, "media_dir", "/def/media"); got != "/chosen/media" {
		t.Fatalf("saved = %q", got)
	}
}

func TestSetupLinkCarriesTheTokenOnlyDuringFirstSetup(t *testing.T) {
	if got := setupURL("http://localhost:9705/", ""); got != "http://localhost:9705/" {
		t.Errorf("after setup = %q, want the plain address", got)
	}
	if got := setupURL("http://localhost:9705/vibarr/", "a b+c#d/0123456789"); got != "http://localhost:9705/vibarr/#setup=a%20b+c%23d%2F0123456789" {
		t.Errorf("during setup = %q", got)
	}
}
