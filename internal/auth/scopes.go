package auth

import (
	"slices"
	"strings"
)

const (
	ScopeRead     = "read"
	ScopeWrite    = "write"
	ScopeMCPWrite = "mcp:write"
	ScopeAdmin    = "admin"
)

// ScopesForRole returns the session scopes derived from a user's household role.
func ScopesForRole(role string) []string {
	switch role {
	case "owner":
		return []string{ScopeAdmin}
	case "member":
		return []string{ScopeRead, ScopeWrite}
	default:
		return []string{ScopeRead}
	}
}

// IsOwner reports whether u is an authenticated owner.
func (u *User) IsOwner() bool {
	return u != nil && u.Role == "owner"
}

// Can checks whether u holds the requested scope (admin implies all scopes; write implies mcp:write; any non-empty scope implies read).
func (u *User) Can(scope string) bool {
	if u == nil {
		return false
	}
	if slices.Contains(u.Scopes, ScopeAdmin) {
		return true
	}
	switch scope {
	case ScopeRead:
		return len(u.Scopes) > 0
	case ScopeMCPWrite:
		return slices.Contains(u.Scopes, ScopeWrite) || slices.Contains(u.Scopes, ScopeMCPWrite)
	default:
		return slices.Contains(u.Scopes, scope)
	}
}

// SanitizeKeyScopes normalizes and allowlists API key scopes, capping non-owners so they cannot hold admin.
func SanitizeKeyScopes(role string, raw []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range raw {
		t := strings.ToLower(strings.TrimSpace(s))
		switch t {
		case ScopeRead, ScopeWrite, ScopeMCPWrite:
		case ScopeAdmin:
			if role != "owner" {
				t = ScopeWrite
			}
		default:
			continue
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return []string{ScopeRead}
	}
	return out
}
