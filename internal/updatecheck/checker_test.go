package updatecheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/netguard"
)

func newLoopbackTLSClient(ts *httptest.Server) *http.Client {
	c := netguard.NewHTTPClient(netguard.ClientConfig{
		Timeout:                RequestTimeout,
		ResponseHeaderTimeout:  RequestTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		AllowLoopback:          true,
		HTTPSOnly:              true,
		MaxRedirects:           3,
	})
	c.Transport.(*http.Transport).TLSClientConfig = ts.Client().Transport.(*http.Transport).TLSClientConfig
	return c
}

func TestCompareSemverStrict(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.0.443", "0.0.443", 0},
		{"v0.0.443", "0.0.443", 0},
		{"0.0.443", "0.0.444", -1},
		{"0.0.443", "0.1.0", -1},
		{"0.0.443", "1.0.0", -1},
		{"1.0.0", "0.0.999", 1},
		{"1.0.0-rc.1", "1.0.0", -1},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"1.0.0-rc.1", "1.0.0-rc.2", -1},
		{"1.0.0-rc.2", "1.0.0-rc.10", -1},
		{"1.0.0+build.1", "1.0.0+build.2", 0},
		{"not-semver", "1.0.0", 0},
		{"01.0.0", "1.0.0", 0},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestDetectInstallMethodAndUpgradeCommands(t *testing.T) {
	cases := []struct {
		name string
		env  installEnv
		want string
	}{
		{
			name: "docker via /.dockerenv",
			env: installEnv{
				goos:       "linux",
				goarch:     "amd64",
				fileExists: func(p string) bool { return p == "/.dockerenv" },
			},
			want: "docker",
		},
		{
			name: "docker via VIBARR_CONFIG_DIR=/config",
			env: installEnv{
				goos:      "linux",
				goarch:    "arm64",
				configDir: "/config",
			},
			want: "docker",
		},
		{
			name: "macos",
			env:  installEnv{goos: "darwin", goarch: "arm64"},
			want: "macos",
		},
		{
			name: "windows",
			env:  installEnv{goos: "windows", goarch: "amd64"},
			want: "windows",
		},
		{
			name: "linux deb",
			env: installEnv{
				goos:   "linux",
				goarch: "amd64",
				fileExists: func(p string) bool {
					return p == "/lib/systemd/system/vibarr.service" || p == "/var/lib/dpkg/info/vibarr.list"
				},
			},
			want: "deb",
		},
		{
			name: "linux rpm",
			env: installEnv{
				goos:   "linux",
				goarch: "amd64",
				fileExists: func(p string) bool {
					return p == "/etc/systemd/system/vibarr.service" || p == "/etc/sysconfig/vibarr"
				},
			},
			want: "rpm",
		},
		{
			name: "linux systemd",
			env: installEnv{
				goos:       "linux",
				goarch:     "amd64",
				fileExists: func(p string) bool { return p == "/etc/systemd/system/vibarr.service" },
			},
			want: "systemd",
		},
		{
			name: "linux standalone binary",
			env:  installEnv{goos: "linux", goarch: "arm64"},
			want: "binary",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := detectInstallMethod(tc.env)
			if got != tc.want {
				t.Fatalf("detectInstallMethod() = %q, want %q", got, tc.want)
			}
			cmd, instr := UpgradeGuideFor(got, tc.env.goarch, "1.2.3")
			if strings.TrimSpace(cmd) == "" || strings.TrimSpace(instr) == "" {
				t.Fatalf("UpgradeGuideFor(%q) returned empty command or instructions", got)
			}
			if got == "macos" {
				if !strings.Contains(cmd, "SHA256SUMS.txt") || !strings.Contains(cmd, "shasum -a 256 -c") {
					t.Fatalf("macOS upgrade command missing SHA256 verification: %q", cmd)
				}
				if strings.Contains(cmd, "|| true") {
					t.Fatalf("macOS upgrade command must not mask failures with || true: %q", cmd)
				}
			}
			if got == "windows" {
				if !strings.Contains(cmd, "SHA256SUMS.txt") || !strings.Contains(cmd, "Get-FileHash") {
					t.Fatalf("Windows upgrade command missing SHA256 verification: %q", cmd)
				}
			}
		})
	}
}

