package unpack

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fixture copies testdata/<name> into a fresh folder and returns it.
func fixture(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join("testdata", name)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	for _, ent := range entries {
		copyFile(t, filepath.Join(src, ent.Name()), filepath.Join(dir, ent.Name()))
	}
	return dir
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatalf("read %s: %v", from, err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", to, err)
	}
}

// sourceSums returns the SHA-256 of each file the fixtures were built from.
func sourceSums(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "sources.sha256"))
	if err != nil {
		t.Fatalf("open checksum list: %v", err)
	}
	defer f.Close()
	sums := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 {
			sums[fields[1]] = fields[0]
		}
	}
	return sums
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// wantSources checks that each named source file was unpacked intact into dir.
func wantSources(t *testing.T, dir string, names ...string) {
	t.Helper()
	sums := sourceSums(t)
	for _, name := range names {
		if got := fileSum(t, filepath.Join(dir, name)); got != sums[name] {
			t.Errorf("%s: unpacked content differs from the source", name)
		}
	}
}

func wantKind(t *testing.T, err error, kind Kind) *Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error of kind %d, got success", kind)
	}
	ue, ok := err.(*Error)
	if !ok {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if ue.Kind != kind {
		t.Fatalf("expected kind %d, got %d: %v", kind, ue.Kind, err)
	}
	return ue
}

// tree lists every file under dir as slash-separated relative paths.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk %s: %v", dir, err)
	}
	sort.Strings(out)
	return out
}

// wantUntouched fails when dest holds anything, including staging leftovers.
func wantUntouched(t *testing.T, dest string) {
	t.Helper()
	entries, err := os.ReadDir(dest)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read %s: %v", dest, err)
	}
	for _, ent := range entries {
		t.Errorf("destination should be empty after a failed unpack, found %q", ent.Name())
	}
}

func flipBytes(t *testing.T, path string, offset int64, count int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	buf := make([]byte, count)
	if _, err := f.ReadAt(buf, offset); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for i := range buf {
		buf[i] ^= 0xff
	}
	if _, err := f.WriteAt(buf, offset); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func extract(t *testing.T, archivePath string, opts Options) (*Result, error) {
	t.Helper()
	if opts.Dest == "" {
		opts.Dest = filepath.Join(t.TempDir(), "out")
	}
	return Extract(context.Background(), archivePath, opts)
}

// rarEntry describes one member of a RAR5 archive built by buildRAR5.
type rarEntry struct {
	name     string
	data     []byte
	dir      bool
	unixMode uint64 // host attributes; 0 means a regular 0644 file
	linkType uint64 // file-system redirection type, 0 for none
	target   string
}

func appendVint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// rarBlock frames a header body: checksum, size, then the body itself.
func rarBlock(body []byte) []byte {
	sized := append(appendVint(nil, uint64(len(body))), body...)
	out := binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(sized))
	return append(out, sized...)
}

// rarFileHeader builds the header for a stored (uncompressed) entry.
func rarFileHeader(e rarEntry, size uint64, sum uint32) []byte {
	var extra []byte
	if e.linkType != 0 {
		rec := appendVint(nil, 5)
		rec = appendVint(rec, e.linkType)
		rec = appendVint(rec, 0)
		rec = appendVint(rec, uint64(len(e.target)))
		rec = append(rec, e.target...)
		extra = append(appendVint(nil, uint64(len(rec))), rec...)
	}
	headerFlags := uint64(0x0002)
	if len(extra) > 0 {
		headerFlags |= 0x0001
	}
	body := appendVint(nil, 2)
	body = appendVint(body, headerFlags)
	if len(extra) > 0 {
		body = appendVint(body, uint64(len(extra)))
	}
	body = appendVint(body, size)
	fileFlags := uint64(0x0004)
	if e.dir {
		fileFlags = 0x0001
	}
	body = appendVint(body, fileFlags)
	body = appendVint(body, size)
	mode := e.unixMode
	if mode == 0 {
		mode = 0o100644
	}
	body = appendVint(body, mode)
	if !e.dir {
		body = binary.LittleEndian.AppendUint32(body, sum)
	}
	body = appendVint(body, 0) // stored
	body = appendVint(body, 1) // created on Unix
	body = appendVint(body, uint64(len(e.name)))
	body = append(body, e.name...)
	body = append(body, extra...)
	return rarBlock(body)
}

var (
	rar5MainHeader = rarBlock([]byte{1, 0, 0})
	rar5EndHeader  = rarBlock([]byte{5, 0, 0})
)

// buildRAR5 writes a single-volume RAR5 archive of stored entries. It exists
// to produce entries no archiver will create, such as names that climb out of
// the destination folder.
func buildRAR5(entries ...rarEntry) []byte {
	out := append([]byte{}, rar5Signature...)
	out = append(out, rar5MainHeader...)
	for _, e := range entries {
		out = append(out, rarFileHeader(e, uint64(len(e.data)), crc32.ChecksumIEEE(e.data))...)
		out = append(out, e.data...)
	}
	return append(out, rar5EndHeader...)
}

func writeRAR5(t *testing.T, entries ...rarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "crafted.rar")
	if err := os.WriteFile(path, buildRAR5(entries...), 0o644); err != nil {
		t.Fatalf("write crafted archive: %v", err)
	}
	return path
}
