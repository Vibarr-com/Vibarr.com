package backup

import (
	"bufio"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"golang.org/x/crypto/argon2"
)

const (
	Magic            = "VBRBAK01"
	FormatVersion    = 0x01
	KDFArgon2id      = 0x01
	CipherAES256GCM  = 0x01
	FlagGzip         = 0x01
	HeaderSize       = 64
	SaltSize         = 16
	NonceSize        = 12
	DefaultChunkSize = 1 << 20 // 1 MiB
	MinChunkSize     = 4 << 10 // 4 KiB
	MaxChunkSize     = 4 << 20 // 4 MiB
	MaxManifestBytes = 64 << 10
	MaxSnapshotBytes = 4 << 30 // 4 GiB hard cap for both export and restore

	// Per-chunk framing overhead in a .vbrbak stream: 1-byte final flag + 4-byte ciphertext length + 16-byte AES-GCM tag.
	chunkFrameOverhead = 1 + 4 + 16

	MinPassphraseRunes = 12
	MaxPassphraseBytes = 1024

	// KDF bounds enforced BEFORE running Argon2id on untrusted archive headers.
	MinKDFTime      uint32 = 1
	MaxKDFTime      uint32 = 10
	MinKDFMemoryKiB uint32 = 8 * 1024   // 8 MiB
	MaxKDFMemoryKiB uint32 = 256 * 1024 // 256 MiB: four times what exports use, and within reach of a small host
	MinKDFThreads   uint8  = 1
	MaxKDFThreads   uint8  = 16
)

var (
	ErrNotVbrbak            = errors.New("not a Vibarr encrypted backup (.vbrbak)")
	ErrUnsupportedVersion   = errors.New("unsupported .vbrbak format version")
	ErrBadHeader            = errors.New("malformed .vbrbak header or out-of-bounds KDF parameters")
	ErrAuthFailed           = errors.New("wrong passphrase, or the file is corrupted or tampered")
	ErrTruncated            = errors.New("encrypted backup is truncated (missing final chunk)")
	ErrTrailingData         = errors.New("unexpected trailing data after final encrypted chunk")
	ErrDecompressedTooLarge = errors.New("decompressed backup exceeds allowed size limit")
	ErrArchiveTooLarge      = errors.New("database exceeds maximum encrypted archive size")
	ErrCorrupt              = errors.New("decrypted backup payload is corrupted")
	ErrWeakPassphrase       = errors.New("passphrase must be 12..1024 characters of valid UTF-8 and not all whitespace")
	ErrUntrustedSchema      = errors.New("backup contains forbidden SQLite triggers or views")
	ErrNoActiveOwner        = errors.New("backup does not contain an active owner account")
	ErrMaintenanceBusy      = errors.New("other work did not stop in time, so nothing was restored; try again in a moment")
)

// MaxArchiveUploadBytes returns the exact upper bound for a valid multipart .vbrbak upload,
// accounting for header, manifest, maximum snapshot + managed-file payloads, worst-case
// MinChunkSize encryption framing overhead, and multipart envelope padding.
func MaxArchiveUploadBytes() int64 {
	const maxPlain int64 = MaxSnapshotBytes + MaxManagedTotalBytes + (16 << 20)
	const maxChunks int64 = (maxPlain+MinChunkSize-1)/MinChunkSize + 2
	const multipartMargin int64 = 16 << 20
	return HeaderSize + MaxManifestBytes + maxPlain + maxChunks*chunkFrameOverhead + multipartMargin
}

// KDFParams holds Argon2id parameters stored in the .vbrbak header.
type KDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
	ChunkSize uint32 // optional override; 0 defaults to DefaultChunkSize
}

// DefaultKDF is used for production exports (64 MiB, 3 passes, 4 threads).
var DefaultKDF = KDFParams{
	Time:      3,
	MemoryKiB: 64 * 1024,
	Threads:   4,
	ChunkSize: DefaultChunkSize,
}

// kdfSem serializes Argon2id derivations so concurrent requests cannot OOM the host.
var kdfSem = make(chan struct{}, 1)

