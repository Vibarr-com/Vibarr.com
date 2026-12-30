package bridge

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
)

// LibraryRoot is one of Vibarr's library folders as seen on Vibarr's own disk.
type LibraryRoot struct {
	ID     string
	MainID string
	Path   string
}

// PathMapping says where Vibarr sees a folder that the other app knows under another path,
// for example Radarr's "/movies" inside its container is "/mnt/media/movies" for Vibarr.
type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// FolderReport describes one of the other app's root folders and where Vibarr found its files.
type FolderReport struct {
	Path       string `json:"path"`
	Titles     int    `json:"titles"`
	Files      int    `json:"files"`
	Found      int    `json:"found"`
	VibarrPath string `json:"vibarr_path,omitempty"`
}

// ProfileReport says which Vibarr quality profile an other-app quality profile was matched to.
type ProfileReport struct {
	Name        string `json:"name"`
	Titles      int    `json:"titles"`
	Profile     string `json:"profile"`
	ProfileName string `json:"profile_name"`
}

// SetLibrary lets migrations link files the other app already has and match quality profiles.
// Without it titles are still imported, but files and profiles are not carried over.
func (s *Service) SetLibrary(dbm *db.Manager, roots func(context.Context) ([]LibraryRoot, error), profiles func(context.Context) ([]decision.IntentProfile, error)) {
	s.dbm = dbm
	s.roots = roots
	s.profiles = profiles
}

// Auto-detection stops for a root folder of the other app after this many files without a match,
// so a library Vibarr cannot see costs a handful of stat calls, not one per file per folder.
const maxAutoMisses = 10

// resolver maps file paths reported by the other app to files inside Vibarr's library folders.
// It only reads the disk (stat), never writes.
type resolver struct {
	roots   []LibraryRoot
	manual  []PathMapping
	learned map[string]PathMapping // other-app root folder -> learned mapping
	misses  map[string]int
	stat    func(string) (os.FileInfo, error)
}

func newResolver(roots []LibraryRoot, manual []PathMapping) *resolver {
	r := &resolver{learned: map[string]PathMapping{}, misses: map[string]int{}, stat: os.Stat}
	for _, root := range roots {
		p := strings.TrimSpace(root.Path)
		if p == "" {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			root.Path = filepath.Clean(abs)
			r.roots = append(r.roots, root)
		}
	}
	// Longer folders first so the most specific root wins.
	sort.SliceStable(r.roots, func(i, j int) bool { return len(r.roots[i].Path) > len(r.roots[j].Path) })
	for _, m := range manual {
		from, to := cleanArrPath(m.From), strings.TrimSpace(m.To)
		if from == "" || to == "" {
			continue
		}
		r.manual = append(r.manual, PathMapping{From: from, To: filepath.Clean(to)})
	}
	sort.SliceStable(r.manual, func(i, j int) bool { return len(r.manual[i].From) > len(r.manual[j].From) })
	return r
}

// cleanArrPath turns a path reported by the other app (Linux or Windows style) into a clean
// slash path, or "" when it is empty, relative or climbs with "..".
func cleanArrPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
	if p == "" {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return ""
		}
	}
	isWin := len(p) >= 2 && p[1] == ':'
	if !strings.HasPrefix(p, "/") && !isWin {
		return ""
	}
	c := path.Clean(p)
	if c == "." {
		return ""
	}
	return c
}

func isWinPath(p string) bool { return len(p) >= 2 && p[1] == ':' }

// trimArrPrefix returns the rest of p below prefix, matching whole folder names.
func trimArrPrefix(p, prefix string) (string, bool) {
	if prefix == "/" {
		return strings.TrimPrefix(p, "/"), true
	}
	fold := isWinPath(p) || isWinPath(prefix)
	pParts := strings.Split(p, "/")
	preParts := strings.Split(prefix, "/")
	if len(pParts) < len(preParts) {
		return "", false
	}
	for i, seg := range preParts {
		if fold {
			if !strings.EqualFold(pParts[i], seg) {
				return "", false
			}
		} else if pParts[i] != seg {
			return "", false
		}
	}
	if len(pParts) == len(preParts) {
		return "", true
	}
	return strings.Join(pParts[len(preParts):], "/"), true
}

