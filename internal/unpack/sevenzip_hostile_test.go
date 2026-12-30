package unpack

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ulikunitz/xz/lzma"
)

// num7z encodes v as a 7z number, always in its longest form.
func num7z(v uint64) []byte {
	return binary.LittleEndian.AppendUint64([]byte{0xFF}, v)
}

func join7z(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func coder7z(id, props []byte) []byte {
	return join7z([]byte{byte(0x20 | len(id))}, id, num7z(uint64(len(props))), props)
}

// streams7z describes one folder of chained coders, each reading the output of the one before it.
func streams7z(packed, unpacked uint64, coders ...[]byte) []byte {
	out := join7z([]byte{0x06, 0x00, 0x01, 0x09}, num7z(packed), []byte{0x00, 0x07, 0x0B, 0x01, 0x00, byte(len(coders))})
	out = append(out, bytes.Join(coders, nil)...)
	for i := 1; i < len(coders); i++ {
		out = append(out, byte(i), byte(i-1))
	}
	out = append(out, 0x0C)
	for range coders {
		out = append(out, num7z(unpacked)...)
	}
	return append(out, 0x00, 0x00)
}

// oneFile7z is a file list with the single entry "a", then the end of the header.
var oneFile7z = []byte{0x05, 0x01, 0x11, 0x05, 0x00, 'a', 0x00, 0x00, 0x00, 0x00, 0x00}

// manyFiles7z is a header that declares two million files, some 300 MB once it is parsed.
var manyFiles7z = []byte{0x01, 0x05, 0xDE, 0x80, 0x84, 0x00, 0x00}

var (
	methodLZMA  = []byte{0x03, 0x01, 0x01}
	methodLZMA2 = []byte{0x21}
	methodPPMd  = []byte{0x03, 0x04, 0x01}
	methodZstd  = []byte{0x04, 0xF7, 0x11, 0x01}
	methodAES   = []byte{0x06, 0xF1, 0x07, 0x01}
)

func lzmaProps(dict uint32) []byte {
	return binary.LittleEndian.AppendUint32([]byte{0x5D}, dict)
}

func writeSevenZip(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func allocatedBy(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// extractBounded unpacks the archive and fails when that allocates more than limit bytes.
func extractBounded(t *testing.T, path string, limit uint64, opts Options) error {
	t.Helper()
	var err error
	if n := allocatedBy(func() { _, err = extract(t, path, opts) }); n > limit {
		t.Errorf("unpacking allocated %d MiB, more than %d MiB", n>>20, limit>>20)
	}
	return err
}

func TestSevenZipRejectsPaddingBeforeSignature(t *testing.T) {
	plain, err := os.ReadFile(filepath.Join("testdata", "sevenzip", "plain.7z"))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"ordinary archive":  plain,
		"two million files": craftSevenZip(nil, manyFiles7z),
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSevenZip(t, "x.7z.001", append(make([]byte, 64), data...))
			ue := wantKind(t, extractBounded(t, path, 32<<20, Options{}), KindCorrupt)
			if !strings.Contains(ue.Detail, "signature") {
				t.Errorf("want the missing signature to be named, got %v", ue)
			}
		})
	}
}

func TestSevenZipRejectsManyFilesUnderEmptyPassword(t *testing.T) {
	plain := make([]byte, aes.BlockSize)
	copy(plain, manyFiles7z)
	// One key round with no salt and an empty password hashes only the round counter.
	key := sha256.Sum256(make([]byte, 8))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, aes.BlockSize)
	packed := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(packed, plain)

	props := append([]byte{0x40, 0x0F}, iv...)
	header := join7z([]byte{0x17}, streams7z(uint64(len(packed)), uint64(len(plain)), coder7z(methodAES, props)))
	path := writeSevenZip(t, "a.7z", craftSevenZip(packed, header))
	ue := wantKind(t, extractBounded(t, path, 32<<20, Options{}), KindCorrupt)
	if !strings.Contains(ue.Detail, "safety limit") {
		t.Fatalf("want the file-limit error, got %v", ue)
	}
}