// Manifest is embedded inside the authenticated plaintext payload ahead of the gzipped SQLite DB.
type Manifest struct {
	AppVersion string   `json:"app_version"`
	CreatedAt  string   `json:"created_at"`
	Source     string   `json:"source"`
	DBSize     int64    `json:"db_size"`
	DBSHA256   string   `json:"db_sha256"`
	PageSize   int      `json:"page_size,omitempty"`
	Tables     []string `json:"tables,omitempty"`
	// VaultKey is stored ONLY inside the Argon2id + AES-256-GCM encrypted .vbrbak manifest so
	// restoring a backup onto a fresh server can seamlessly re-seal all credentials under the
	// new server's local vault key. VerifyArchive and RestoreArchive always clear it before
	// returning Manifest to callers or HTTP responses.
	VaultKey string `json:"vault_key,omitempty"`
	// InstallationID and ManagedFiles are absent in archives written before they existed; readers
	// treat a missing inventory as "no managed files".
	InstallationID      string        `json:"installation_id,omitempty"`
	ManagedFilesVersion int           `json:"managed_files_version,omitempty"`
	ManagedFiles        []ManagedFile `json:"managed_files,omitempty"`
}

// ValidatePassphrase checks passphrase rules without trimming or altering bytes.
func ValidatePassphrase(pass string) error {
	if !utf8.ValidString(pass) {
		return ErrWeakPassphrase
	}
	if len(pass) > MaxPassphraseBytes {
		return ErrWeakPassphrase
	}
	if utf8.RuneCountInString(pass) < MinPassphraseRunes {
		return ErrWeakPassphrase
	}
	if strings.TrimSpace(pass) == "" {
		return ErrWeakPassphrase
	}
	return nil
}

func validateKDFBounds(p KDFParams) error {
	if p.Time < MinKDFTime || p.Time > MaxKDFTime {
		return ErrBadHeader
	}
	if p.MemoryKiB < MinKDFMemoryKiB || p.MemoryKiB > MaxKDFMemoryKiB {
		return ErrBadHeader
	}
	if p.Threads < MinKDFThreads || p.Threads > MaxKDFThreads {
		return ErrBadHeader
	}
	cs := p.ChunkSize
	if cs == 0 {
		cs = DefaultChunkSize
	}
	if cs < MinChunkSize || cs > MaxChunkSize {
		return ErrBadHeader
	}
	return nil
}

func deriveKey(pass string, salt []byte, p KDFParams) []byte {
	kdfSem <- struct{}{}
	defer func() { <-kdfSem }()
	return argon2.IDKey([]byte(pass), salt, p.Time, p.MemoryKiB, p.Threads, 32)
}

func buildHeader(p KDFParams, salt, nonceBase []byte) [HeaderSize]byte {
	var h [HeaderSize]byte
	copy(h[0:8], Magic)
	h[8] = FormatVersion
	h[9] = KDFArgon2id
	h[10] = CipherAES256GCM
	h[11] = FlagGzip
	binary.BigEndian.PutUint32(h[12:16], p.Time)
	binary.BigEndian.PutUint32(h[16:20], p.MemoryKiB)
	h[20] = p.Threads
	// h[21:24] reserved = 0
	cs := p.ChunkSize
	if cs == 0 {
		cs = DefaultChunkSize
	}
	binary.BigEndian.PutUint32(h[24:28], cs)
	copy(h[28:44], salt)
	copy(h[44:56], nonceBase)
	// h[56:64] reserved2 = 0
	return h
}

func parseHeader(h [HeaderSize]byte) (KDFParams, []byte, []byte, error) {
	if string(h[0:8]) != Magic {
		return KDFParams{}, nil, nil, ErrNotVbrbak
	}
	if h[8] != FormatVersion {
		return KDFParams{}, nil, nil, ErrUnsupportedVersion
	}
	if h[9] != KDFArgon2id || h[10] != CipherAES256GCM || h[11] != FlagGzip {
		return KDFParams{}, nil, nil, ErrBadHeader
	}
	if h[21] != 0 || h[22] != 0 || h[23] != 0 {
		return KDFParams{}, nil, nil, ErrBadHeader
	}
	for i := 56; i < 64; i++ {
		if h[i] != 0 {
			return KDFParams{}, nil, nil, ErrBadHeader
		}
	}
	p := KDFParams{
		Time:      binary.BigEndian.Uint32(h[12:16]),
		MemoryKiB: binary.BigEndian.Uint32(h[16:20]),
		Threads:   h[20],
		ChunkSize: binary.BigEndian.Uint32(h[24:28]),
	}
	if err := validateKDFBounds(p); err != nil {
		return KDFParams{}, nil, nil, err
	}
	salt := append([]byte(nil), h[28:44]...)
	nonceBase := append([]byte(nil), h[44:56]...)
	return p, salt, nonceBase, nil
}

func chunkNonce(base []byte, seq uint64) [NonceSize]byte {
	var out [NonceSize]byte
	copy(out[:], base)
	var ctr [8]byte
	binary.BigEndian.PutUint64(ctr[:], seq)
	for i := 0; i < 8; i++ {
		out[4+i] ^= ctr[i]
	}
	return out
}

