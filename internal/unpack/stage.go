package unpack

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// namespace hands out relative paths that cannot collide with each other,
// even on a file system that ignores letter case.
type namespace struct {
	dirs map[string]string // folded requested folder -> folder actually used
	used map[string]bool   // folded paths already handed out
}

func newNamespace() *namespace {
	return &namespace{dirs: map[string]string{}, used: map[string]bool{}}
}

// dir returns the folder to use for rel, reusing the spelling of the first
// entry that named it.
func (ns *namespace) dir(rel string) string {
	current := ""
	for _, part := range strings.Split(rel, "/") {
		want := foldKey(path.Join(current, part))
		if actual, ok := ns.dirs[want]; ok {
			current = actual
			continue
		}
		actual := ns.unique(current, part)
		ns.dirs[want] = actual
		current = actual
	}
	return current
}

// file returns a unique path for the file rel.
func (ns *namespace) file(rel string) string {
	dir, base := path.Split(rel)
	parent := ""
	if dir = strings.TrimSuffix(dir, "/"); dir != "" {
		parent = ns.dir(dir)
	}
	return ns.unique(parent, base)
}

func (ns *namespace) unique(parent, base string) string {
	candidate := path.Join(parent, base)
	for n := 2; ns.used[foldKey(candidate)]; n++ {
		candidate = path.Join(parent, numberedName(base, n))
	}
	ns.used[foldKey(candidate)] = true
	return candidate
}

// numberedName inserts " (n)" before the extension of base.
func numberedName(base string, n int) string {
	ext := path.Ext(base)
	if len(ext) > 16 || ext == base {
		ext = ""
	}
	suffix := fmt.Sprintf(" (%d)", n)
	stem := truncateName(strings.TrimSuffix(base, ext), maxNameBytes-len(ext)-len(suffix))
	return stem + suffix + ext
}

// diskNames caches folder listings so new files can avoid names that already
// exist, compared without regard to letter case.
type diskNames struct {
	listings map[string]map[string]string // folder -> folded name -> name on disk
}

func (d *diskNames) list(dir string) map[string]string {
	if m, ok := d.listings[dir]; ok {
		return m
	}
	m := map[string]string{}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, ent := range entries {
			m[foldKey(ent.Name())] = ent.Name()
		}
	}
	d.listings[dir] = m
	return m
}

func (d *diskNames) freeName(dir, base string) string {
	taken := d.list(dir)
	name := base
	for n := 2; taken[foldKey(name)] != "" || exists(filepath.Join(dir, name)); n++ {
		name = numberedName(base, n)
	}
	taken[foldKey(name)] = name
	return name
}

// exists asks the file system itself, which may match names that foldKey
// keeps apart, such as composed and decomposed spellings of one letter.
func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// commitStage moves every staged file into dest. Existing files are never
// replaced: a clashing name gets a numbered suffix. If a move fails, the
// files already moved are removed again so dest is left as it was.
func commitStage(stage, dest string, plan []planned) (files []string, err error) {
	disk := &diskNames{listings: map[string]map[string]string{}}
	var madeDirs []string
	defer func() {
		if err == nil {
			return
		}
		for _, f := range files {
			_ = os.Remove(f)
		}
		for i := len(madeDirs) - 1; i >= 0; i-- {
			_ = os.Remove(madeDirs[i])
		}
		files = nil
	}()

	// ensureDir maps a staged relative folder onto dest, reusing an existing
	// folder whose name differs only by case.
	resolved := map[string]string{"": dest}
	var ensureDir func(rel string) (string, error)
	ensureDir = func(rel string) (string, error) {
		if abs, ok := resolved[rel]; ok {
			return abs, nil
		}
		parentRel, part := path.Split(rel)
		parent, err := ensureDir(strings.TrimSuffix(parentRel, "/"))
		if err != nil {
			return "", err
		}
		taken := disk.list(parent)
		if existing := taken[foldKey(part)]; existing != "" {
			if st, err := os.Lstat(filepath.Join(parent, existing)); err == nil && st.IsDir() {
				resolved[rel] = filepath.Join(parent, existing)
				return resolved[rel], nil
			}
		}
		abs := filepath.Join(parent, disk.freeName(parent, part))
		if err := os.Mkdir(abs, 0o755); err != nil {
			return "", err
		}
		madeDirs = append(madeDirs, abs)
		resolved[rel] = abs
		return abs, nil
	}

	for _, p := range plan {
		if p.dir {
			if _, err := ensureDir(p.rel); err != nil {
				return files, err
			}
			continue
		}
		dirRel, base := path.Split(p.rel)
		dir, err := ensureDir(strings.TrimSuffix(dirRel, "/"))
		if err != nil {
			return files, err
		}
		final := filepath.Join(dir, disk.freeName(dir, base))
		staged := p.rel
		if p.from != "" {
			staged = p.from
		}
		if err := os.Rename(filepath.Join(stage, filepath.FromSlash(staged)), final); err != nil {
			return files, err
		}
		files = append(files, final)
	}
	return files, nil
}
