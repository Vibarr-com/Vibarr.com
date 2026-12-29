package torrent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const maxOpenFiles = 16

var errUnsafePath = errors.New("refusing a path outside the torrent folder or through a symlink")

// storage maps piece offsets onto the torrent's files inside one confined folder.
type storage struct {
	mu    sync.Mutex
	base  string
	mi    *MetaInfo
	paths []string
	open  map[int]*os.File
	order []int
	// unsynced lists files with pieces written since the last Sync.
	unsynced map[int]bool
}

// torrentDir returns <saveDir>/torrents/<hash>, creating it without following symlinks.
func torrentDir(saveDir string, hash InfoHash) (string, error) {
	if strings.TrimSpace(saveDir) == "" {
		return "", errors.New("no save folder is configured")
	}
	root, err := filepath.Abs(saveDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	dir := root
	for _, part := range []string{"torrents", hash.Hex()} {
		dir = filepath.Join(dir, part)
		if err := ensureRealDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func ensureRealDir(dir string) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errUnsafePath
	}
	return nil
}

func newStorage(base string, mi *MetaInfo) (*storage, error) {
	s := &storage{base: base, mi: mi, open: map[int]*os.File{}}
	for _, f := range mi.Files {
		parts := make([]string, 0, len(f.Path)+1)
		if mi.MultiFile {
			parts = append(parts, DiskName(mi.Name))
		}
		for _, p := range f.Path {
			parts = append(parts, DiskName(p))
		}
		full := filepath.Join(append([]string{base}, parts...)...)
		rel, err := filepath.Rel(base, full)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, errUnsafePath
		}
		s.paths = append(s.paths, full)
	}
	return s, nil
}

// ContentPath is the file (single-file torrent) or folder (multi-file torrent) holding the data.
func (s *storage) ContentPath() string {
	if s.mi.MultiFile {
		return filepath.Join(s.base, DiskName(s.mi.Name))
	}
	return s.paths[0]
}

// ensureParents creates the folders between base and path, refusing any symlink on the way.
func (s *storage) ensureParents(path string) error {
	rel, err := filepath.Rel(s.base, filepath.Dir(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errUnsafePath
	}
	if rel == "." {
		return nil
	}
	dir := s.base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		if err := ensureRealDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func (s *storage) file(i int, create bool) (*os.File, error) {
	if f, ok := s.open[i]; ok {
		return f, nil
	}
	path := s.paths[i]
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, errUnsafePath
		}
	} else if !errors.Is(err, fs.ErrNotExist) || !create {
		return nil, err
	}
	if create {
		if err := s.ensureParents(path); err != nil {
			return nil, err
		}
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, errUnsafePath
	}
	if len(s.order) >= maxOpenFiles {
		old := s.order[0]
		s.order = s.order[1:]
		if of, ok := s.open[old]; ok {
			_ = of.Close()
			delete(s.open, old)
		}
	}
	s.open[i] = f
	s.order = append(s.order, i)
	return f, nil
}

// span calls fn for every file region covered by [off, off+n).
func (s *storage) span(off int64, n int, fn func(file int, fileOff int64, lo, hi int) error) error {
	end := off + int64(n)
	for i, f := range s.mi.Files {
		fStart, fEnd := f.Offset, f.Offset+f.Length
		if f.Length == 0 || fEnd <= off || fStart >= end {
			continue
		}
		lo := max(off, fStart)
		hi := min(end, fEnd)
		if err := fn(i, lo-fStart, int(lo-off), int(hi-off)); err != nil {
			return err
		}
	}
	return nil
}

// WritePiece writes a verified piece to disk.
func (s *storage) WritePiece(idx int, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	off := int64(idx) * s.mi.PieceLength
	return s.span(off, len(data), func(fi int, fileOff int64, lo, hi int) error {
		f, err := s.file(fi, true)
		if err != nil {
			return err
		}
		if s.unsynced == nil {
			s.unsynced = map[int]bool{}
		}
		s.unsynced[fi] = true
		_, err = f.WriteAt(data[lo:hi], fileOff)
		return err
	})
}

// syncFile flushes f; a filesystem that has no flush is not a failure.
var syncFile = func(f *os.File) error {
	err := f.Sync()
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		return nil
	}
	return err
}

// Sync flushes every piece written so far to disk, so a saved resume state never lists a piece
// that a power cut could still lose.
func (s *storage) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	for i := range s.unsynced {
		f, opened := s.open[i], false
		if f == nil {
			var err error
			if f, err = os.OpenFile(s.paths[i], os.O_RDWR, 0); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					delete(s.unsynced, i)
				} else if first == nil {
					first = err
				}
				continue
			}
			opened = true
		}
		err := syncFile(f)
		if opened {
			_ = f.Close()
		}
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		delete(s.unsynced, i)
	}
	return first
}

// ReadAt fills p from the torrent data at offset off.
func (s *storage) ReadAt(p []byte, off int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.span(off, len(p), func(fi int, fileOff int64, lo, hi int) error {
		f, err := s.file(fi, false)
		if err != nil {
			return err
		}
		n, err := f.ReadAt(p[lo:hi], fileOff)
		if err == io.EOF && n == hi-lo {
			err = nil
		}
		if err == nil && n != hi-lo {
			err = io.ErrUnexpectedEOF
		}
		return err
	})
}

// Finalize creates empty files and trims any file longer than the torrent says.
func (s *storage) Finalize() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, f := range s.mi.Files {
		fh, err := s.file(i, true)
		if err != nil {
			return err
		}
		if fi, err := fh.Stat(); err == nil && fi.Size() != f.Length {
			if err := fh.Truncate(f.Length); err != nil {
				return err
			}
		}
		_ = fh.Sync()
	}
	return nil
}

// AnyFileExists reports whether any of the torrent's files is already on disk.
func (s *storage) AnyFileExists() bool {
	for _, p := range s.paths {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return true
		}
	}
	return false
}

// MissingFiles reports whether any non-empty file is absent.
func (s *storage) MissingFiles() bool {
	for i, p := range s.paths {
		if s.mi.Files[i].Length == 0 {
			continue
		}
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func (s *storage) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, f := range s.open {
		_ = f.Close()
		delete(s.open, i)
	}
	s.order = nil
}

// removeTorrentDir deletes <saveDir>/torrents/<hash> after checking it is a real folder.
func removeTorrentDir(saveDir string, hash InfoHash) error {
	root, err := filepath.Abs(saveDir)
	if err != nil {
		return err
	}
	parent := filepath.Join(root, "torrents")
	if fi, err := os.Lstat(parent); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("torrent folder check failed: %w", errUnsafePath)
	}
	dir := filepath.Join(parent, hash.Hex())
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errUnsafePath
	}
	return os.RemoveAll(dir)
}