func fileSizeAndSHA256(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// EncryptSnapshot writes an authenticated, gzip-compressed .vbrbak archive for dbPath to w.
func EncryptSnapshot(w io.Writer, dbPath, pass string, kdf KDFParams, manifest Manifest) error {
	return encryptArchive(w, dbPath, nil, pass, kdf, &manifest)
}

// encryptArchive streams uint32(manifestLen) || manifest || gzip(db) [|| gzip(managed files)]
// through the chunked AES-GCM writer. Managed file contents follow the database as one extra gzip
// member, in inventory order, so older readers that stop after the database still accept it.
func encryptArchive(w io.Writer, dbPath string, files []managedSource, pass string, kdf KDFParams, manifest *Manifest) error {
	if err := ValidatePassphrase(pass); err != nil {
		return err
	}
	if kdf.ChunkSize == 0 {
		kdf.ChunkSize = DefaultChunkSize
	}
	if err := validateKDFBounds(kdf); err != nil {
		return err
	}

	dbSize, dbHash, err := fileSizeAndSHA256(dbPath)
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}
	if dbSize <= 0 || dbSize > MaxSnapshotBytes {
		return fmt.Errorf("snapshot size %d exceeds limit %d", dbSize, int64(MaxSnapshotBytes))
	}

	manifest.Source = "vibarr"
	manifest.DBSize = dbSize
	manifest.DBSHA256 = dbHash
	manifest.ManagedFiles = nil
	manifest.ManagedFilesVersion = 0
	if len(files) > 0 {
		manifest.ManagedFilesVersion = ManagedFilesFormat
		manifest.ManagedFiles = make([]ManagedFile, len(files))
		for i, f := range files {
			manifest.ManagedFiles[i] = f.ManagedFile
		}
	}
	manifestBytes, err := json.Marshal(*manifest)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	if len(manifestBytes) > MaxManifestBytes {
		return errors.New("manifest exceeds 64 KiB limit")
	}

	salt := make([]byte, SaltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return err
	}
	nonceBase := make([]byte, NonceSize)
	if _, err := io.ReadFull(rand.Reader, nonceBase); err != nil {
		return err
	}

	header := buildHeader(kdf, salt, nonceBase)
	key := deriveKey(pass, salt, kdf)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	if _, err := w.Write(header[:]); err != nil {
		return err
	}

	// Stream plaintext: uint32(manifestLen) || manifestJSON || gzip(dbPath)
	pr, pw := io.Pipe()
	go func() {
		var hdrLen [4]byte
		binary.BigEndian.PutUint32(hdrLen[:], uint32(len(manifestBytes)))
		if _, err := pw.Write(hdrLen[:]); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := pw.Write(manifestBytes); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		gz, err := gzip.NewWriterLevel(pw, gzip.DefaultCompression)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		src, err := os.Open(dbPath)
		if err != nil {
			_ = gz.Close()
			_ = pw.CloseWithError(err)
			return
		}
		_, copyErr := io.Copy(gz, src)
		closeSrcErr := src.Close()
		closeGzErr := gz.Close()
		if copyErr != nil {
			_ = pw.CloseWithError(copyErr)
			return
		}
		if closeSrcErr != nil {
			_ = pw.CloseWithError(closeSrcErr)
			return
		}
		if closeGzErr != nil {
			_ = pw.CloseWithError(closeGzErr)
			return
		}
		if len(files) > 0 {
			if err := writeManagedFiles(pw, files); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		_ = pw.Close()
	}()

	chunkSize := int(kdf.ChunkSize)
	buf := make([]byte, chunkSize+1)
	var aad [HeaderSize + 1]byte
	copy(aad[0:HeaderSize], header[:])
	var recHdr [5]byte

	carry := 0
	var seq uint64
	for {
		n, rerr := readFullOrEOF(pr, buf[carry:])
		total := carry + n
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			_ = pr.Close()
			return rerr
		}
		var pt []byte
		var finalFlag byte
		if total > chunkSize {
			pt = buf[:chunkSize]
			finalFlag = 0x00
		} else {
			pt = buf[:total]
			finalFlag = 0x01
		}

		nonce := chunkNonce(nonceBase, seq)
		aad[HeaderSize] = finalFlag
		ct := gcm.Seal(nil, nonce[:], pt, aad[:])

		recHdr[0] = finalFlag
		binary.BigEndian.PutUint32(recHdr[1:5], uint32(len(ct)))
		if _, err := w.Write(recHdr[:]); err != nil {
			_ = pr.Close()
			return err
		}
		if _, err := w.Write(ct); err != nil {
			_ = pr.Close()
			return err
		}

		if finalFlag == 0x01 {
			break
		}
		buf[0] = buf[chunkSize]
		carry = 1
		seq++
	}
	return pr.Close()
}

