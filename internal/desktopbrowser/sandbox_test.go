package desktopbrowser

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// launchFailingBrowser starts a stand-in browser that always exits with the given message
// and returns the command line of every launch.
func launchFailingBrowser(t *testing.T, message string) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the browser")
	}
	if needsNoSandbox() {
		t.Skip("this host already runs the browser without its sandbox")
	}
	m := NewManager(t.TempDir())
	defer m.Shutdown()
	candidates := managedBinaryCandidates(filepath.Join(m.baseDir, "runtime"))
	if len(candidates) == 0 {
		t.Skip("no managed browser location on this platform")
	}
	if err := os.MkdirAll(filepath.Dir(candidates[0]), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "launches")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\necho '" + message + "' >&2\nexit 1\n"
	if err := os.WriteFile(candidates[0], []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ensureSession("https://example.com", "media.example.com", 1024, 640); err == nil {
		t.Fatal("a browser that exits at once was reported as started")
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestBrowserStartsAgainWithoutSandboxWhenTheHostBlocksIt(t *testing.T) {
	for _, message := range []string{
		"[1:1:0101/000000.000000:FATAL:zygote_host_impl_linux.cc(128)] No usable sandbox! See the documentation.",
		"[1:1:0101/000000.000000:FATAL:setuid_sandbox_host.cc(158)] The SUID sandbox helper binary was found, but is not configured correctly.",
	} {
		launches := launchFailingBrowser(t, message)
		if len(launches) != 2 {
			t.Fatalf("browser launched %d times, want 2", len(launches))
		}
		if strings.Contains(launches[0], "--no-sandbox") {
			t.Error("the first launch gave up the sandbox before the host refused it")
		}
		if !strings.Contains(launches[1], "--no-sandbox") {
			t.Error("the second launch still asked for the sandbox")
		}
	}
}

func TestOtherStartFailuresKeepTheSandbox(t *testing.T) {
	launches := launchFailingBrowser(t, "[1:1:0101/000000.000000:FATAL:main.cc(1)] missing library")
	if len(launches) != 1 || strings.Contains(launches[0], "--no-sandbox") {
		t.Fatalf("launches = %q, want one with the sandbox on", launches)
	}
}
