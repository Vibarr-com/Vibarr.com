//go:build !windows

package db

import (
	"fmt"
	"os"
)

// looseSecretsDirWarning returns a plain message when accounts other than the owner may add,
// replace or remove files in dir, the folder that holds the vault key and the databases. A folder
// others can only read is not reported: the files in it are owner-only.
func looseSecretsDirWarning(dir string) string {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	mode := info.Mode()
	if mode.Perm()&0o022 == 0 || mode&os.ModeSticky != 0 {
		return ""
	}
	return fmt.Sprintf("the config folder %s can be changed by other accounts on this computer (permissions %04o): "+
		"they could replace the vault key or the databases. Give the folder to the account that runs Vibarr and "+
		"remove write access for everyone else (chmod go-w)", dir, mode.Perm())
}

// looseKeyFileWarning returns a plain message when the key or salt file at path is still open to
// other accounts after Vibarr tried to make it owner-only.
func looseKeyFileWarning(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0o077 == 0 {
		return ""
	}
	return fmt.Sprintf("the vault key file %s can be read by other accounts on this computer (permissions %04o) and "+
		"Vibarr could not make it private: run chmod 600 on it as the account that owns it", path, info.Mode().Perm())
}
