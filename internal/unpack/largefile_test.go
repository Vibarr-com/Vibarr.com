package unpack

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// largeDirEnv names a folder with at least 12 GiB free. The test that needs
// it is skipped when the variable is unset, so the default run stays small.
const largeDirEnv = "VIBARR_UNPACK_LARGE_DIR"

// counterStream yields size bytes in which every 8-byte word holds its own
// index, so a 32-bit overflow anywhere in the read path changes the content.
type counterStream struct {
	size, pos int64
}

func (c *counterStream) Read(p []byte) (int, error) {
	if c.pos >= c.size {
		return 0, io.EOF
	}
	n := 0
	var word [8]byte
	for n < len(p) && c.pos < c.size {
		binary.LittleEndian.PutUint64(word[:], uint64(c.pos/8))
		copied := copy(p[n:], word[c.pos%8:])
		if int64(copied) > c.size-c.pos {
			copied = int(c.size - c.pos)
		}
		n += copied
		c.pos += int64(copied)
	}
	return n, nil
}

func TestFileLargerThanFourGigabytes(t *testing.T) {
	root := os.Getenv(largeDirEnv)
	if root == "" {
		t.Skipf("set %s to a folder with 12 GiB free to run this test", largeDirEnv)
	}
	dir, err := os.MkdirTemp(root, "unpack-large-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	const size = 5<<30 + 12345
	sum := crc32.NewIEEE()
	if _, err := io.Copy(sum, &counterStream{size: size}); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dir, "large.rar")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 4<<20)
	w.Write(rar5Signature)
	w.Write(rar5MainHeader)
	w.Write(rarFileHeader(rarEntry{name: "large.bin"}, size, sum.Sum32()))
	if _, err := io.Copy(w, &counterStream{size: size}); err != nil {
		t.Fatal(err)
	}
	w.Write(rar5EndHeader)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "out")
	var last Progress
	res, err := extract(t, archivePath, Options{Dest: dest, Progress: func(p Progress) { last = p }})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if res.Bytes != size || last.BytesDone != size {
		t.Fatalf("expected %d bytes, result says %d and progress %d", int64(size), res.Bytes, last.BytesDone)
	}
	out, err := os.Open(filepath.Join(dest, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	want := &counterStream{size: size}
	got := bufio.NewReaderSize(out, 4<<20)
	a, b := make([]byte, 1<<20), make([]byte, 1<<20)
	for offset := int64(0); ; {
		n, readErr := io.ReadFull(got, a)
		m, _ := io.ReadFull(want, b)
		if n != m || !bytes.Equal(a[:n], b[:m]) {
			t.Fatalf("content differs near byte %d", offset)
		}
		offset += int64(n)
		if readErr != nil {
			if offset != size {
				t.Fatalf("unpacked file is %d bytes, want %d", offset, int64(size))
			}
			break
		}
	}
}
