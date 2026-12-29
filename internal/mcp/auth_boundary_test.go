package mcp

import (
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestHasOwnerPrivilegeExcludesBypassAndNoAuth(t *testing.T) {
	cases := []struct {
		name string
		user *auth.User
		want bool
	}{
		{name: "nil", user: nil, want: false},
		{name: "local_bypass owner", user: &auth.User{ID: 1, Role: "owner", AuthMethod: "local_bypass"}, want: false},
		{name: "no_auth owner", user: &auth.User{ID: 1, Role: "owner", AuthMethod: "no_auth"}, want: false},
		{name: "member session", user: &auth.User{ID: 2, Role: "member", AuthMethod: "session"}, want: false},
		{name: "owner read api_key", user: &auth.User{ID: 1, Role: "owner", AuthMethod: "api_key", Scopes: []string{auth.ScopeRead}}, want: false},
		{name: "owner admin api_key", user: &auth.User{ID: 1, Role: "owner", AuthMethod: "api_key", Scopes: []string{auth.ScopeAdmin}}, want: true},
		{name: "owner session", user: &auth.User{ID: 1, Role: "owner", AuthMethod: "session"}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasOwnerPrivilege(tc.user); got != tc.want {
				t.Fatalf("hasOwnerPrivilege(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
