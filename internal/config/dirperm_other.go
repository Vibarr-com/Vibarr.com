//go:build !windows

package config

// restrictToOwner has nothing to add here: the 0700 mode given at creation already keeps
// other local users out.
func restrictToOwner(string) error { return nil }
