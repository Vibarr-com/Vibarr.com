//go:build windows

package db

// looseSecretsDirWarning has nothing to check here: access is governed by the folder's access
// list, which is set to owner-only when the config folder is created.
func looseSecretsDirWarning(string) string { return "" }

// looseKeyFileWarning has nothing to check here for the same reason.
func looseKeyFileWarning(string) string { return "" }