func TestSevenZipUnreadableStreamsSectionIsRefused(t *testing.T) {
	// The coder claims 512 MiB of properties inside a header of a few bytes.
	huge := join7z([]byte{0x21, 0x00}, num7z(512<<20), []byte{0x00})
	section := join7z([]byte{0x06, 0x00, 0x01, 0x09, 0x01, 0x00, 0x07, 0x0B, 0x01, 0x00, 0x01}, huge)
	for name, tc := range map[string]struct {
		header []byte
		kind   Kind
	}{
		"plain header":   {join7z([]byte{0x01, 0x04}, section), KindCorrupt},
		"encoded header": {join7z([]byte{0x17}, section), KindUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSevenZip(t, "a.7z", craftSevenZip([]byte{0}, tc.header))
			wantKind(t, extractBounded(t, path, 32<<20, Options{}), tc.kind)
		})
	}
}

func TestSevenZipLimitsStreamsPerFolder(t *testing.T) {
	const streams = 100000
	fanIn := join7z([]byte{0x01, 0x04, 0x06, 0x00}, num7z(streams), []byte{0x09}, make([]byte, streams),
		[]byte{0x00, 0x07, 0x0B, 0x01, 0x00, 0x01, 0x11, 0x00}, num7z(streams), []byte{0x01})
	for i := uint64(0); i < streams; i++ {
		fanIn = append(fanIn, num7z(i)...)
	}
	fanIn = join7z(fanIn, []byte{0x0C, 0x08, 0x00, 0x00}, oneFile7z)

	chain := make([][]byte, 40)
	for i := range chain {
		chain[i] = []byte{0x01, 0x00}
	}
	for name, header := range map[string][]byte{
		"one coder with 100000 inputs": fanIn,
		"40 chained coders":            join7z([]byte{0x01, 0x04}, streams7z(8, 8, chain...), oneFile7z),
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSevenZip(t, "a.7z", craftSevenZip(make([]byte, 8), header))
			ue := wantKind(t, extractBounded(t, path, 32<<20, Options{}), KindCorrupt)
			if !strings.Contains(ue.Detail, "safety limit") {
				t.Fatalf("want the folder limit, got %v", ue)
			}
		})
	}
}

func TestSevenZipRefusesLargeDeclaredMemory(t *testing.T) {
	body := make([]byte, 64)
	cases := map[string]struct {
		coders  [][]byte
		refused bool
	}{
		"LZMA2 with 3 GiB":             {[][]byte{coder7z(methodLZMA2, []byte{39})}, true},
		"LZMA2 with 4 GiB":             {[][]byte{coder7z(methodLZMA2, []byte{40})}, true},
		"LZMA2 with 384 MiB":           {[][]byte{coder7z(methodLZMA2, []byte{33})}, true},
		"LZMA2 with 256 MiB":           {[][]byte{coder7z(methodLZMA2, []byte{32})}, false},
		"LZMA with 1 GiB":              {[][]byte{coder7z(methodLZMA, lzmaProps(1<<30))}, true},
		"LZMA with 64 MiB":             {[][]byte{coder7z(methodLZMA, lzmaProps(64<<20))}, false},
		"LZMA with cut-off properties": {[][]byte{coder7z(methodLZMA, lzmaProps(1 << 20)[:4])}, true},
		"two LZMA with 200 MiB each":   {[][]byte{coder7z(methodLZMA, lzmaProps(200<<20)), coder7z(methodLZMA, lzmaProps(200<<20))}, true},
		"Zstandard":                    {[][]byte{coder7z(methodZstd, []byte{1, 5, 1, 0, 0})}, true},
	}
	for name, tc := range cases {
		streams := streams7z(uint64(len(body)), 8, tc.coders...)
		t.Run(name, func(t *testing.T) {
			err := openCraftedSevenZip(t, craftSevenZip(body, join7z([]byte{0x01, 0x04}, streams, oneFile7z)))
			if !tc.refused {
				if err != nil {
					t.Fatalf("an ordinary dictionary must be accepted, got %v", err)
				}
				return
			}
			if ue := wantKind(t, err, KindUnsupported); !ue.ToolMayHelp {
				t.Fatalf("want the external tool to be tried, got %v", ue)
			}
		})
	}
}

