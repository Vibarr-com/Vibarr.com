package api

import (
	"os"
	"testing"
)

// TestMain fixes the one-time setup token, so a test can create the owner account over HTTP.
func TestMain(m *testing.M) {
	_ = os.Setenv("VIBARR_SETUP_TOKEN", "api-tests-setup-token")
	os.Exit(m.Run())
}
