package unpack

import (
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/bodgit/sevenzip"
	"github.com/ulikunitz/xz/lzma"
)

// craftSevenZip wraps packed data and a header in a valid 7z start header.
func craftSevenZip(body, header []byte) []byte {
	start := make([]byte, 20)
	binary.LittleEndian.PutUint64(start[0:], uint64(len(body)))
	binary.LittleEndian.PutUint64(start[8:], uint64(len(header)))
	binary.LittleEndian.PutUint32(start[16:], crc32.ChecksumIEEE(header))
	out := []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4}
	out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(start))
	out = append(out, start...)
	out = append(out, body...)
	return append(out, header...)
}

func openCraftedSevenZip(t *testing.T, data []byte) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.7z")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := locateSevenZip(path)
	if err != nil {
		t.Fatal(err)
	}
	src, err := a.open("")
	if err == nil {
		src.Close()
	}
	return err
}

func TestSevenZipDecoderPanicBecomesError(t *testing.T) {
	method := []byte{0x7E, 0x57, 0x01}
	sevenzip.RegisterDecompressor(method, func([]byte, uint64, []io.ReadCloser) (io.ReadCloser, error) {
		panic("damaged stream")
	})
	// Encoded header whose only coder is the panicking method above.
	header := []byte{
		0x17,
		0x06, 0x00, 0x01, 0x09, 0x01, 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x01, 0x03, method[0], method[1], method[2],
		0x0C, 0x01, 0x00, 0x00,
	}
	path := filepath.Join(t.TempDir(), "panic.7z")
	if err := os.WriteFile(path, craftSevenZip([]byte{0}, header), 0o600); err != nil {
		t.Fatal(err)
	}
	mf, err := openMultiFile([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	if _, err := newSevenZipReader(mf, ""); !errors.Is(err, errSevenZipUnusable) {
		t.Fatalf("want errSevenZipUnusable from sevenZipGuard, got %v", err)
	}
}

func TestSevenZipPPMdNeverAllocatesDeclaredMemory(t *testing.T) {
	// Each PPMd coder declares 256 MiB of working memory.
	ppmd := []byte{0x23, 0x03, 0x04, 0x01, 0x05, 0x06, 0x00, 0x00, 0x00, 0x10}
	body := make([]byte, aes.BlockSize)
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	packInfo := []byte{0x06, 0x00, 0x01, 0x09, byte(len(body)), 0x00}
	oneFile := []byte{0x05, 0x01, 0x11, 0x05, 0x00, 'a', 0x00, 0x00, 0x00, 0x00, 0x00}

	cases := map[string][]byte{
		"plain header, one coder": join(
			[]byte{0x01, 0x04}, packInfo,
			[]byte{0x07, 0x0B, 0x01, 0x00, 0x01}, ppmd,
			[]byte{0x0C, 0x08, 0x00, 0x00}, oneFile),
		"plain header, two chained coders": join(
			[]byte{0x01, 0x04}, packInfo,
			[]byte{0x07, 0x0B, 0x01, 0x00, 0x02}, ppmd, ppmd,
			[]byte{0x01, 0x00, 0x0C, 0x08, 0x08, 0x00, 0x00}, oneFile),
		"encoded header": join(
			[]byte{0x17}, packInfo,
			[]byte{0x07, 0x0B, 0x01, 0x00, 0x01}, ppmd,
			[]byte{0x0C, 0x08, 0x00, 0x00}),
		"encrypted header without a password": join(
			[]byte{0x17}, packInfo,
			[]byte{0x07, 0x0B, 0x01, 0x00, 0x02},
			[]byte{0x24, 0x06, 0xF1, 0x07, 0x01, 0x03, 0x40, 0x00, 0x00}, ppmd,
			[]byte{0x01, 0x00, 0x0C, byte(len(body)), 0x08, 0x00, 0x00}),
	}
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.7z")
			if err := os.WriteFile(path, craftSevenZip(body, header), 0o600); err != nil {
				t.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := extract(t, path, Options{})
			runtime.ReadMemStats(&after)
			if grown := after.TotalAlloc - before.TotalAlloc; grown >= 64<<20 {
				t.Errorf("unpacking allocated %d MiB", grown>>20)
			}
			if ue := wantKind(t, err, KindUnsupported); !ue.ToolMayHelp {
				t.Errorf("want the external tool to be tried, got %v", err)
			}
		})
	}
}