func readFullOrEOF(r io.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// DecryptToFile verifies the entire encrypted STREAM archive, checks for truncation/trailing data,
// validates the manifest and SHA-256 checksum, enforces decompression caps, and writes the verified
// SQLite snapshot to outPath (0600). No plaintext is acted on until all GCM tags verify.
func DecryptToFile(r io.Reader, pass, outPath string) (Manifest, error) {
	return decryptArchive(r, pass, outPath, "", MaxSnapshotBytes)
}

// DecryptArchive is DecryptToFile that also writes the archive's managed files (each verified
// against the inventory) below filesDir, keeping their relative paths.
func DecryptArchive(r io.Reader, pass, outPath, filesDir string) (Manifest, error) {
	return decryptArchive(r, pass, outPath, filesDir, MaxSnapshotBytes)
}

func decryptToFileWithCap(r io.Reader, pass, outPath string, maxSnapshot int64) (Manifest, error) {
	return decryptArchive(r, pass, outPath, "", maxSnapshot)
}

// freeSpaceGB reports free disk space; tests replace it to simulate a full disk.
var freeSpaceGB = diagnostics.FreeSpaceGB

func decryptArchive(r io.Reader, pass, outPath, filesDir string, maxSnapshot int64) (Manifest, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var header [HeaderSize]byte
	if _, err := io.ReadFull(br, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Manifest{}, ErrNotVbrbak
		}
		return Manifest{}, err
	}
	kdf, salt, nonceBase, err := parseHeader(header)
	if err != nil {
		return Manifest{}, err
	}
	if err := ValidatePassphrase(pass); err != nil {
		return Manifest{}, ErrAuthFailed
	}

	key := deriveKey(pass, salt, kdf)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return Manifest{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return Manifest{}, err
	}

	// Stage decrypted plaintext stream in a 0600 temp file until the final chunk authenticates.
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return Manifest{}, err
	}
	// The stream is about as large as the archive, so make sure it fits before writing any of it.
	if f, ok := r.(*os.File); ok {
		if st, serr := f.Stat(); serr == nil && st.Mode().IsRegular() {
			if freeGB, derr := freeSpaceGB(filepath.Dir(outPath)); derr == nil && freeGB >= 0 {
				needBytes := float64(st.Size() + (64 << 20))
				freeBytes := freeGB * (1024 * 1024 * 1024)
				if freeBytes < needBytes {
					return Manifest{}, fmt.Errorf("insufficient free disk space to unpack backup archive (need %.1f MB, free %.1f MB)", needBytes/(1024*1024), freeBytes/(1024*1024))
				}
			}
		}
	}
	streamPath := outPath + ".decstream"
	streamFile, err := os.OpenFile(streamPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return Manifest{}, err
	}
	cleanupStream := func() {
		_ = streamFile.Close()
		_ = os.Remove(streamPath)
	}
	defer cleanupStream()

	var aad [HeaderSize + 1]byte
	copy(aad[0:HeaderSize], header[:])
	maxCT := uint32(kdf.ChunkSize) + uint32(gcm.Overhead())
	maxStreamBytes := maxSnapshot + MaxManagedTotalBytes + (16 << 20)
	var totalPlain int64

	var recHdr [5]byte
	var seq uint64
	sawFinal := false

	for {
		_, err := io.ReadFull(br, recHdr[:])
		if errors.Is(err, io.EOF) {
			if !sawFinal {
				return Manifest{}, ErrTruncated
			}
			break
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return Manifest{}, ErrTruncated
			}
			return Manifest{}, err
		}

		finalFlag := recHdr[0]
		if finalFlag != 0x00 && finalFlag != 0x01 {
			return Manifest{}, ErrAuthFailed
		}
		ctLen := binary.BigEndian.Uint32(recHdr[1:5])
		if ctLen < uint32(gcm.Overhead()) || ctLen > maxCT {
			return Manifest{}, ErrAuthFailed
		}
		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(br, ct); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return Manifest{}, ErrTruncated
			}
			return Manifest{}, err
		}

		nonce := chunkNonce(nonceBase, seq)
		aad[HeaderSize] = finalFlag
		pt, err := gcm.Open(nil, nonce[:], ct, aad[:])
		if err != nil {
			return Manifest{}, ErrAuthFailed
		}

		totalPlain += int64(len(pt))
		if totalPlain > maxStreamBytes {
			return Manifest{}, ErrDecompressedTooLarge
		}
		if _, err := streamFile.Write(pt); err != nil {
			return Manifest{}, err
		}

		if finalFlag == 0x01 {
			sawFinal = true
			// Reject any trailing bytes after the authenticated final chunk.
			var extra [1]byte
			n, terr := br.Read(extra[:])
			if n > 0 {
				return Manifest{}, ErrTrailingData
			}
			if terr != nil && !errors.Is(terr, io.EOF) {
				return Manifest{}, terr
			}
			break
		}
		seq++
	}

	if !sawFinal {
		return Manifest{}, ErrTruncated
	}

	// All chunks authenticated! Now parse manifest and decompress gzip with strict size cap.
	if _, err := streamFile.Seek(0, io.SeekStart); err != nil {
		return Manifest{}, err
	}
	var mlenBuf [4]byte
	if _, err := io.ReadFull(streamFile, mlenBuf[:]); err != nil {
		return Manifest{}, ErrCorrupt
	}
	mLen := binary.BigEndian.Uint32(mlenBuf[:])
	if mLen == 0 || mLen > MaxManifestBytes {
		return Manifest{}, ErrCorrupt
	}
	mRaw := make([]byte, mLen)
	if _, err := io.ReadFull(streamFile, mRaw); err != nil {
		return Manifest{}, ErrCorrupt
	}
	var manifest Manifest
	if err := json.Unmarshal(mRaw, &manifest); err != nil {
		return Manifest{}, ErrCorrupt
	}
	if manifest.DBSize <= 0 {
		return Manifest{}, ErrCorrupt
	}
	if manifest.DBSize > maxSnapshot {
		return Manifest{}, ErrDecompressedTooLarge
	}

	if err := validateManagedInventory(manifest); err != nil {
		return Manifest{}, err
	}

	// Pre-decompression free-space guard using declared DB + managed file bytes (+ 64 MiB headroom)
	// before streaming decompressed payload onto the config/backup volume.
	var managedBytes int64
	for _, mf := range manifest.ManagedFiles {
		managedBytes += mf.Size
	}
	if outDir := filepath.Dir(outPath); outDir != "" {
		if freeGB, derr := freeSpaceGB(outDir); derr == nil && freeGB >= 0 {
			needBytes := float64(manifest.DBSize + managedBytes + (64 << 20))
			freeBytes := freeGB * (1024 * 1024 * 1024)
			if freeBytes < needBytes {
				return Manifest{}, fmt.Errorf("insufficient free disk space to unpack backup archive (need %.1f MB, free %.1f MB)", needBytes/(1024*1024), freeBytes/(1024*1024))
			}
		}
	}

	// A byte-oriented reader keeps the gzip reader from reading past the database member, so the
	// managed-files member that may follow starts exactly where the database member ends.
	payload := bufio.NewReaderSize(streamFile, 64*1024)
	gz, err := gzip.NewReader(payload)
	if err != nil {
		return Manifest{}, ErrCorrupt
	}
	gz.Multistream(false)
	defer gz.Close()

	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Manifest{}, err
	}
	removeOutOnErr := true
	defer func() {
		if removeOutOnErr {
			_ = os.Remove(outPath)
		}
	}()

	limit := manifest.DBSize
	if limit > maxSnapshot {
		limit = maxSnapshot
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(outFile, h), io.LimitReader(gz, limit+1))
	closeOutErr := outFile.Close()
	if err != nil {
		return Manifest{}, ErrCorrupt
	}
	if closeOutErr != nil {
		return Manifest{}, closeOutErr
	}
	if written > limit {
		return Manifest{}, ErrDecompressedTooLarge
	}
	if written != manifest.DBSize {
		return Manifest{}, ErrCorrupt
	}
	if err := gz.Close(); err != nil {
		return Manifest{}, ErrCorrupt
	}

	actualHash := hex.EncodeToString(h.Sum(nil))
	if strings.TrimSpace(manifest.DBSHA256) == "" || !strings.EqualFold(actualHash, manifest.DBSHA256) {
		return Manifest{}, ErrCorrupt
	}

	if len(manifest.ManagedFiles) > 0 {
		if err := readManagedFiles(payload, manifest.ManagedFiles, filesDir); err != nil {
			return Manifest{}, err
		}
	}

	removeOutOnErr = false
	return manifest, nil
}
