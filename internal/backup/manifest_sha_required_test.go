package backup

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestDecryptRejectsManifestMissingDBSHA256(t *testing.T) {
	pass := "Valid-Long-Passphrase-123!"
	kdf := KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 << 10}
	salt := bytes.Repeat([]byte{0x11}, SaltSize)
	nonceBase := bytes.Repeat([]byte{0x22}, NonceSize)
	header := buildHeader(kdf, salt, nonceBase)
	key := deriveKey(pass, salt, kdf)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}

	// Build a valid GCM-authenticated payload whose manifest intentionally omits DBSHA256
	payload := []byte("SQLite format 3\x00dummy-body")
	manifestBytes, _ := json.Marshal(Manifest{
		AppVersion: "0.0.134",
		Source:     "vibarr",
		DBSize:     int64(len(payload)),
		DBSHA256:   "", // omitted!
	})
	var plain bytes.Buffer
	var mlen [4]byte
	binary.BigEndian.PutUint32(mlen[:], uint32(len(manifestBytes)))
	plain.Write(mlen[:])
	plain.Write(manifestBytes)
	gz := gzip.NewWriter(&plain)
	_, _ = gz.Write(payload)
	_ = gz.Close()

	var archive bytes.Buffer
	archive.Write(header[:])
	var aad [HeaderSize + 1]byte
	copy(aad[:HeaderSize], header[:])
	aad[HeaderSize] = 0x01
	nonce := chunkNonce(nonceBase, 0)
	ct := gcm.Seal(nil, nonce[:], plain.Bytes(), aad[:])
	var recHdr [5]byte
	recHdr[0] = 0x01
	binary.BigEndian.PutUint32(recHdr[1:5], uint32(len(ct)))
	archive.Write(recHdr[:])
	archive.Write(ct)

	out := filepath.Join(t.TempDir(), "out.db")
	_, err = DecryptToFile(&archive, pass, out)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected ErrCorrupt when manifest omits DBSHA256, got %v", err)
	}
}
