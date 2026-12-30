package downloads

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCycle161MagicByteDeobfuscationArchiveAndVideo(t *testing.T) {
	dir := t.TempDir()

	// Build an obfuscated extensionless MKV (EBML magic) inside an obfuscated extensionless ZIP!
	ebmlPayload := append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01}, bytes.Repeat([]byte("V"), 64)...)
	obfZip := buildTestZipBytes(t, map[string][]byte{
		"d41d8cd98f00": ebmlPayload,
	})
	if err := os.WriteFile(filepath.Join(dir, "a7f9c2e8b1d4"), obfZip, 0o644); err != nil {
		t.Fatalf("write obfuscated zip: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a7f9c2e8b1d4.par2"), []byte("PAR2"), 0o644); err != nil {
		t.Fatalf("write par2: %v", err)
	}

	if err := finalizeNativeJob(context.Background(), dir, 0, 1, ""); err != nil {
		t.Fatalf("finalizeNativeJob failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "d41d8cd98f00.mkv"))
	if err != nil {
		t.Fatalf("expected extensionless MKV inside extensionless ZIP to be unpacked and renamed to .mkv: %v", err)
	}
	if !bytes.Equal(got, ebmlPayload) {
		t.Fatalf("deobfuscated MKV contents mismatch")
	}
	for _, gone := range []string{"a7f9c2e8b1d4", "a7f9c2e8b1d4.zip", "a7f9c2e8b1d4.par2", "d41d8cd98f00"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be cleaned/renamed", gone)
		}
	}
}

func TestCycle161MagicByteDeobfuscationDirectPostMP4AndAVIAndPar2Cleanup(t *testing.T) {
	dir := t.TempDir()

	// Direct-posted obfuscated .bin containing MP4 ftyp header + numeric .1 containing AVI header + plain README + .par2
	mp4Bytes := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{0}, 32)...)
	aviBytes := append([]byte{'R', 'I', 'F', 'F', 0x20, 0x00, 0x00, 0x00, 'A', 'V', 'I', ' '}, bytes.Repeat([]byte{0}, 32)...)
	_ = os.WriteFile(filepath.Join(dir, "file-001.bin"), mp4Bytes, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "c9a8b7.1"), aviBytes, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "README"), []byte("plain text notes without media magic"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "direct.par2"), []byte("PAR2"), 0o644)

	if err := finalizeNativeJob(context.Background(), dir, 0, 1, ""); err != nil {
		t.Fatalf("finalizeNativeJob failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "file-001.mp4")); err != nil {
		t.Fatalf("expected file-001.bin -> file-001.mp4: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "c9a8b7.avi")); err != nil {
		t.Fatalf("expected c9a8b7.1 -> c9a8b7.avi: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "README")); err != nil {
		t.Fatalf("expected plain README to remain untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "direct.par2")); !os.IsNotExist(err) {
		t.Fatalf("expected direct-post leftover direct.par2 to be cleaned up")
	}
}

func TestCycle161ExtractZipBlocksSymlinkEntries(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: "escape.mkv", Method: zip.Store}
	hdr.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("CreateHeader: %v", err)
	}
	_, _ = w.Write([]byte("/etc/passwd"))
	_ = zw.Close()

	if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write evil.zip: %v", err)
	}
	err = finalizeNativeJob(context.Background(), dir, 0, 1, "")
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "symlink") {
		t.Fatalf("expected symlink entry in ZIP to be blocked, got err=%v", err)
	}
}
