package backup

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A backup file is untrusted until it decrypts. Its header must not be able to make the server
// set aside more key-derivation memory than a small host has: a 68-byte file asking for 1 GiB
// used to push the process past 1 GiB of RAM for several seconds per upload.
func TestArchiveHeaderCannotDemandMoreMemoryThanASmallHostHas(t *testing.T) {
	for _, memKiB := range []uint32{1024 * 1024, 512 * 1024, MaxKDFMemoryKiB + 1} {
		hdr := buildHeader(KDFParams{Time: 1, MemoryKiB: memKiB, Threads: 1, ChunkSize: DefaultChunkSize}, make([]byte, SaltSize), make([]byte, NonceSize))
		start := time.Now()
		_, err := DecryptToFile(bytes.NewReader(hdr[:]), "valid-long-passphrase", filepath.Join(t.TempDir(), "x.db"))
		if !errors.Is(err, ErrBadHeader) {
			t.Errorf("header asking for %d MiB: got %v, want ErrBadHeader", memKiB/1024, err)
		}
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Errorf("header asking for %d MiB took %v: it must be refused before any key derivation", memKiB/1024, elapsed)
		}
	}
	if MaxKDFMemoryKiB > 256*1024 {
		t.Errorf("restore accepts up to %d MiB of key-derivation memory, more than the 256 MiB a small host can spare", MaxKDFMemoryKiB/1024)
	}
	// Every archive Vibarr writes stays well inside the accepted range.
	if err := validateKDFBounds(DefaultKDF); err != nil {
		t.Errorf("the default export settings are refused: %v", err)
	}
	if DefaultKDF.MemoryKiB*2 > MaxKDFMemoryKiB {
		t.Errorf("accepted range (%d MiB) leaves no headroom over the export default (%d MiB)", MaxKDFMemoryKiB/1024, DefaultKDF.MemoryKiB/1024)
	}
}
