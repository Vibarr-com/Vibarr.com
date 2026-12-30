package updatecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrereleaseIsOnlyOfferedToPrereleaseInstalls(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"0.9.0", "1.0.0", true},
		{"0.9.0", "1.0.0-rc.1", false},
		{"1.0.0-rc.1", "1.0.0-rc.2", true},
		{"1.0.0-rc.1", "1.0.0", true},
		{"1.0.0", "1.0.0-rc.2", false},
		{"1.0.0", "0.9.9", false},
	}
	for _, tc := range cases {
		body := `{"latest_version":"` + tc.latest + `","security_update":true}`
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		c := NewChecker(Options{
			CurrentVersion:        tc.current,
			PrimaryURL:            srv.URL + "/version.json",
			FallbackURL:           srv.URL + "/version.json",
			InstallMethod:         "binary",
			HTTPClient:            newLoopbackTLSClient(srv),
			AllowLoopbackForTests: true,
		})
		st, err := c.CheckNow(context.Background())
		srv.Close()
		if err != nil {
			t.Fatalf("%s -> %s: %v", tc.current, tc.latest, err)
		}
		if st.UpdateAvailable != tc.want {
			t.Errorf("%s -> %s: update_available = %v, want %v", tc.current, tc.latest, st.UpdateAvailable, tc.want)
		}
		if st.SecurityUrgent != tc.want {
			t.Errorf("%s -> %s: security_urgent = %v, want %v", tc.current, tc.latest, st.SecurityUrgent, tc.want)
		}
	}
}

func TestStableInstallGetsNoPrereleaseDownloadCommand(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"1.0.0-rc.1"}`))
	}))
	defer srv.Close()
	c := NewChecker(Options{
		CurrentVersion:        "0.9.0",
		PrimaryURL:            srv.URL + "/version.json",
		FallbackURL:           srv.URL + "/version.json",
		InstallMethod:         "binary",
		HTTPClient:            newLoopbackTLSClient(srv),
		AllowLoopbackForTests: true,
	})
	st, err := c.CheckNow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.UpgradeCommand, "rc.1") {
		t.Errorf("upgrade command points at a pre-release: %q", st.UpgradeCommand)
	}
}