func TestSevenZipFileLimitHoldsAfterStreamsSection(t *testing.T) {
	// Plain header: a streams section, then 100001 empty files.
	header := []byte{0x01, 0x04, 0x06, 0x00, 0x01, 0x00, 0x00, 0x05, 0xC1, 0xA1, 0x86, 0x0E, 0xB0, 0xD5}
	header = append(header, bytes.Repeat([]byte{0xFF}, 12501)...)
	header = append(header, 0x00, 0x00)
	err := openCraftedSevenZip(t, craftSevenZip(nil, header))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want the file-limit error, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesAfterStreamsSectionBeforeAlloc(t *testing.T) {
	// Plain header: non-empty kMainStreamsInfo (0x04), then kFilesInfo (0x05)
	// declaring 0xFFFFFFFF (4.29 billion) files — would OOM-crash bodgit/sevenzip
	// if not rejected by pre-parse inspection.
	header := []byte{
		0x01,
		0x04, 0x06, 0x00, 0x01, 0x00, 0x00,
		0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00,
	}
	err := openCraftedSevenZip(t, craftSevenZip(nil, header))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want corrupt safety-limit error, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesInsideCopyEncodedHeader(t *testing.T) {
	// Copy-coded kEncodedHeader (0x17) pointing at an inner kHeader declaring 4.29B files.
	inner := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00}
	encHdr := []byte{
		0x17,
		0x06, 0x00, 0x01, 0x09, byte(len(inner)), 0x00, // kPackInfo: pos=0, 1 stream, size=len(inner)
		0x07, 0x0B, 0x01, 0x00, 0x01, 0x01, 0x00, // kUnpackInfo: 1 folder, 1 Copy coder (0x00)
		0x0C, byte(len(inner)), 0x00, // kCodersUnpackSize
		0x00,
	}
	err := openCraftedSevenZip(t, craftSevenZip(inner, encHdr))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want corrupt safety-limit error for encoded header, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesAfterZeroSubstreamFolder(t *testing.T) {
	// 2 Copy folders with kNumUnpackStream = [0, 3], kSize = [0, 0] (sum(max(n-1, 0)) = 2),
	// followed by kFilesInfo declaring 0xFFFFFFFF (4.29B) files.
	header := []byte{
		0x01,                                     // kHeader
		0x04,                                     // kMainStreamsInfo
		0x06, 0x00, 0x02, 0x09, 0x00, 0x00, 0x00, // kPackInfo: pos=0, 2 streams, sizes=[0, 0]
		0x07, 0x0B, 0x02, 0x00, // kUnpackInfo: 2 folders, inline
		0x01, 0x01, 0x00, // folder 0: 1 Copy coder
		0x01, 0x01, 0x00, // folder 1: 1 Copy coder
		0x0C, 0x00, 0x00, 0x00, // kCodersUnpackSize=[0, 0], kEnd
		0x08, 0x0D, 0x00, 0x03, // kSubStreamsInfo: kNumUnpackStream=[0, 3]
		0x09, 0x00, 0x00, 0x00, // kSize: 2 sizes [0, 0], kEnd
		0x00,                               // end kMainStreamsInfo
		0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, // kFilesInfo: 4.29B files
		0x00, 0x00,
	}
	err := openCraftedSevenZip(t, craftSevenZip(nil, header))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want corrupt safety-limit error, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesInsideLZMAEncodedHeader(t *testing.T) {
	// Compress a kHeader declaring 0xFFFFFFFF (4.29B) files with standard LZMA,
	// then wrap it in a 7z kEncodedHeader (0x17) using coder 03 01 01.
	inner := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00}
	var lzmaBuf bytes.Buffer
	w, err := lzma.NewWriter(&lzmaBuf)
	if err != nil {
		t.Fatalf("lzma.NewWriter: %v", err)
	}
	if _, err := w.Write(inner); err != nil {
		t.Fatalf("lzma write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("lzma close: %v", err)
	}
	raw := lzmaBuf.Bytes()
	if len(raw) < 14 {
		t.Fatalf("unexpected short lzma stream: %d bytes", len(raw))
	}
	props := raw[:5]
	packed := raw[13:] // strip 5-byte props + 8-byte uncompressed size header

	encHdr := []byte{
		0x17, // kEncodedHeader
		0x06, 0x00, 0x01, 0x09, byte(len(packed)), 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x01, 0x23, 0x03, 0x01, 0x01, 0x05, // 1 coder, idSize=3 + hasProps (0x20), LZMA (03 01 01), 5-byte props
	}
	encHdr = append(encHdr, props...)
	encHdr = append(encHdr, 0x0C, byte(len(inner)), 0x00, 0x00)

	err = openCraftedSevenZip(t, craftSevenZip(packed, encHdr))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want corrupt safety-limit error for LZMA encoded header, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesInsideDeflateEncodedHeader(t *testing.T) {
	inner := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00}
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(inner); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	packed := buf.Bytes()
	encHdr := []byte{
		0x17,
		0x06, 0x00, 0x01, 0x09, byte(len(packed)), 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x01, 0x03, 0x04, 0x01, 0x08, // 1 Deflate coder (04 01 08)
		0x0C, byte(len(inner)), 0x00, 0x00,
	}
	err = openCraftedSevenZip(t, craftSevenZip(packed, encHdr))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want corrupt safety-limit error for Deflate encoded header, got %v", err)
	}
}

func TestSevenZipRejectsMultiCoderEncodedHeader(t *testing.T) {
	// 2-coder (BCJ + Copy) encoded header must fail closed with KindUnsupported (ToolMayHelp).
	inner := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00}
	encHdr := []byte{
		0x17,
		0x06, 0x00, 0x01, 0x09, byte(len(inner)), 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x02,                         // 2 coders
		0x04, 0x03, 0x03, 0x01, 0x03, // BCJ x86
		0x01, 0x00, // Copy
		0x00, 0x01, // bind pair
		0x0C, byte(len(inner)), byte(len(inner)), 0x00, 0x00,
	}
	err := openCraftedSevenZip(t, craftSevenZip(inner, encHdr))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindUnsupported || !ue.ToolMayHelp {
		t.Fatalf("want unsupported (ToolMayHelp) error for multi-coder encoded header, got %v", err)
	}
}

func TestSevenZipRejectsBillionFilesInsideAESEncodedHeader(t *testing.T) {
	// Pad a kHeader declaring 0xFFFFFFFF (4.29B) files to 16-byte AES block size and
	// encrypt it with 7z AES-256-CBC (numCyclesPower=0, no salt, zero IV).
	inner := []byte{0x01, 0x05, 0xF0, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00}
	padded := make([]byte, aes.BlockSize)
	copy(padded, inner)

	password := "secret"
	u16 := utf16.Encode([]rune(password))
	pwBytes := make([]byte, len(u16)*2)
	for i, u := range u16 {
		binary.LittleEndian.PutUint16(pwBytes[i*2:], u)
	}
	h := sha256.New()
	h.Write(pwBytes)
	var cnt [8]byte
	h.Write(cnt[:])
	key := h.Sum(nil)

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	packed := make([]byte, len(padded))
	var iv [aes.BlockSize]byte
	cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(packed, padded)

	encHdr := []byte{
		0x17, // kEncodedHeader
		0x06, 0x00, 0x01, 0x09, byte(len(packed)), 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x01, 0x24, 0x06, 0xF1, 0x07, 0x01, 0x01, 0x00, // 1 AES coder, 1-byte props (numCyclesPower=0)
		0x0C, byte(len(inner)), 0x00, 0x00,
	}
	path := filepath.Join(t.TempDir(), "aes-bomb.7z")
	if err := os.WriteFile(path, craftSevenZip(packed, encHdr), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := locateSevenZip(path)
	if err != nil {
		t.Fatal(err)
	}
	// With the right password, pre-parse decrypts and rejects the 4.29B file count before allocation.
	if src, err := a.open(password); err == nil {
		src.Close()
		t.Fatal("expected AES-encrypted billion-file header to be rejected")
	} else {
		var ue *Error
		if !errors.As(err, &ue) || ue.Kind != KindCorrupt || !strings.Contains(ue.Detail, "safety limit") {
			t.Fatalf("want corrupt safety-limit error, got %v", err)
		}
	}
	// Without a password, it must still fail safely without opening.
	if src, err := a.open(""); err == nil {
		src.Close()
		t.Fatal("expected error without password")
	}
}

func TestSevenZipRejectsReorderedAESCoderChain(t *testing.T) {
	// Reordered [Copy -> AES] bind pair (bindIn=AES(1), bindOut=Copy(0)) must fail closed
	// with KindUnsupported (ToolMayHelp) instead of falling through to bodgit/sevenzip.
	packed := make([]byte, aes.BlockSize)
	encHdr := []byte{
		0x17, // kEncodedHeader
		0x06, 0x00, 0x01, 0x09, byte(len(packed)), 0x00,
		0x07, 0x0B, 0x01, 0x00,
		0x02,       // 2 coders
		0x01, 0x00, // coder 0: Copy
		0x24, 0x06, 0xF1, 0x07, 0x01, 0x01, 0x00, // coder 1: AES
		0x01, 0x00, // bind pair: InIndex=1 (AES), OutIndex=0 (Copy) — reversed!
		0x0C, byte(len(packed)), byte(len(packed)), 0x00, 0x00,
	}
	path := filepath.Join(t.TempDir(), "reordered-aes.7z")
	if err := os.WriteFile(path, craftSevenZip(packed, encHdr), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := locateSevenZip(path)
	if err != nil {
		t.Fatal(err)
	}
	if src, err := a.open("secret"); err == nil {
		src.Close()
		t.Fatal("expected reordered AES coder chain to be rejected")
	} else {
		var ue *Error
		if !errors.As(err, &ue) || ue.Kind != KindUnsupported || !ue.ToolMayHelp {
			t.Fatalf("want KindUnsupported (ToolMayHelp), got %v", err)
		}
	}
}

func TestSevenZipRejectsOverflowUncompressedSize(t *testing.T) {
	src := &sevenZipSource{
		name: "overflow.7z",
		files: []*sevenzip.File{
			{
				FileHeader: sevenzip.FileHeader{
					Name:             "huge.mkv",
					UncompressedSize: uint64(math.MaxInt64) + 1,
				},
			},
			{
				FileHeader: sevenzip.FileHeader{
					Name:             "maxint64.mkv",
					UncompressedSize: uint64(math.MaxInt64),
				},
			},
		},
	}

	_, err := src.next()
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != KindTooLarge || ue.Entry != "huge.mkv" {
		t.Fatalf("want KindTooLarge error for uint64 > MaxInt64, got %v", err)
	}

	e, err := src.next()
	if err != nil {
		t.Fatalf("expected MaxInt64 entry to succeed in next(), got %v", err)
	}
	if e.size != math.MaxInt64 {
		t.Fatalf("got size %d, want %d", e.size, int64(math.MaxInt64))
	}
}
