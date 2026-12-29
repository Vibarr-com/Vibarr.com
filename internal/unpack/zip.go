package unpack

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
)

// maxZipTableBytes caps what is read to load a ZIP's file table, which is held
// in memory. It leaves room for 100000 entries with long names.
const maxZipTableBytes = 32 << 20

// zip64EndLen is the length of the closing record that declares a 64-bit entry
// count. The zip package reads it in one piece.
const zip64EndLen = 56

var (
	errZipTableTooLarge  = errors.New("file table is too large")
	errZipTooManyEntries = errors.New("too many entries declared")
)

// zipFile stops reads once the file table passes maxZipTableBytes. The sizes a
// ZIP declares for its table can be false, so the bytes read are counted.
type zipFile struct {
	*os.File
	loaded bool // the table is in memory and reads are no longer counted
	read   int64
}

func (f *zipFile) ReadAt(p []byte, off int64) (int, error) {
	if f.loaded {
		return f.File.ReadAt(p, off)
	}
	if f.read > maxZipTableBytes {
		return 0, errZipTableTooLarge
	}
	n, err := f.File.ReadAt(p, off)
	f.read += int64(n)
	// The zip package reserves memory for the declared number of entries before
	// it reads the first one.
	if n == zip64EndLen && string(p[:4]) == "PK\x06\x06" && binary.LittleEndian.Uint64(p[32:]) > defaultMaxEntries {
		return 0, errZipTooManyEntries
	}
	return n, err
}

func openZip(archivePath string) (*zip.Reader, io.Closer, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, nil, err
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	f := &zipFile{File: file}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	f.loaded = true
	return zr, file, nil
}

func locateZip(archivePath string) (*archive, error) {
	st, err := os.Stat(archivePath)
	if err != nil {
		return nil, err
	}
	a := &archive{format: "zip", name: filepath.Base(archivePath), volumes: []string{archivePath}, packed: st.Size()}
	a.open = func(password string) (source, error) {
		zr, file, err := openZip(archivePath)
		if errors.Is(err, errZipTableTooLarge) {
			return nil, &Error{Kind: KindTooLarge, Archive: a.name,
				Detail: fmt.Sprintf("its file table is larger than %s", formatBytes(maxZipTableBytes)), Err: err}
		}
		if errors.Is(err, errZipTooManyEntries) {
			return nil, &Error{Kind: KindTooLarge, Archive: a.name,
				Detail: fmt.Sprintf("it declares more than %d entries", defaultMaxEntries), Err: err}
		}
		if err != nil {
			return nil, &Error{Kind: KindCorrupt, Archive: a.name, Detail: "its file table cannot be read", Err: err}
		}
		return &zipSource{name: a.name, zr: zr, file: file, password: password}, nil
	}
	return a, nil
}

type zipSource struct {
	name     string
	zr       *zip.Reader
	file     io.Closer
	password string
	index    int
	cur      *zip.File
	rc       io.ReadCloser
}

func (s *zipSource) Close() error {
	if s.rc != nil {
		s.rc.Close()
	}
	return s.file.Close()
}

func (s *zipSource) next() (*entry, error) {
	if s.rc != nil {
		s.rc.Close()
		s.rc = nil
	}
	if s.index >= len(s.zr.File) {
		return nil, io.EOF
	}
	f := s.zr.File[s.index]
	s.index++
	s.cur = f
	if f.Flags&0x1 != 0 {
		// The standard library cannot decrypt ZIP entries, so an encrypted
		// ZIP is reported as needing a password, or as unsupported when one
		// was supplied, so the caller can hand it to another tool.
		if s.password == "" {
			return nil, &Error{Kind: KindPasswordRequired, Archive: s.name, Entry: f.Name}
		}
		return nil, &Error{Kind: KindUnsupported, Archive: s.name, Entry: f.Name, ToolMayHelp: true, Detail: "encrypted ZIP archives are not supported"}
	}
	mode := f.Mode()
	if f.UncompressedSize64 > uint64(math.MaxInt64) {
		return nil, &Error{Kind: KindTooLarge, Archive: s.name, Entry: f.Name, Detail: "an entry declares an impossibly large uncompressed size"}
	}
	e := &entry{name: f.Name, size: int64(f.UncompressedSize64), dir: mode.IsDir(), modTime: f.Modified}
	switch {
	case mode&fs.ModeSymlink != 0:
		e.special = "symlink"
	case mode&(fs.ModeDevice|fs.ModeCharDevice) != 0:
		e.special = "device file"
	case mode&fs.ModeNamedPipe != 0:
		e.special = "named pipe"
	case mode&fs.ModeSocket != 0:
		e.special = "socket"
	}
	return e, nil
}

func (s *zipSource) Read(p []byte) (int, error) {
	if s.cur == nil {
		return 0, io.EOF
	}
	if s.rc == nil {
		rc, err := s.cur.Open()
		if err != nil {
			return 0, s.mapErr(err)
		}
		s.rc = rc
	}
	n, err := s.rc.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, s.mapErr(err)
	}
	return n, err
}

func (s *zipSource) mapErr(err error) error {
	out := &Error{Archive: s.name, Entry: s.cur.Name, Err: err}
	if errors.Is(err, zip.ErrAlgorithm) {
		out.Kind = KindUnsupported
		out.ToolMayHelp = true
		out.Detail = "it uses a compression method the built-in unpacker does not have"
		return out
	}
	out.Kind = KindCorrupt
	out.Detail = fmt.Sprintf("%q cannot be unpacked intact", displayName(s.cur.Name))
	return out
}