func TestZeroTelemetryPrimaryFallbackAndRateLimit(t *testing.T) {
	var primaryHits, fallbackHits atomic.Int32
	var primaryFail atomic.Bool

	checkHeaders := func(r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected HTTP method %q, want GET", r.Method)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("telemetry leak in URL query: %q", r.URL.RawQuery)
		}
		if ua := r.Header.Get("User-Agent"); ua != "Vibarr" {
			t.Errorf("User-Agent = %q, want exact %q (zero telemetry)", ua, "Vibarr")
		}
		if acc := r.Header.Get("Accept"); acc != "application/json" {
			t.Errorf("Accept = %q, want application/json", acc)
		}
		if len(r.Cookies()) > 0 || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected cookies sent on version check")
		}
		for k := range r.Header {
			low := strings.ToLower(k)
			if strings.Contains(low, "version") || strings.Contains(low, "install") || strings.Contains(low, "arch") || strings.Contains(low, "os") {
				t.Errorf("unexpected telemetry header %q", k)
			}
		}
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkHeaders(r)
		switch r.URL.Path {
		case "/primary/version.json":
			primaryHits.Add(1)
			if primaryFail.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"latest_version":"1.0.0",
				"min_recommended_version":"0.5.0",
				"security_update":false,
				"published_at":"2026-12-28T00:00:00Z",
				"release_url":"javascript:alert(1)",
				"release_notes_url":"https://github.com/Vibarr-com/Vibarr.com/releases/latest",
				"summary":"Major 1.0 release."
			}`))
		case "/fallback/version.json":
			fallbackHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"latest_version":"1.0.1",
				"min_recommended_version":"1.0.1",
				"security_update":true,
				"published_at":"2026-12-29T00:00:00Z",
				"release_url":"https://vibarr.com/download/",
				"release_notes_url":"https://github.com/Vibarr-com/Vibarr.com/releases/latest",
				"summary":"Security patch release."
			}`))
		case "/oversize/version.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"latest_version":"1.0.0","summary":"` + strings.Repeat("x", MaxManifestBytes+100) + `"}`))
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	checker := NewChecker(Options{
		CurrentVersion:        "0.0.443",
		PrimaryURL:            srv.URL + "/primary/version.json?leak=1",
		FallbackURL:           srv.URL + "/fallback/version.json",
		InstallMethod:         "docker",
		HTTPClient:            newLoopbackTLSClient(srv),
		MinManualInterval:     30 * time.Second,
		Now:                   func() time.Time { return now },
		AllowLoopbackForTests: true,
	})

	// 1. Primary succeeds, min_recommended_version > current triggers SecurityUrgent, and javascript: URL is sanitized to DefaultReleaseURL.
	st, err := checker.CheckNow(context.Background())
	if err != nil {
		t.Fatalf("CheckNow primary: %v", err)
	}
	if !st.UpdateAvailable || !st.SecurityUrgent {
		t.Fatalf("expected UpdateAvailable && SecurityUrgent (below min_recommended_version), got %+v", st)
	}
	if st.ReleaseURL != DefaultReleaseURL {
		t.Fatalf("unsafe release_url was not sanitized: got %q, want %q", st.ReleaseURL, DefaultReleaseURL)
	}
	if st.Source != "primary" || fallbackHits.Load() != 0 {
		t.Fatalf("expected primary source without fallback hit, got source=%q fallbackHits=%d", st.Source, fallbackHits.Load())
	}

	// 2. Immediate second CheckNow within 30s must be rate-limited without hitting network.
	now = now.Add(10 * time.Second)
	_, err = checker.CheckNow(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited within 30s window, got %v", err)
	}
	if primaryHits.Load() != 1 {
		t.Fatalf("expected no network hit while rate-limited, got %d", primaryHits.Load())
	}

	// 3. Primary fails after 31s -> falls back cleanly to GitHub Releases endpoint.
	now = now.Add(25 * time.Second)
	primaryFail.Store(true)
	st, err = checker.CheckNow(context.Background())
	if err != nil {
		t.Fatalf("CheckNow fallback: %v", err)
	}
	if st.LatestVersion != "1.0.1" || st.Source != "fallback" || !st.SecurityUrgent {
		t.Fatalf("unexpected fallback status: %+v", st)
	}

	// 4. Oversize >16 KiB manifest must be rejected with ErrManifestTooLarge.
	oversizeChecker := NewChecker(Options{
		CurrentVersion:        "0.0.443",
		PrimaryURL:            srv.URL + "/oversize/version.json",
		FallbackURL:           srv.URL + "/oversize/version.json",
		HTTPClient:            newLoopbackTLSClient(srv),
		AllowLoopbackForTests: true,
	})
	if _, err := oversizeChecker.CheckNow(context.Background()); !errors.Is(err, ErrManifestTooLarge) {
		t.Fatalf("expected ErrManifestTooLarge, got %v", err)
	}
}

func TestStartRespectsCheckForUpdatesToggleAndManifestSchemaIsValid(t *testing.T) {
	verRaw, err := os.ReadFile(filepath.Join("..", "..", "version.txt"))
	if err != nil {
		t.Fatalf("read version.txt: %v", err)
	}
	curVer := strings.TrimSpace(string(verRaw))
	sample := []byte(`{
		"latest_version":"` + curVer + `",
		"min_recommended_version":"` + curVer + `",
		"security_update":false,
		"published_at":"2026-12-28T00:00:00Z",
		"release_url":"https://vibarr.com/download/",
		"release_notes_url":"https://github.com/Vibarr-com/Vibarr.com/releases/latest",
		"summary":"Latest stable Vibarr release."
	}`)
	m, perr := ParseAndValidateManifest(sample)
	if perr != nil {
		t.Fatalf("sample version.json failed validation: %v", perr)
	}
	if m.LatestVersion != curVer {
		t.Fatalf("LatestVersion = %q, want %q", m.LatestVersion, curVer)
	}

	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"latest_version":"1.0.0","min_recommended_version":"1.0.0","security_update":false}`))
	}))
	defer srv.Close()

	var enabled atomic.Bool // starts false!
	checker := NewChecker(Options{
		CurrentVersion:        "0.0.443",
		PrimaryURL:            srv.URL + "/version.json",
		FallbackURL:           srv.URL + "/version.json",
		HTTPClient:            newLoopbackTLSClient(srv),
		EnabledFunc:           func(context.Context) bool { return enabled.Load() },
		InitialDelay:          15 * time.Millisecond,
		CheckInterval:         25 * time.Millisecond,
		MaxJitter:             0,
		AllowLoopbackForTests: true,
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		checker.Start(ctx)
	}()

	time.Sleep(55 * time.Millisecond)
	if hits.Load() != 0 {
		cancel()
		<-done
		t.Fatalf("expected 0 outbound requests when check_for_updates=false, got %d", hits.Load())
	}

	enabled.Store(true)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && hits.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if hits.Load() == 0 {
		t.Fatal("expected background loop to check once check_for_updates became true")
	}
}
