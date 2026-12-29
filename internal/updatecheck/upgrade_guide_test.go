package updatecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPackageUpgradeCommandInstallsTheReleaseFile(t *testing.T) {
	cases := []struct {
		method, arch, file, install string
	}{
		{"deb", "amd64", "vibarr-1.2.3-linux-x64.deb", "sudo dpkg -i ./vibarr-1.2.3-linux-x64.deb"},
		{"deb", "arm64", "vibarr-1.2.3-linux-arm64.deb", "sudo dpkg -i ./vibarr-1.2.3-linux-arm64.deb"},
		{"deb", "arm", "vibarr-1.2.3-linux-armv7.deb", "sudo dpkg -i ./vibarr-1.2.3-linux-armv7.deb"},
		{"rpm", "amd64", "vibarr-1.2.3-linux-x64.rpm", "sudo rpm -U ./vibarr-1.2.3-linux-x64.rpm"},
		{"rpm", "arm64", "vibarr-1.2.3-linux-arm64.rpm", "sudo rpm -U ./vibarr-1.2.3-linux-arm64.rpm"},
	}
	for _, tc := range cases {
		cmd, _ := UpgradeGuideFor(tc.method, tc.arch, "1.2.3")
		base := "https://github.com/Vibarr-com/Vibarr.com/releases/download/v1.2.3/"
		last := -1
		for _, want := range []string{base + tc.file, base + "SHA256SUMS.txt", "grep -F ' " + tc.file + "' SHA256SUMS.txt > " + tc.file + ".sha256", "&& sha256sum -c " + tc.file + ".sha256 &&", tc.install} {
			at := strings.Index(cmd, want)
			if at <= last {
				t.Errorf("%s/%s: %q missing or out of order in %q", tc.method, tc.arch, want, cmd)
			}
			last = at
		}
	}
}

func TestLinuxArchiveCommandChecksTheDownloadBeforeUnpacking(t *testing.T) {
	for _, method := range []string{"systemd", "binary"} {
		cmd, _ := UpgradeGuideFor(method, "arm64", "1.2.3")
		file := "vibarr-1.2.3-linux-arm64.tar.gz"
		check := strings.Index(cmd, "&& sha256sum -c "+file+".sha256 &&")
		unpack := strings.Index(cmd, "tar -xzf "+file)
		if check < 0 || unpack < check {
			t.Errorf("%s: archive is unpacked without a checksum check first: %q", method, cmd)
		}
	}
}

func TestUpgradeGuidesNameNoUnpublishedPackageChannel(t *testing.T) {
	for _, method := range []string{"docker", "macos", "windows", "deb", "rpm", "systemd", "binary"} {
		for _, version := range []string{"", "1.2.3"} {
			cmd, instr := UpgradeGuideFor(method, "amd64", version)
			if strings.TrimSpace(instr) == "" {
				t.Errorf("%s %q: no instructions", method, version)
			}
			text := strings.ToLower(cmd + " " + instr)
			for _, bad := range []string{"brew", "winget", "apt-get", "dnf"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s %q still points at %s: %q", method, version, bad, text)
				}
			}
		}
	}
}

func TestNewerInstallGetsNoCommandForAnOlderRelease(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"1.2.3"}`))
	}))
	defer srv.Close()
	checker := NewChecker(Options{
		CurrentVersion:        "1.3.0",
		PrimaryURL:            srv.URL,
		FallbackURL:           srv.URL,
		InstallMethod:         "deb",
		HTTPClient:            newLoopbackTLSClient(srv),
		AllowLoopbackForTests: true,
	})
	st, err := checker.CheckNow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.UpgradeCommand != "" {
		t.Fatalf("upgrade command would install an older version: %q", st.UpgradeCommand)
	}
}
