package backup

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The decrypted stream is about as large as the archive, so a disk without room for it is refused
// before anything is written next to the live database.
func TestDecryptRefusesBeforeFillingTheDisk(t *testing.T) {
	pass := "correct-horse-battery-staple-99"
	raw := make([]byte, 1<<20)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backup.vbrbak")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := EncryptSnapshot(out, writeTempData(t, raw), pass, testKDF, Manifest{AppVersion: "test", PageSize: 4096}); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	prev := freeSpaceGB
	t.Cleanup(func() { freeSpaceGB = prev })
	streamed := int64(0)
	freeSpaceGB = func(string) (float64, error) {
		streams, _ := filepath.Glob(filepath.Join(tmpDir, "*.decstream"))
		for _, p := range streams {
			if st, err := os.Stat(p); err == nil {
				streamed = max(streamed, st.Size())
			}
		}
		return 64.5 / 1024, nil // room for the headroom, not for the archive
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, err = VerifyArchive(context.Background(), f, tmpDir, pass)
	if err == nil || !strings.Contains(err.Error(), "insufficient free disk space") {
		t.Fatalf("VerifyArchive = %v, want insufficient free disk space", err)
	}
	if streamed > 0 {
		t.Errorf("%d bytes were decrypted to disk before free space was checked", streamed)
	}
}
