package creators

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return NewService(dbm)
}

// writeStubDownloader installs a shell stand-in for yt-dlp; body can use $home, the channel folder.
func writeStubDownloader(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is unix-only")
	}
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in home:*) home=\"${a#home:}\";; esac; done\n" + body
	bin := filepath.Join(t.TempDir(), "yt-dlp-stub")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}