// rootFor returns the Vibarr library folder holding the absolute path p and p relative to it.
func (r *resolver) rootFor(p string) (LibraryRoot, string, bool) {
	p = filepath.Clean(p)
	for _, root := range r.roots {
		rel, err := filepath.Rel(root.Path, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return root, filepath.ToSlash(rel), true
	}
	return LibraryRoot{}, "", false
}

func (r *resolver) isFile(p string) bool {
	fi, err := r.stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func joinUnder(base, rest string) string {
	if rest == "" {
		return base
	}
	return filepath.Join(base, filepath.FromSlash(rest))
}

// resolve finds where Vibarr sees the file the other app reports at arrPath (arrRoot is the
// other app's root folder holding it). ok is false when the file is not inside a Vibarr library folder.
func (r *resolver) resolve(arrRoot, arrPath string) (LibraryRoot, string, bool) {
	p := cleanArrPath(arrPath)
	if p == "" || len(r.roots) == 0 {
		return LibraryRoot{}, "", false
	}
	try := func(cand string) (LibraryRoot, string, bool) {
		root, rel, ok := r.rootFor(cand)
		if !ok || !r.isFile(cand) {
			return LibraryRoot{}, "", false
		}
		return root, rel, true
	}
	mappings := r.manual
	if m, ok := r.learned[arrRoot]; ok {
		mappings = append(append([]PathMapping{}, r.manual...), m)
	}
	for _, m := range mappings {
		if rest, ok := trimArrPrefix(p, m.From); ok {
			if root, rel, ok := try(joinUnder(m.To, rest)); ok {
				return root, rel, true
			}
		}
	}
	if !isWinPath(p) {
		if root, rel, ok := try(filepath.FromSlash(p)); ok {
			return root, rel, true
		}
	}
	if r.misses[arrRoot] >= maxAutoMisses {
		return LibraryRoot{}, "", false
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for k := 2; k <= 5 && k <= len(segs); k++ {
		tail := strings.Join(segs[len(segs)-k:], "/")
		for _, root := range r.roots {
			if found, rel, ok := try(joinUnder(root.Path, tail)); ok {
				from := strings.TrimSuffix(p, "/"+tail)
				if arrRoot != "" {
					r.learned[arrRoot] = PathMapping{From: from, To: root.Path}
				}
				return found, rel, true
			}
		}
	}
	r.misses[arrRoot]++
	return LibraryRoot{}, "", false
}

// vibarrPathFor tells where Vibarr sees the other app's root folder, once a file in it was found.
func (r *resolver) vibarrPathFor(arrRoot string) string {
	p := cleanArrPath(arrRoot)
	if p == "" {
		return ""
	}
	mappings := append([]PathMapping{}, r.manual...)
	if m, ok := r.learned[arrRoot]; ok {
		mappings = append(mappings, m)
	}
	for _, m := range mappings {
		if rest, ok := trimArrPrefix(p, m.From); ok {
			return joinUnder(m.To, rest)
		}
		if rest, ok := trimArrPrefix(m.From, p); ok && rest != "" {
			// The learned mapping sits below the root folder (title folders); report the parent.
			to := m.To
			for range strings.Split(rest, "/") {
				to = filepath.Dir(to)
			}
			return to
		}
	}
	if _, _, ok := r.rootFor(filepath.FromSlash(p)); ok {
		return filepath.FromSlash(p)
	}
	return ""
}

// arrRootOf picks the other app's root folder that holds itemPath.
func arrRootOf(rootFolders []string, itemPath, declared string) string {
	if d := cleanArrPath(declared); d != "" {
		return d
	}
	p := cleanArrPath(itemPath)
	best := ""
	for _, rf := range rootFolders {
		if _, ok := trimArrPrefix(p, rf); ok && len(rf) > len(best) {
			best = rf
		}
	}
	if best == "" && p != "" {
		best = path.Dir(p)
	}
	return best
}

type arrQuality struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Source     string `json:"source"`
	Resolution int    `json:"resolution"`
	Modifier   string `json:"modifier"`
}

type arrProfileItem struct {
	ID      int              `json:"id"`
	Name    string           `json:"name"`
	Allowed bool             `json:"allowed"`
	Quality *arrQuality      `json:"quality"`
	Items   []arrProfileItem `json:"items"`
}

type arrQualityProfile struct {
	ID     int              `json:"id"`
	Name   string           `json:"name"`
	Cutoff int              `json:"cutoff"`
	Items  []arrProfileItem `json:"items"`
}

func allowedQualities(items []arrProfileItem, parentAllowed bool) []arrQuality {
	var out []arrQuality
	for _, it := range items {
		allowed := it.Allowed || parentAllowed
		if it.Quality != nil {
			if allowed {
				out = append(out, *it.Quality)
			}
			continue
		}
		out = append(out, allowedQualities(it.Items, allowed)...)
	}
	return out
}

// cutoffQualities returns the quality (or every quality of the group) the profile stops upgrading at.
func cutoffQualities(items []arrProfileItem, cutoff int) []arrQuality {
	for _, it := range items {
		if it.Quality != nil {
			if it.Quality.ID == cutoff {
				return []arrQuality{*it.Quality}
			}
			continue
		}
		if it.ID == cutoff {
			return allowedQualities(it.Items, true)
		}
		if found := cutoffQualities(it.Items, cutoff); len(found) > 0 {
			return found
		}
	}
	return nil
}

func isRemux(q arrQuality) bool {
	return strings.Contains(strings.ToLower(q.Modifier), "remux") || strings.Contains(strings.ToLower(q.Name), "remux") ||
		strings.EqualFold(q.Source, "blurayRaw")
}

// matchProfile picks the Vibarr quality profile closest to an other-app quality profile:
// a Vibarr profile with the same name, else one chosen from the resolution it aims for.
func matchProfile(p arrQualityProfile, vibarr []decision.IntentProfile) string {
	name := strings.TrimSpace(p.Name)
	for _, vp := range vibarr {
		if name != "" && (strings.EqualFold(vp.Name, name) || strings.EqualFold(vp.ID, name)) {
			return vp.ID
		}
	}
	allowed := allowedQualities(p.Items, false)
	cutoff := cutoffQualities(p.Items, p.Cutoff)
	if len(allowed) == 0 {
		return decision.DefaultProfileID
	}
	minRes, maxRes := 1<<30, 0
	remux2160 := false
	for _, q := range allowed {
		if q.Resolution > 0 && q.Resolution < minRes {
			minRes = q.Resolution
		}
		if q.Resolution > maxRes {
			maxRes = q.Resolution
		}
		if q.Resolution >= 2160 && isRemux(q) {
			remux2160 = true
		}
	}
	target := maxRes
	for _, q := range cutoff {
		if q.Resolution > 0 {
			target = q.Resolution
			break
		}
	}
	switch {
	case minRes <= 480 && maxRes >= 2160:
		// Everything from SD to 4K is allowed: "take the best there is".
		return decision.DefaultProfileID
	case target >= 2160 && remux2160:
		return "2160p-dv-remux"
	case target >= 2160:
		return "4k-web-compact"
	case target >= 720:
		return "1080p-direct"
	default:
		return decision.DefaultProfileID
	}
}

func profileName(id string, vibarr []decision.IntentProfile) string {
	for _, vp := range vibarr {
		if vp.ID == id {
			return vp.Name
		}
	}
	if p, ok := decision.FindProfile(id); ok {
		return p.Name
	}
	return id
}
