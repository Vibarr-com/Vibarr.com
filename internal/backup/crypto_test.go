package backup

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var testKDF = KDFParams{
	Time:      1,
	MemoryKiB: 8 * 1024,
	Threads:   1,
	ChunkSize: 64 * 1024, // 64 KiB for multi-chunk tests
}

func writeTempData(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.db")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRoundTripMultiChunkAndExactMultiple(t *testing.T) {
	sizes := []int{
		3500*1024 + 137, // ~3.5 MiB multi-chunk
		128 * 1024,      // exact multiple of 64 KiB
		17,              // tiny single chunk
	}
	pass := "correct-horse-battery-staple-99"

	for _, sz := range sizes {
		raw := make([]byte, sz)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		src := writeTempData(t, raw)

		var archive bytes.Buffer
		inManifest := Manifest{AppVersion: "0.0.26", CreatedAt: "2026-12-11T06:30:00Z", PageSize: 4096}
		if err := EncryptSnapshot(&archive, src, pass, testKDF, inManifest); err != nil {
			t.Fatalf("EncryptSnapshot(sz=%d): %v", sz, err)
		}

		outPath := filepath.Join(t.TempDir(), "out.db")
		gotManifest, err := DecryptToFile(bytes.NewReader(archive.Bytes()), pass, outPath)
		if err != nil {
			t.Fatalf("DecryptToFile(sz=%d): %v", sz, err)
		}
		got, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, got) {
			t.Fatalf("sz=%d: decrypted payload mismatch", sz)
		}
		if gotManifest.AppVersion != "0.0.26" || gotManifest.DBSize != int64(sz) || gotManifest.Source != "vibarr" {
			t.Fatalf("unexpected manifest: %+v", gotManifest)
		}
	}
}

func TestWrongPassphraseAndTamper(t *testing.T) {
	raw := make([]byte, 200*1024)
	_, _ = rand.Read(raw)
	src := writeTempData(t, raw)
	pass := "super-secret-passphrase-2026"

	var archive bytes.Buffer
	if err := EncryptSnapshot(&archive, src, pass, testKDF, Manifest{AppVersion: "0.0.26"}); err != nil {
		t.Fatal(err)
	}
	orig := archive.Bytes()

	// 1. Wrong passphrase
	if _, err := DecryptToFile(bytes.NewReader(orig), "wrong-passphrase-that-is-long", filepath.Join(t.TempDir(), "a.db")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("wrong pass: got %v, want ErrAuthFailed", err)
	}

	// 2. Header param tamper (argon_time byte at offset 15) -> header is bound as AAD!
	tamperedHdr := append([]byte(nil), orig...)
	tamperedHdr[15] ^= 0x01 // time 1 -> 0 or 2 (ensure valid bound: 1 -> 2)
	binary.BigEndian.PutUint32(tamperedHdr[12:16], 2)
	if _, err := DecryptToFile(bytes.NewReader(tamperedHdr), pass, filepath.Join(t.TempDir(), "b.db")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("header param tamper: got %v, want ErrAuthFailed", err)
	}

	// 3. Ciphertext bit flip inside first chunk
	tamperedCT := append([]byte(nil), orig...)
	tamperedCT[HeaderSize+5+10] ^= 0x80
	if _, err := DecryptToFile(bytes.NewReader(tamperedCT), pass, filepath.Join(t.TempDir(), "c.db")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("ciphertext bit flip: got %v, want ErrAuthFailed", err)
	}

	// 4. GCM tag bit flip (last byte of archive)
	tamperedTag := append([]byte(nil), orig...)
	tamperedTag[len(tamperedTag)-1] ^= 0x01
	if _, err := DecryptToFile(bytes.NewReader(tamperedTag), pass, filepath.Join(t.TempDir(), "d.db")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("tag bit flip: got %v, want ErrAuthFailed", err)
	}

	// 5. Trailing garbage after final chunk
	trailing := append(append([]byte(nil), orig...), 'X')
	if _, err := DecryptToFile(bytes.NewReader(trailing), pass, filepath.Join(t.TempDir(), "e.db")); !errors.Is(err, ErrTrailingData) {
		t.Fatalf("trailing data: got %v, want ErrTrailingData", err)
	}

	// 6. Truncation (drop final chunk)
	// Parse chunk 0 length to slice cleanly right after chunk 0 (keeping only non-final chunk(s))
	c0Len := binary.BigEndian.Uint32(orig[HeaderSize+1 : HeaderSize+5])
	truncated := orig[:HeaderSize+5+int(c0Len)]
	if _, err := DecryptToFile(bytes.NewReader(truncated), pass, filepath.Join(t.TempDir(), "f.db")); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncation: got %v, want ErrTruncated", err)
	}

	// 7. Chunk swap (swap chunk 0 and chunk 1)
	c1Off := HeaderSize + 5 + int(c0Len)
	c1Len := binary.BigEndian.Uint32(orig[c1Off+1 : c1Off+5])
	chunk0 := orig[HeaderSize : HeaderSize+5+int(c0Len)]
	chunk1 := orig[c1Off : c1Off+5+int(c1Len)]
	rest := orig[c1Off+5+int(c1Len):]
	var swapped bytes.Buffer
	swapped.Write(orig[:HeaderSize])
	swapped.Write(chunk1)
	swapped.Write(chunk0)
	swapped.Write(rest)
	if _, err := DecryptToFile(bytes.NewReader(swapped.Bytes()), pass, filepath.Join(t.TempDir(), "g.db")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("chunk swap: got %v, want ErrAuthFailed", err)
	}
}

