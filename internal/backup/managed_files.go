package backup

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

const (
	// ManagedFilesFormat is the layout version of the managed-files member that follows the database.
	ManagedFilesFormat = 1

	MaxManagedFiles            = 200
	MaxManagedFileBytes  int64 = 512 << 20
	MaxManagedTotalBytes int64 = 2 << 30
)

// managedRoots are the config-folder subdirectories whose files travel with a backup.
var managedRoots = map[string]bool{"iptv": true}

var managedNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ManagedFile is one entry of the archive's managed-file inventory. Path is slash-separated and
// relative to the config folder, e.g. "iptv/playlist-3.m3u".
type ManagedFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type managedSource struct {
	ManagedFile
	abs string
}

// splitManagedPath accepts only "<root>/<name>" with a plain root and a safe file name.
func splitManagedPath(p string) (root, name string, ok bool) {
	if strings.Contains(p, "\\") || path.Clean(p) != p {
		return "", "", false
	}
	root, name, found := strings.Cut(p, "/")
	if !found || strings.Contains(name, "/") || root == "" {
		return "", "", false
	}
	for _, c := range root {
		if c < 'a' || c > 'z' {
			return "", "", false
		}
	}
	if !managedNameRe.MatchString(name) || name == "." || name == ".." {
		return "", "", false
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || isWindowsReservedDeviceName(name) {
		return "", "", false
	}
	return root, name, true
}

func isWindowsReservedDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

func validateManagedInventory(m Manifest) error {
	if len(m.ManagedFiles) == 0 {
		return nil
	}
	if m.ManagedFilesVersion > ManagedFilesFormat {
		return ErrUnsupportedVersion
	}
	if m.ManagedFilesVersion < 1 || len(m.ManagedFiles) > MaxManagedFiles {
		return ErrCorrupt
	}
	seen := make(map[string]bool, len(m.ManagedFiles))
	var total int64
	for _, f := range m.ManagedFiles {
		if _, _, ok := splitManagedPath(f.Path); !ok || seen[f.Path] {
			return ErrCorrupt
		}
		seen[f.Path] = true
		if f.Size < 0 || f.Size > MaxManagedFileBytes || len(f.SHA256) != sha256.Size*2 {
			return ErrCorrupt
		}
		total += f.Size
		if total > MaxManagedTotalBytes {
			return ErrDecompressedTooLarge
		}
	}
	return nil
}

func hashFile(p string) (int64, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxManagedFileBytes+1))
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// collectManagedFiles lists the files under each managed root of configDir. Hidden files (in-progress
// uploads), links, folders and unexpected names are left out.
func collectManagedFiles(configDir string) ([]managedSource, error) {
	if strings.TrimSpace(configDir) == "" {
		return nil, nil
	}
	roots := make([]string, 0, len(managedRoots))
	for r := range managedRoots {
		roots = append(roots, r)
	}
	sort.Strings(roots)
	var out []managedSource
	var total int64
	for _, root := range roots {
		dir := filepath.Join(configDir, root)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %s files: %w", root, err)
		}
		for _, ent := range entries {
			if !ent.Type().IsRegular() || !managedNameRe.MatchString(ent.Name()) {
				continue
			}
			abs := filepath.Join(dir, ent.Name())
			size, sum, err := hashFile(abs)
			if err != nil {
				return nil, fmt.Errorf("read %s/%s: %w", root, ent.Name(), err)
			}
			if size > MaxManagedFileBytes {
				return nil, fmt.Errorf("%s/%s is larger than the %d MiB a backup can carry", root, ent.Name(), MaxManagedFileBytes>>20)
			}
			total += size
			if len(out) >= MaxManagedFiles || total > MaxManagedTotalBytes {
				return nil, fmt.Errorf("too many uploaded files to include in a backup (limit %d files, %d MiB)", MaxManagedFiles, MaxManagedTotalBytes>>20)
			}
			out = append(out, managedSource{ManagedFile: ManagedFile{Path: root + "/" + ent.Name(), Size: size, SHA256: sum}, abs: abs})
		}
	}
	return out, nil
}

func writeManagedFiles(w io.Writer, files []managedSource) error {
	gz, err := gzip.NewWriterLevel(w, gzip.DefaultCompression)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := copyManagedFile(gz, f); err != nil {
			_ = gz.Close()
			return err
		}
	}
	return gz.Close()
}

func copyManagedFile(w io.Writer, f managedSource) error {
	src, err := os.Open(f.abs)
	if err != nil {
		return fmt.Errorf("read %s: %w", f.Path, err)
	}
	defer src.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(src, f.Size+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", f.Path, err)
	}
	if n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("%s changed while the backup was being written; try again", f.Path)
	}
	return nil
}

// readManagedFiles verifies every inventoried file in the managed-files member. Files under a known
// root are written below filesDir when it is set; others are only verified.
func readManagedFiles(r io.Reader, files []ManagedFile, filesDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return ErrCorrupt
	}
	gz.Multistream(false)
	defer gz.Close()
	for _, f := range files {
		root, name, _ := splitManagedPath(f.Path)
		var dst io.Writer = io.Discard
		var out *os.File
		if filesDir != "" && managedRoots[root] {
			dir := filepath.Join(filesDir, root)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			out, err = os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			dst = out
		}
		h := sha256.New()
		n, cerr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(gz, f.Size))
		var syncErr, closeErr error
		if out != nil {
			syncErr = out.Sync()
			closeErr = out.Close()
		}
		if cerr != nil || n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return ErrCorrupt
		}
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	var extra [1]byte
	if n, _ := gz.Read(extra[:]); n > 0 {
		return ErrCorrupt
	}
	if err := gz.Close(); err != nil {
		return ErrCorrupt
	}
	return nil
}

// placeManagedFiles moves staged files into configDir, replacing same-named files atomically. It
// is safe to run again after an interruption: files already moved are simply no longer staged.
func placeManagedFiles(stagedDir, configDir string) (int, error) {
	if stagedDir == "" {
		return 0, nil
	}
	placed := 0
	for root := range managedRoots {
		srcDir := filepath.Join(stagedDir, root)
		entries, err := os.ReadDir(srcDir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return placed, err
		}
		dstDir := filepath.Join(configDir, root)
		if err := os.MkdirAll(dstDir, 0o750); err != nil {
			return placed, err
		}
		for _, ent := range entries {
			if !ent.Type().IsRegular() || !managedNameRe.MatchString(ent.Name()) {
				continue
			}
			if err := moveFileReplacing(filepath.Join(srcDir, ent.Name()), filepath.Join(dstDir, ent.Name())); err != nil {
				return placed, fmt.Errorf("place %s/%s: %w", root, ent.Name(), err)
			}
			placed++
		}
		if err := syncDirHook(dstDir); err != nil {
			return placed, fmt.Errorf("sync %s directory: %w", root, err)
		}
	}
	return placed, nil
}

func moveFileReplacing(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyFileDurable(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

// copyFileDurable writes src to a temporary file next to dst, syncs it and renames it over dst.
func copyFileDurable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".restore-tmp"
	_ = os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDirHook(filepath.Dir(dst))
}

var syncDirHook = syncDir

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	if serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.EBADF) && !errors.Is(serr, errors.ErrUnsupported) {
		return serr
	}
	return cerr
}
