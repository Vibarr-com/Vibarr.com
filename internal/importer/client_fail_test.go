package importer

import "testing"

func TestShouldBlocklistClientFailureExcludesDiskFull(t *testing.T) {
	for _, r := range []string{
		"Disk full while unpacking",
		"write failed: no space left on device",
		"Paused: out of disk space",
	} {
		if shouldBlocklistClientFailure(r) {
			t.Errorf("shouldBlocklistClientFailure(%q) = true, want false", r)
		}
	}
	for _, r := range []string{
		"incomplete Usenet download (4/140 missing articles, no PAR2 recovery blocks)",
		"PAR2 repair failed",
		"archive is password protected",
		"Unpacking failed, write error or corrupt archive",
	} {
		if !shouldBlocklistClientFailure(r) {
			t.Errorf("shouldBlocklistClientFailure(%q) = false, want true", r)
		}
	}
}
