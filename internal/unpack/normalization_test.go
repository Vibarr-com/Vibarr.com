package unpack

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// Some file systems treat composed and decomposed spellings of a name as the
// same file; an unpacked file must never replace one that is already there.
func TestEquivalentUnicodeNameIsNotOverwritten(t *testing.T) {
	const composed, decomposed = "café.txt", "café.txt"
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, decomposed), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, composed)); err != nil {
		t.Skip("this file system keeps both spellings apart")
	}
	archive := writeZip(t, func(zw *zip.Writer) {
		w, err := zw.Create(composed)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("theirs"))
	})
	res, err := extract(t, archive, Options{Dest: dest})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, decomposed)); string(got) != "mine" {
		t.Fatalf("existing file was replaced, it now holds %q", got)
	}
	if len(res.Files) != 1 {
		t.Fatalf("want one file, got %v", res.Files)
	}
	if got, _ := os.ReadFile(res.Files[0]); string(got) != "theirs" {
		t.Fatalf("unpacked file holds %q", got)
	}
}