func TestHeaderValidationAndKDFBounds(t *testing.T) {
	// Bad magic
	if _, err := DecryptToFile(bytes.NewReader(bytes.Repeat([]byte("X"), 128)), "valid-long-passphrase", filepath.Join(t.TempDir(), "a.db")); !errors.Is(err, ErrNotVbrbak) {
		t.Fatalf("bad magic: got %v, want ErrNotVbrbak", err)
	}
	// Unsupported version
	var hdr [HeaderSize]byte
	copy(hdr[0:8], Magic)
	hdr[8] = 0x02
	if _, err := DecryptToFile(bytes.NewReader(hdr[:]), "valid-long-passphrase", filepath.Join(t.TempDir(), "b.db")); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("bad ver: got %v, want ErrUnsupportedVersion", err)
	}
	// Out-of-bounds KDF (4 GiB memory) MUST be rejected instantly before running Argon2id!
	badKDF := buildHeader(KDFParams{Time: 3, MemoryKiB: 4 * 1024 * 1024, Threads: 4, ChunkSize: DefaultChunkSize}, make([]byte, 16), make([]byte, 12))
	start := time.Now()
	_, err := DecryptToFile(bytes.NewReader(badKDF[:]), "valid-long-passphrase", filepath.Join(t.TempDir(), "c.db"))
	elapsed := time.Since(start)
	if !errors.Is(err, ErrBadHeader) {
		t.Fatalf("4GiB kdf: got %v, want ErrBadHeader", err)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("KDF bounds check took too long (%v) — must reject before KDF!", elapsed)
	}
}

func TestShortAndUnicodePassphrases(t *testing.T) {
	if err := ValidatePassphrase("12345678901"); !errors.Is(err, ErrWeakPassphrase) {
		t.Fatalf("11 runes should fail, got %v", err)
	}
	if err := ValidatePassphrase("            "); !errors.Is(err, ErrWeakPassphrase) {
		t.Fatalf("whitespace-only should fail, got %v", err)
	}
	// 12 multi-byte UTF-8 runes should pass
	if err := ValidatePassphrase("éééééééééééé"); err != nil {
		t.Fatalf("12 multibyte runes should pass, got %v", err)
	}
}

func TestZipBombDecompressionCap(t *testing.T) {
	// Hand-craft a validly encrypted archive whose gzip expands to 4 MiB of zeros,
	// while claiming db_size = 1024 (or exceeding a 1 MiB cap).
	pass := "zip-bomb-test-passphrase-2026"
	var gzBuf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	zeros := make([]byte, 4*1024*1024)
	_, _ = gz.Write(zeros)
	_ = gz.Close()

	sum := sha256.Sum256(zeros)
	manifest := Manifest{
		AppVersion: "0.0.26",
		Source:     "vibarr",
		DBSize:     1024, // lies: actual gzip expands to 4 MiB!
		DBSHA256:   hex.EncodeToString(sum[:]),
	}
	mRaw, _ := json.Marshal(manifest)
	var pt bytes.Buffer
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(mRaw)))
	pt.Write(lenBuf[:])
	pt.Write(mRaw)
	pt.Write(gzBuf.Bytes())

	salt := make([]byte, SaltSize)
	nonceBase := make([]byte, NonceSize)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonceBase)
	hdr := buildHeader(testKDF, salt, nonceBase)
	key := deriveKey(pass, salt, testKDF)
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)

	var aad [HeaderSize + 1]byte
	copy(aad[:HeaderSize], hdr[:])
	aad[HeaderSize] = 0x01
	nonce := chunkNonce(nonceBase, 0)
	ct := gcm.Seal(nil, nonce[:], pt.Bytes(), aad[:])

	var archive bytes.Buffer
	archive.Write(hdr[:])
	var recHdr [5]byte
	recHdr[0] = 0x01
	binary.BigEndian.PutUint32(recHdr[1:5], uint32(len(ct)))
	archive.Write(recHdr[:])
	archive.Write(ct)

	outPath := filepath.Join(t.TempDir(), "bomb.db")
	_, err := decryptToFileWithCap(bytes.NewReader(archive.Bytes()), pass, outPath, 1024*1024)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("zip bomb: got %v, want ErrDecompressedTooLarge", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("zip bomb temp output file should have been removed")
	}
}
