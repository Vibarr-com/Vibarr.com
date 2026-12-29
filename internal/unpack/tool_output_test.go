package unpack

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A file or entry name holding the word password must not turn an ordinary
// tool failure into a password error.
func TestToolFailureIsNotReadAsPasswordFromNames(t *testing.T) {
	cases := []struct {
		label, archive, tool, script string
		kind                         Kind
	}{
		{"unar archive name", "password-protected.rar", "unar",
			`for last; do :; done; echo "$last: Couldn't recognize the archive format."; exit 1`, KindUnsupported},
		{"unar entry name", "plain.rar", "unar",
			`echo "password.txt (60 B)... Failed! (Wrong checksum)"; exit 1`, KindCorrupt},
		{"7zz archive name", "wrong password.7z", "7zz",
			`for last; do :; done; echo "ERROR: $last"; echo "Can't open as archive: 1"; exit 2`, KindUnsupported},
		{"unrar archive name", "incorrect password.rar", "unrar",
			`echo "Extracting from $7"; echo "a.mkv - checksum error"; exit 3`, KindCorrupt},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			_, config, _ := isolateTools(t)
			stubTool(t, config, tc.tool, tc.script)
			path := filepath.Join(t.TempDir(), tc.archive)
			if err := os.WriteFile(path, []byte("a format only an external tool understands"), 0o644); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "out")
			_, err := ExternalExtract(context.Background(), path, Options{Dest: dest})
			wantKind(t, err, tc.kind)
			wantUntouched(t, dest)
		})
	}
}
