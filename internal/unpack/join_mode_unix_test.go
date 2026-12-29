//go:build !windows

package unpack

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestJoinedFileFollowsTheUmask(t *testing.T) {
	for _, tc := range []struct {
		umask int
		want  os.FileMode
	}{{0o022, 0o644}, {0o002, 0o664}, {0o077, 0o600}} {
		dir := t.TempDir()
		for _, part := range []string{"movie.mkv.001", "movie.mkv.002"} {
			if err := os.WriteFile(filepath.Join(dir, part), []byte("part"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		old := syscall.Umask(tc.umask)
		_, err := JoinSplitFiles(context.Background(), dir, nil)
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, "movie.mkv"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != tc.want {
			t.Errorf("umask %03o: the joined file has mode %o, want %o", tc.umask, st.Mode().Perm(), tc.want)
		}
	}
}
