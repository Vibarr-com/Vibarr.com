package api

import (
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestOnlyPasswordSessionsChangeSecondFactor(t *testing.T) {
	cases := map[string]bool{
		"session":           true,
		"api_key":           false,
		"local_bypass":      false,
		"proxy":             false,
		"cloudflare_access": false,
		"":                  false,
	}
	for method, want := range cases {
		if got := canChangeSecondFactor(&auth.User{ID: 1, Role: "member", AuthMethod: method}); got != want {
			t.Errorf("auth method %q: got %v, want %v", method, got, want)
		}
	}
}
