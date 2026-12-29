package media

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BackupSuffix marks the original while a finished conversion is being moved into its place.
const BackupSuffix = ".vibarr.bak"

// ReplaceConflict reports why converting srcAbs in place into a file with extension outExt could not be
// finished. It is checked before any encoding starts so hours of work are not thrown away at the last step.
func ReplaceConflict(srcAbs, outExt string) error {
	if _, err := os.Lstat(srcAbs + BackupSuffix); err == nil {
		return fmt.Errorf("a backup from an earlier interrupted conversion (%q) is still in the folder; decide which copy to keep, remove or rename the other, then convert again", filepath.Base(srcAbs)+BackupSuffix)
	}
	finalAbs := strings.TrimSuffix(srcAbs, filepath.Ext(srcAbs)) + outExt
	if finalAbs == srcAbs {
		return nil
	}
	finalInfo, err := os.Lstat(finalAbs)
	if err != nil {
		return nil
	}
	// On case-insensitive filesystems Movie.MKV and Movie.mkv are the source itself, which is fine to replace.
	if srcInfo, serr := os.Lstat(srcAbs); serr == nil && os.SameFile(srcInfo, finalInfo) {
		return nil
	}
	return fmt.Errorf("%q already exists in this folder, so the converted file cannot take that name; rename or remove one of the two files, or convert without replacing the original", filepath.Base(finalAbs))
}