// zeroChunksLZMA2 returns an LZMA2 stream that unpacks to n MiB of zeros.
func zeroChunksLZMA2(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := lzma.Writer2Config{DictCap: 1 << 20}.NewWriter2(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	size := int(binary.BigEndian.Uint16(raw[3:5])) + 1
	if unpacked := int(raw[0]&0x1F)<<16 + int(binary.BigEndian.Uint16(raw[1:3])) + 1; unpacked != 1<<20 {
		t.Fatalf("the first chunk holds %d bytes", unpacked)
	}
	chunk := raw[:6+size]
	out := append([]byte{}, chunk...)
	again := append([]byte{}, chunk...)
	again[0] = again[0]&0x1F | 0xC0 // new state, same dictionary
	for i := 1; i < n; i++ {
		out = append(out, again...)
	}
	return append(out, 0x00)
}

func TestSevenZipDictionaryCannotFillMemory(t *testing.T) {
	const mib = 512
	packed := zeroChunksLZMA2(t, mib)
	body := append(append([]byte{}, packed...), make([]byte, 1<<20)...)
	header := join7z([]byte{0x01, 0x04}, streams7z(uint64(len(packed)), mib<<20, coder7z(methodLZMA2, []byte{39})), oneFile7z)
	path := writeSevenZip(t, "a.7z", craftSevenZip(body, header))
	wantKind(t, extractBounded(t, path, 64<<20, Options{}), KindUnsupported)
}

func TestSevenZipLeftToTheExternalTool(t *testing.T) {
	body := make([]byte, 64)
	for name, header := range map[string][]byte{
		"large dictionary":                  join7z([]byte{0x01, 0x04}, streams7z(64, 8, coder7z(methodLZMA2, []byte{40})), oneFile7z),
		"large dictionary in packed header": join7z([]byte{0x17}, streams7z(64, 8, coder7z(methodLZMA2, []byte{40}))),
		"PPMd packed header":                join7z([]byte{0x17}, streams7z(64, 8, coder7z(methodPPMd, []byte{6, 0, 0, 0, 16}))),
	} {
		t.Run(name, func(t *testing.T) {
			_, config, _ := isolateTools(t)
			stubTool(t, config, "7zz", `for a; do case "$a" in -o*) echo video > "${a#-o}/movie.mkv";; esac; done`)
			path := writeSevenZip(t, "a.7z", craftSevenZip(body, header))
			dest := filepath.Join(t.TempDir(), "out")
			if _, err := ExtractWithFallback(context.Background(), path, Options{Dest: dest}); err != nil {
				t.Fatalf("the installed tool must be tried: %v", err)
			}
			if got := tree(t, dest); len(got) != 1 || got[0] != "movie.mkv" {
				t.Fatalf("unexpected output %v", got)
			}
		})
	}
}

// Damaged headers of every shape are opened and read; none may take much memory or crash.
func TestSevenZipDamagedHeadersStayWithinMemory(t *testing.T) {
	const ceiling = 128 << 20
	packed := zeroChunksLZMA2(t, 1)
	lzma2 := coder7z(methodLZMA2, []byte{16})
	file := join7z([]byte{0x01, 0x04}, streams7z(uint64(len(packed)), 1<<20, lzma2), oneFile7z)
	seeds := [][]byte{
		file,
		join7z([]byte{0x01, 0x04}, streams7z(uint64(len(packed)), 64, coder7z(methodLZMA, lzmaProps(1<<20))), oneFile7z),
		join7z([]byte{0x17}, streams7z(uint64(len(packed)), 1<<20, lzma2)),
	}
	if err := openCraftedSevenZip(t, craftSevenZip(packed, file)); err != nil {
		t.Fatalf("the undamaged archive must open: %v", err)
	}
	path := filepath.Join(t.TempDir(), "a.7z")
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		header := append([]byte{}, seeds[i%len(seeds)]...)
		for n := 1 + rng.Intn(3); n > 0; n-- {
			header[1+rng.Intn(len(header)-1)] = byte(rng.Intn(256))
		}
		if err := os.WriteFile(path, craftSevenZip(packed, header), 0o600); err != nil {
			t.Fatal(err)
		}
		if n := allocatedBy(func() { readSevenZipEntries(path) }); n > ceiling {
			t.Fatalf("header %x allocated %d MiB", header, n>>20)
		}
	}
}

// readSevenZipEntries reads up to 1 MiB of each of the first entries.
func readSevenZipEntries(path string) {
	a, err := locateSevenZip(path)
	if err != nil {
		return
	}
	src, err := a.open("")
	if err != nil {
		return
	}
	defer src.Close()
	for i := 0; i < 4; i++ {
		if _, err := src.next(); errors.Is(err, io.EOF) {
			return
		}
		_, _ = io.CopyN(io.Discard, src, 1<<20)
	}
}
