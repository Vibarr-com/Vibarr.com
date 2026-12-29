package unpack

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	reRarPart  = regexp.MustCompile(`(?i)^(.*)\.part(\d+)\.rar$`)
	reRarFirst = regexp.MustCompile(`(?i)^(.*)\.rar$`)
	reRarOld   = regexp.MustCompile(`(?i)^(.*)\.([r-z])(\d\d)$`)
	reNumbered = regexp.MustCompile(`^(.*)\.(\d{3,5})$`)
)

// volumeSet is an ordered multi-volume archive. paths[i] is empty when volume
// i is known to belong to the set but is not on disk.
type volumeSet struct {
	paths []string
	// expect returns the file name volume i should have, for error messages.
	expect func(i int) string
}

// present returns the volumes that exist on disk, in order.
func (vs *volumeSet) present() []string {
	out := make([]string, 0, len(vs.paths))
	for _, p := range vs.paths {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// firstGap returns the index of the first missing volume, or -1.
func (vs *volumeSet) firstGap() int {
	for i, p := range vs.paths {
		if p == "" {
			return i
		}
	}
	return -1
}

func (vs *volumeSet) totalSize() int64 {
	var total int64
	for _, p := range vs.present() {
		if st, err := os.Stat(p); err == nil {
			total += st.Size()
		}
	}
	return total
}

// maxVolumes bounds a volume number read from a file name or header, so a
// bogus number cannot make the set allocate one slot per missing volume.
const maxVolumes = 99999

// rarNameIndex classifies a file name against the RAR volume naming schemes
// and returns the scheme, the set's stem and the zero-based volume index.
func rarNameIndex(name string) (scheme, stem string, index int, ok bool) {
	if m := reRarPart.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 || n > maxVolumes {
			return "", "", 0, false
		}
		return "part", m[1], n - 1, true
	}
	if m := reRarFirst.FindStringSubmatch(name); m != nil {
		return "old", m[1], 0, true
	}
	if m := reRarOld.FindStringSubmatch(name); m != nil {
		letter := strings.ToLower(m[2])[0]
		n, _ := strconv.Atoi(m[3])
		return "old", m[1], int(letter-'r')*100 + n + 1, true
	}
	if m := reNumbered.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 {
			return "", "", 0, false
		}
		return "numbered", m[1], n - 1, true
	}
	return "", "", 0, false
}

// rarExpectedName builds the name of volume index for a naming scheme, using
// first (the name of an existing volume) as the template for width and case.
func rarExpectedName(scheme, stem, template string, index int) string {
	switch scheme {
	case "part":
		width := 2
		if m := reRarPart.FindStringSubmatch(template); m != nil {
			width = len(m[2])
		}
		return fmt.Sprintf("%s.part%0*d.rar", stem, width, index+1)
	case "numbered":
		width := 3
		if m := reNumbered.FindStringSubmatch(template); m != nil {
			width = len(m[2])
		}
		return fmt.Sprintf("%s.%0*d", stem, width, index+1)
	}
	if index == 0 {
		return stem + ".rar"
	}
	return fmt.Sprintf("%s.%c%02d", stem, 'r'+byte((index-1)/100), (index-1)%100)
}

// isNonRARZVolume reports whether path has a ".sNN" to ".zNN" extension without a RAR
// signature. Only sets of more than a hundred volumes reach those letters, while unrelated
// files such as "tool.x64" or a PKZIP split volume use them too, so there the name alone
// never makes a file an old-style RAR volume.
func isNonRARZVolume(path string) bool {
	m := reRarOld.FindStringSubmatch(filepath.Base(path))
	if m == nil || strings.EqualFold(m[2], "r") {
		return false
	}
	_, isRAR := probeRAR(path)
	return !isRAR
}

// resolveRARSet finds every volume of the set that archivePath belongs to.
// Sets that follow a RAR naming scheme are matched by name. A lone file whose
// header says it is one volume of a set is matched against the other RAR
// volumes in the folder by the volume number recorded inside each of them,
// which is how sets with scrambled names are put back in order.
func resolveRARSet(archivePath string) (*volumeSet, error) {
	dir, base := filepath.Split(archivePath)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	scheme, stem, _, named := rarNameIndex(base)
	if named {
		vs := &volumeSet{expect: func(i int) string { return rarExpectedName(scheme, stem, base, i) }}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			s, st, idx, ok := rarNameIndex(ent.Name())
			if !ok || s != scheme || !strings.EqualFold(st, stem) {
				continue
			}
			candidate := filepath.Join(dir, ent.Name())
			if s == "old" && isNonRARZVolume(candidate) {
				continue
			}
			for len(vs.paths) <= idx {
				vs.paths = append(vs.paths, "")
			}
			vs.paths[idx] = preferVolume(vs.paths[idx], candidate, stem)
		}
		if len(vs.present()) > 1 || vs.firstGap() >= 0 {
			return vs, nil
		}
	}
	info, isRAR := probeRAR(archivePath)
	if !isRAR || !info.MultiVolume {
		return &volumeSet{paths: []string{archivePath}, expect: func(int) string { return base }}, nil
	}
	byHeader, headerErr := resolveRARSetByHeader(dir, entries, base, info.Version)
	if headerErr == nil && len(byHeader.present()) > 1 {
		return byHeader, nil
	}
	if named {
		// A conventionally named volume whose companions are all absent.
		return &volumeSet{paths: []string{archivePath}, expect: func(i int) string { return rarExpectedName(scheme, stem, base, i) }}, nil
	}
	if headerErr != nil {
		return nil, headerErr
	}
	return byHeader, nil
}

