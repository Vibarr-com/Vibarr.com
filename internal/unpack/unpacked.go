package unpack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// UnpackedMarkerName is the file, kept next to the archive volumes, that lists the archive sets
// already extracted and whose volumes were (or are about to be) deleted. An unpack interrupted
// after that point resumes without counting those volumes as lost.
const UnpackedMarkerName = ".vibarr-unpacked.json"

const (
	unpackedMarkerVersion  = 1
	unpackedMarkerMaxBytes = 4 << 20
)

type unpackedSet struct {
	Archive string   `json:"archive"`
	Volumes []string `json:"volumes"`
}

type unpackedMarker struct {
	Version int           `json:"version"`
	Sets    []unpackedSet `json:"sets"`
}

// IsUnpackedMarkerName reports whether name is the unpack marker's file name.
func IsUnpackedMarkerName(name string) bool {
	return strings.EqualFold(filepath.Base(name), UnpackedMarkerName)
}

func readUnpackedMarker(dir string) *unpackedMarker {
	p := filepath.Join(dir, UnpackedMarkerName)
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > unpackedMarkerMaxBytes {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var m unpackedMarker
	if json.Unmarshal(raw, &m) != nil || m.Version != unpackedMarkerVersion {
		return nil
	}
	return &m
}

// RecordUnpacked adds an extracted archive set to the marker in the archive's folder. It must
// succeed before any of the set's volumes is deleted. The marker is replaced atomically.
func RecordUnpacked(archivePath string, volumes []string) error {
	dir := filepath.Dir(archivePath)
	m := readUnpackedMarker(dir)
	if m == nil {
		m = &unpackedMarker{Version: unpackedMarkerVersion}
	}
	set := unpackedSet{Archive: filepath.Base(archivePath)}
	seen := map[string]bool{}
	for _, v := range append([]string{archivePath}, volumes...) {
		if filepath.Dir(v) != dir {
			continue
		}
		name := filepath.Base(v)
		if key := strings.ToLower(name); !seen[key] {
			seen[key] = true
			set.Volumes = append(set.Volumes, name)
		}
	}
	sort.Strings(set.Volumes)
	kept := m.Sets[:0]
	for _, s := range m.Sets {
		if !strings.EqualFold(s.Archive, set.Archive) {
			kept = append(kept, s)
		}
	}
	m.Sets = append(kept, set)
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(raw) > unpackedMarkerMaxBytes {
		return &Error{Kind: KindIO, Archive: set.Archive, Detail: "the list of unpacked archive volumes grew too large"}
	}
	return writeFileAtomic(filepath.Join(dir, UnpackedMarkerName), raw)
}

// UnpackedVolumes returns the volume paths of the recorded set that archivePath belongs to, or
// nil when no extracted set lists it.
func UnpackedVolumes(archivePath string) []string {
	dir, base := filepath.Dir(archivePath), filepath.Base(archivePath)
	m := readUnpackedMarker(dir)
	if m == nil {
		return nil
	}
	for _, s := range m.Sets {
		for _, v := range s.Volumes {
			if strings.EqualFold(v, base) {
				out := make([]string, 0, len(s.Volumes))
				for _, name := range s.Volumes {
					if p, ok := par2Path(dir, name); ok && filepath.Dir(p) == dir {
						out = append(out, p)
					}
				}
				return out
			}
		}
	}
	return nil
}

// RemoveUnpackedMarkers deletes every unpack marker below dir.
func RemoveUnpackedMarkers(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && IsUnpackedMarkerName(d.Name()) {
			_ = os.Remove(p)
		}
		return nil
	})
}

// unpackedIndex answers whether a missing file is a volume of an already extracted set, reading
// each folder's marker once.
type unpackedIndex map[string]map[string]bool

func (ix unpackedIndex) has(path string) bool {
	dir := filepath.Dir(path)
	names, ok := ix[dir]
	if !ok {
		names = map[string]bool{}
		if m := readUnpackedMarker(dir); m != nil {
			for _, s := range m.Sets {
				for _, v := range s.Volumes {
					names[strings.ToLower(v)] = true
				}
			}
		}
		ix[dir] = names
	}
	return names[strings.ToLower(filepath.Base(path))]
}

// goneAfterUnpack reports a file that is absent because its archive set was already extracted.
func (ix unpackedIndex) goneAfterUnpack(path string) bool {
	if !ix.has(path) {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vibarr-unpacked-*.tmp")
	if err != nil {
		return classify("", err)
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return classify("", fmt.Errorf("write unpack marker: %w", err))
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return classify("", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return classify("", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return classify("", err)
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
