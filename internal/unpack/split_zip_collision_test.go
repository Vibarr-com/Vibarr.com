package unpack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRARVolumeResolutionIgnoresSplitZipVolumes(t *testing.T) {
	dir := t.TempDir()

	rarPath := filepath.Join(dir, "release.rar")
	r00Path := filepath.Join(dir, "release.r00")
	zipPath := filepath.Join(dir, "release.zip")
	z01Path := filepath.Join(dir, "release.z01")
	z02Path := filepath.Join(dir, "release.z02")

	// Minimal valid RAR5 signatures on the RAR volumes; ZIP signatures on the split ZIP volumes.
	rarHead := append([]byte{}, rar5Signature...)
	rarHead = append(rarHead, make([]byte, 32)...)
	zipHead := []byte{'P', 'K', 0x07, 0x08, 0x00, 0x00}

	for path, data := range map[string][]byte{
		rarPath: rarHead,
		r00Path: rarHead,
		zipPath: append([]byte{}, zipMagic...),
		z01Path: zipHead,
		z02Path: zipHead,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. resolveRARSet must include only the RAR volumes (.rar + .r00), with zero gaps from .z01/.z02.
	vs, err := resolveRARSet(rarPath)
	if err != nil {
		t.Fatalf("resolveRARSet failed: %v", err)
	}
	if gap := vs.firstGap(); gap >= 0 {
		t.Fatalf("resolveRARSet falsely included split ZIP volumes, creating missing gap at %d (paths=%d)", gap, len(vs.paths))
	}
	present := vs.present()
	if len(present) != 2 {
		t.Fatalf("resolveRARSet present = %v, want only release.rar and release.r00", present)
	}

	// 2. VolumeFiles for release.rar must NEVER include release.z01 or release.z02 (cleanup safety).
	vols := VolumeFiles(rarPath)
	for _, v := range vols {
		base := filepath.Base(v)
		if base == "release.z01" || base == "release.z02" {
			t.Fatalf("VolumeFiles(%q) wrongly matched split ZIP volume %q", rarPath, base)
		}
	}
	if len(vols) != 2 {
		t.Fatalf("VolumeFiles(%q) = %v, want 2 RAR files", rarPath, vols)
	}

	// 3. locate on a split ZIP .z01 must return KindUnsupported, not treat it as a RAR continuation.
	_, err = locate(z01Path)
	if !IsKind(err, KindUnsupported) {
		t.Fatalf("locate(%q) err = %v, want KindUnsupported", z01Path, err)
	}

	// 4. Genuine RAR-header .z01 files (large old-style RAR sets) are still recognized.
	realZ01 := filepath.Join(dir, "bigset.z01")
	realRar := filepath.Join(dir, "bigset.rar")
	if err := os.WriteFile(realRar, rarHead, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realZ01, rarHead, 0o600); err != nil {
		t.Fatal(err)
	}
	bigVols := VolumeFiles(realRar)
	if len(bigVols) != 2 {
		t.Fatalf("genuine RAR .z01 should still be matched by VolumeFiles: got %v", bigVols)
	}
}