// preferVolume picks between two files that claim the same volume slot, which
// happens when a set was posted twice with different letter case. The name
// whose stem matches the requested one exactly wins, then the larger file.
func preferVolume(current, candidate, stem string) string {
	if current == "" {
		return candidate
	}
	curExact := strings.HasPrefix(filepath.Base(current), stem)
	candExact := strings.HasPrefix(filepath.Base(candidate), stem)
	if curExact != candExact {
		if candExact {
			return candidate
		}
		return current
	}
	cs, err1 := os.Stat(current)
	ns, err2 := os.Stat(candidate)
	if err1 == nil && err2 == nil && ns.Size() > cs.Size() {
		return candidate
	}
	return current
}

func resolveRARSetByHeader(dir string, entries []os.DirEntry, base string, version int) (*volumeSet, error) {
	// Stems that own a conventionally named continuation volume: their files
	// form a named set and must never be borrowed.
	namedStems := map[string]bool{}
	for _, ent := range entries {
		if scheme, stem, idx, ok := rarNameIndex(ent.Name()); ok && (scheme == "part" || idx > 0) {
			if scheme == "old" && isNonRARZVolume(filepath.Join(dir, ent.Name())) {
				continue
			}
			namedStems[strings.ToLower(stem)] = true
		}
	}
	vs := &volumeSet{expect: func(i int) string { return fmt.Sprintf("number %d of the set", i+1) }}
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() && ent.Name() != base {
			names = append(names, ent.Name())
		}
	}
	sort.Strings(names)
	slots := map[int][]headerVolume{}
	anchor := -1
	top := -1
	for _, name := range append([]string{base}, names...) {
		if _, stem, _, ok := rarNameIndex(name); ok && name != base && namedStems[strings.ToLower(stem)] {
			continue
		}
		p := filepath.Join(dir, name)
		info, ok := probeRAR(p)
		if !ok || !info.MultiVolume || info.Version != version {
			continue
		}
		if info.VolumeNumber >= maxVolumes {
			continue
		}
		if info.VolumeNumber < 0 {
			return nil, &Error{Kind: KindUnsupported, Archive: base,
				Detail: "its volumes have scrambled names and do not record their order"}
		}
		hv := headerVolume{path: p, edges: probeRAREdges(p, version), last: info.EndKnown && !info.MoreVolumes}
		if name == base {
			anchor = info.VolumeNumber
		}
		slots[info.VolumeNumber] = append(slots[info.VolumeNumber], hv)
		top = max(top, info.VolumeNumber)
	}
	if top < 0 {
		vs.paths = []string{filepath.Join(dir, base)}
		return vs, nil
	}
	if anchor < 0 {
		for anchor = 0; len(slots[anchor]) == 0; anchor++ {
		}
	}
	vs.paths = chainVolumes(slots, anchor, top)
	return vs, nil
}

// headerVolume is a candidate volume of a set whose names say nothing.
type headerVolume struct {
	path  string
	edges rarEdges
	last  bool // its end record says no volume follows
}

// volumesLink scores whether next can follow prev in one set: 2 when the file
// split across them carries the same name in both, 1 when nothing contradicts
// it, 0 when they belong to different sets.
func volumesLink(prev, next headerVolume) int {
	if !prev.edges.ok || !next.edges.ok {
		return 1
	}
	if prev.edges.lastCont {
		if next.edges.firstCont && strings.EqualFold(prev.edges.last, next.edges.first) {
			return 2
		}
		return 0
	}
	if next.edges.firstCont {
		return 0
	}
	return 1
}

// pickVolume returns the best-linking candidate; ties go to the earlier name.
func pickVolume(cands []headerVolume, score func(headerVolume) int) (headerVolume, bool) {
	best, bestScore := headerVolume{}, 0
	for _, c := range cands {
		if s := score(c); s > bestScore {
			best, bestScore = c, s
		}
	}
	return best, bestScore > 0
}

