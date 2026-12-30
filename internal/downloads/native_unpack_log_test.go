package downloads

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// When repair is impossible the log says, file by file, what is missing and what is damaged.
func TestUnrepairableDownloadLogsEachDamagedFile(t *testing.T) {
	logs := captureLogs(t)
	dir := stagedSet(t, "par2")
	for _, name := range []string{"set.part1.rar", "set.part3.rar"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	flipJobBytes(t, filepath.Join(dir, "set.part2.rar"), 1000)
	if err := finalize(dir, 3, ""); err == nil {
		t.Fatal("expected the repair to be impossible")
	}
	out := logs.String()
	for _, want := range []string{"usenet repair impossible", filepath.Base(dir), "set.part1.rar (absent", "set.part3.rar (absent", "set.part2.rar (1 of"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
}
