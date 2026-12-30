package main

import "testing"

func TestStartupRefusesABaseURLTheServerWouldIgnore(t *testing.T) {
	for _, bad := range []string{"https://example.com/vibarr", "/vi barr", "/a/../b", "/x?y"} {
		if err := checkBaseURL(bad); err == nil {
			t.Errorf("VIBARR_BASE_URL=%q accepted; the server would quietly serve at / instead", bad)
		}
	}
	for _, ok := range []string{"", "/vibarr", "vibarr", "/apps/vibarr"} {
		if err := checkBaseURL(ok); err != nil {
			t.Errorf("VIBARR_BASE_URL=%q refused: %v", ok, err)
		}
	}
}