// chainVolumes builds the set that the anchor volume belongs to, walking out
// from it in both directions so volumes of another set with the same numbers,
// as in a pack of scrambled sets sharing one folder, are left alone. A slot
// with no volume that links is left empty and reported as missing.
func chainVolumes(slots map[int][]headerVolume, anchor, top int) []string {
	paths := make([]string, top+1)
	start := slots[anchor][0]
	paths[anchor] = start.path

	cur, known := start, true
	end := top
	for k := anchor + 1; k <= top; k++ {
		if known && cur.last {
			end = k - 1
			break
		}
		if !known {
			if len(slots[k]) > 0 {
				cur, known = slots[k][0], true
				paths[k] = cur.path
			}
			continue
		}
		prev := cur
		next, ok := pickVolume(slots[k], func(c headerVolume) int { return volumesLink(prev, c) })
		if !ok {
			if len(slots[k]) > 0 && prev.edges.ok && !prev.edges.lastCont {
				// Only other sets' volumes are left and nothing runs on: the set ends here.
				end = k - 1
				break
			}
			known = false
			continue
		}
		paths[k], cur = next.path, next
	}

	cur, known = start, true
	for k := anchor - 1; k >= 0; k-- {
		if !known {
			if len(slots[k]) > 0 {
				cur, known = slots[k][0], true
				paths[k] = cur.path
			}
			continue
		}
		after := cur
		prev, ok := pickVolume(slots[k], func(c headerVolume) int {
			if c.last {
				return 0
			}
			return volumesLink(c, after)
		})
		if !ok {
			known = false
			continue
		}
		paths[k], cur = prev.path, prev
	}
	return paths[:end+1]
}

// resolveSevenZipSet returns the volumes of a 7z archive: the file itself, or
// every name.7z.NNN part when it was split.
func resolveSevenZipSet(archivePath string) (*volumeSet, error) {
	dir, base := filepath.Split(archivePath)
	if dir == "" {
		dir = "."
	}
	m := reNumbered.FindStringSubmatch(base)
	if m == nil {
		return &volumeSet{paths: []string{archivePath}, expect: func(int) string { return base }}, nil
	}
	return resolveNumberedSet(dir, m[1], len(m[2]))
}

// resolveNumberedSet collects stem.001, stem.002, ... from dir.
func resolveNumberedSet(dir, stem string, width int) (*volumeSet, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	vs := &volumeSet{expect: func(i int) string { return fmt.Sprintf("%s.%0*d", stem, width, i+1) }}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		m := reNumbered.FindStringSubmatch(ent.Name())
		if m == nil || !strings.EqualFold(m[1], stem) {
			continue
		}
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 {
			continue
		}
		for len(vs.paths) < n {
			vs.paths = append(vs.paths, "")
		}
		vs.paths[n-1] = preferVolume(vs.paths[n-1], filepath.Join(dir, ent.Name()), stem)
	}
	return vs, nil
}

// OrphanedSet looks for archive volumes in dir whose first volume is absent,
// which would otherwise go unnoticed because unpacking starts from the first
// volume. It returns a KindMissingVolume error naming the absent file.
func OrphanedSet(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	have := map[string]bool{}
	for _, ent := range entries {
		have[strings.ToLower(ent.Name())] = true
	}
	done := unpackedIndex{}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if done.has(filepath.Join(dir, name)) {
			continue
		}
		scheme, stem, idx, ok := rarNameIndex(name)
		if !ok || idx == 0 {
			continue
		}
		first := rarExpectedName(scheme, stem, name, 0)
		isSevenZip := scheme == "numbered" && strings.HasSuffix(strings.ToLower(stem), ".7z")
		if scheme == "numbered" && !isSevenZip {
			continue
		}
		if have[strings.ToLower(first)] {
			continue
		}
		if scheme == "part" {
			// Volume numbers are padded differently from set to set.
			padded := false
			for width := 1; width <= 5; width++ {
				padded = padded || have[strings.ToLower(fmt.Sprintf("%s.part%0*d.rar", stem, width, 1))]
			}
			if padded {
				continue
			}
		}
		if !isSevenZip {
			if info, isRAR := probeRAR(filepath.Join(dir, name)); !isRAR || !info.MultiVolume {
				continue
			}
		}
		return &Error{Kind: KindMissingVolume, Archive: first, Volume: first}
	}
	return nil
}

// VolumeFiles returns the files on disk that belong to the same archive set
// as archivePath, matched strictly by the set's naming scheme, so files that
// merely share a prefix are never included.
func VolumeFiles(archivePath string) []string {
	dir, base := filepath.Split(archivePath)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	low := strings.ToLower(base)
	if m := reNumbered.FindStringSubmatch(base); m != nil && strings.HasSuffix(strings.ToLower(m[1]), ".7z") {
		for _, ent := range entries {
			if n := reNumbered.FindStringSubmatch(ent.Name()); n != nil && strings.EqualFold(n[1], m[1]) {
				out = append(out, filepath.Join(dir, ent.Name()))
			}
		}
		return out
	}
	scheme, stem, _, ok := rarNameIndex(base)
	if !ok || strings.HasSuffix(low, ".7z") || (scheme == "old" && isNonRARZVolume(archivePath)) {
		if _, err := os.Lstat(archivePath); err == nil {
			return []string{archivePath}
		}
		return nil
	}
	for _, ent := range entries {
		if s, st, _, ok := rarNameIndex(ent.Name()); ok && s == scheme && strings.EqualFold(st, stem) {
			p := filepath.Join(dir, ent.Name())
			if s == "old" && isNonRARZVolume(p) {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}
