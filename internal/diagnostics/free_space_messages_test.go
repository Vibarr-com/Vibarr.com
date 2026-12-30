package diagnostics

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestFreeSpaceUnreadableDetailNamesTheCause(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errVolumeUnresponsive, "did not answer in time"},
		{&os.PathError{Op: "statfs", Path: "/config", Err: syscall.ENOENT}, "does not exist"},
		{&os.PathError{Op: "statfs", Path: "/config", Err: syscall.EACCES}, "no permission"},
		{&os.PathError{Op: "statfs", Path: "/config", Err: syscall.EIO}, "did not respond normally"},
	}
	for _, c := range cases {
		got := freeSpaceUnreadableDetail("/config", c.err)
		assertPlain(t, got)
		if strings.Contains(got, "statfs") || !strings.Contains(got, c.want) || !strings.Contains(got, "/config") {
			t.Errorf("%v: detail %q, want the folder and %q", c.err, got, c.want)
		}
	}
}
