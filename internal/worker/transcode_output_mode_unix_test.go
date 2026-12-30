//go:build !windows

package worker

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestConvertedFileKeepsNormalReadPermissions(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	for name, replace := range map[string]bool{"next to the original": false, "replacing the original": true} {
		t.Run(name, func(t *testing.T) {
			f := newLaneFixture(t, `printf 'small' > "$out"`, "10.0", "10.0")
			f.writeSource("Movie.mkv", "an original that is larger than its conversion")
			row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", replace)
			if row.State != "completed" || row.OutputRelPath == "" {
				t.Fatalf("conversion did not finish: state=%q error=%q", row.State, row.Error)
			}
			out := filepath.Join(f.mediaDir, filepath.FromSlash(row.OutputRelPath))
			if got := readFile(t, out); got != "small" {
				t.Fatalf("the output is not the converted file: %q", got)
			}
			st, err := os.Stat(out)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != 0o644 {
				t.Errorf("the converted file has mode %o, want 644", st.Mode().Perm())
			}
		})
	}
}
