package desktopbrowser

import (
	"runtime"
	"testing"
)

func TestIsOfficialDownloadURLPinsGCSBucket(t *testing.T) {
	good := []string{
		"https://storage.googleapis.com/chrome-for-testing-public/134.0.6998.88/linux64/chrome-linux64.zip",
	}
	for _, u := range good {
		if !isOfficialDownloadURL(u) {
			t.Errorf("expected official URL %q to be allowed", u)
		}
	}

	bad := []string{
		"https://edgedl.me.gvt1.com/edgedl/chrome/chrome-for-testing/134.0.6998.88/mac-arm64/chrome-mac-arm64.zip",
		"https://dl.google.com/chrome/install/latest.zip",
		"https://storage.googleapis.com/attacker-public-bucket/chrome.zip",
		"https://storage.googleapis.com/chrome-for-testing-public-evil/chrome.zip",
		"http://storage.googleapis.com/chrome-for-testing-public/134.0/linux64/chrome.zip",
		"https://evil.example/chrome-for-testing-public/chrome.zip",
	}
	for _, u := range bad {
		if isOfficialDownloadURL(u) {
			t.Errorf("expected untrusted URL %q to be rejected", u)
		}
	}
}

func TestNeedsNoSandboxRespectsPlatform(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if needsNoSandbox() {
			t.Fatalf("expected sandbox enabled on %s", runtime.GOOS)
		}
	}
}
