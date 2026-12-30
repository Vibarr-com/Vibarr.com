package diagnostics

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// MountEntry is one line of /proc/self/mountinfo.
type MountEntry struct {
	MountPoint string
	FSType     string
}

// FolderSuggestions lists folders that make sense for the library and downloads on this machine.
type FolderSuggestions struct {
	InContainer bool         `json:"in_container"`
	RunAs       string       `json:"run_as,omitempty"`
	Mounts      []MountedDir `json:"mounts"`
	Media       []string     `json:"media"`
	Staging     []string     `json:"staging"`
}

// MountedDir is a folder the container got from the host.
type MountedDir struct {
	Path     string  `json:"path"`
	Writable bool    `json:"writable"`
	FreeGB   float64 `json:"free_gb"`
	TotalGB  float64 `json:"total_gb"`
}

var (
	containerMarkers = []string{"/.dockerenv", "/run/.containerenv"}
	readMountTable   = func() []MountEntry {
		f, err := os.Open("/proc/self/mountinfo")
		if err != nil {
			return nil
		}
		defer f.Close()
		return parseMountInfo(f)
	}
)

// InContainer reports whether Vibarr runs inside a Docker or Podman container.
func InContainer() bool {
	for _, m := range containerMarkers {
		if _, err := os.Stat(m); err == nil {
			return true
		}
	}
	return false
}

func parseMountInfo(r io.Reader) []MountEntry {
	var out []MountEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 7 {
			continue
		}
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(fields) {
			continue
		}
		out = append(out, MountEntry{MountPoint: unescapeMountField(fields[4]), FSType: fields[sep+1]})
	}
	return out
}

// unescapeMountField turns the kernel's octal escapes (\040 for a space) back into characters.
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

var pseudoFSTypes = map[string]bool{
	"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true, "mqueue": true,
	"cgroup": true, "cgroup2": true, "securityfs": true, "pstore": true, "debugfs": true, "tracefs": true,
	"bpf": true, "fusectl": true, "configfs": true, "hugetlbfs": true, "autofs": true, "binfmt_misc": true,
	"nsfs": true, "ramfs": true, "rpc_pipefs": true,
}

var systemMountPrefixes = []string{"/proc", "/sys", "/dev", "/run", "/etc", "/usr", "/lib", "/bin", "/sbin", "/var", "/tmp", "/boot", "/opt", "/root"}

func underPath(p, root string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// dataMountPoints keeps the folders a user mapped into the container for media and downloads.
func dataMountPoints(entries []MountEntry, configDir string) []string {
	configDir = filepath.Clean(strings.TrimSpace(configDir))
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		mp := filepath.Clean(e.MountPoint)
		if mp == "/" || pseudoFSTypes[e.FSType] || seen[mp] {
			continue
		}
		skip := configDir != "." && configDir != "" && underPath(mp, configDir)
		for _, pre := range systemMountPrefixes {
			if underPath(mp, pre) {
				skip = true
				break
			}
		}
		if skip || !fsDir(mp) {
			continue
		}
		seen[mp] = true
		out = append(out, mp)
	}
	sort.Strings(out)
	return out
}

var fsDir = func(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// mountPointOf returns the mount point that holds path.
func mountPointOf(path string, entries []MountEntry) string {
	best := ""
	for _, e := range entries {
		mp := filepath.Clean(e.MountPoint)
		if underPath(path, mp) && len(mp) > len(best) {
			best = mp
		}
	}
	return best
}

// existingAncestor resolves path, or the nearest folder above it that exists, through symlinks.
func existingAncestor(path string) string {
	cand := filepath.Clean(path)
	for {
		if real, err := filepath.EvalSymlinks(cand); err == nil {
			if cand == path {
				return real
			}
			rest, _ := filepath.Rel(cand, path)
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(cand)
		if parent == cand {
			return filepath.Clean(path)
		}
		cand = parent
	}
}

// InsideContainerLayer reports whether path would be stored in the container's own writable layer,
// which is thrown away when the container is re-created or updated.
func InsideContainerLayer(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) || !InContainer() {
		return false
	}
	entries := readMountTable()
	if len(entries) == 0 {
		return false
	}
	return mountPointOf(existingAncestor(filepath.Clean(path)), entries) == "/"
}

// ContainerLayerMessage explains, in plain words, why a folder inside the container is unsafe.
func ContainerLayerMessage(path string) string {
	return "This folder (" + path + ") is inside the container itself, not on a drive or share from your server. " +
		"Anything saved here is erased when the container is updated or re-created. " +
		"Map a folder from your server into the container (for example to /data), restart Vibarr, then pick a folder inside it."
}

var mediaNames = map[string]bool{"media": true, "movies": true, "tv": true, "shows": true, "films": true, "library": true, "video": true, "videos": true}
var downloadNames = map[string]bool{"downloads": true, "download": true, "staging": true, "usenet": true, "torrents": true, "complete": true}

// suggestFolders proposes library and download folders inside the given mount points.
func suggestFolders(mounts []string) (media, staging []string) {
	addUniq := func(list []string, p string) []string {
		for _, x := range list {
			if x == p {
				return list
			}
		}
		return append(list, p)
	}
	firstExisting := func(base string, names ...string) string {
		for _, n := range names {
			if p := filepath.Join(base, n); fsDir(p) {
				return p
			}
		}
		return ""
	}
	for _, m := range mounts {
		name := strings.ToLower(filepath.Base(m))
		switch {
		case mediaNames[name]:
			media = addUniq(media, m)
		case downloadNames[name]:
			staging = addUniq(staging, m)
		default:
			if p := firstExisting(m, "media"); p != "" {
				media = addUniq(media, p)
			} else {
				media = addUniq(media, filepath.Join(m, "media"))
			}
			if p := firstExisting(m, "staging", "downloads", "usenet", "torrents"); p != "" {
				staging = addUniq(staging, p)
			} else {
				staging = addUniq(staging, filepath.Join(m, "staging"))
			}
		}
	}
	const maxEach = 6
	if len(media) > maxEach {
		media = media[:maxEach]
	}
	if len(staging) > maxEach {
		staging = staging[:maxEach]
	}
	return media, staging
}

// SuggestFolders lists sensible library and download folders. Inside a container only folders on
// mapped drives are offered; elsewhere the defaults plus common folders that exist.
func SuggestFolders(configDir, defaultMedia, defaultStaging string) FolderSuggestions {
	out := FolderSuggestions{Mounts: []MountedDir{}, Media: []string{}, Staging: []string{}}
	if InContainer() {
		out.InContainer = true
		out.RunAs = runAsLabel()
		mounts := dataMountPoints(readMountTable(), configDir)
		var writable []string
		for _, m := range mounts {
			md := MountedDir{Path: m, Writable: dirWritable(m)}
			if md.Writable {
				writable = append(writable, m)
			}
			if gb, err := freeSpaceGB(m); err == nil {
				md.FreeGB = gb
			}
			if gb, err := totalSpaceGB(m); err == nil {
				md.TotalGB = gb
			}
			out.Mounts = append(out.Mounts, md)
		}
		media, staging := suggestFolders(writable)
		out.Media = append(out.Media, media...)
		out.Staging = append(out.Staging, staging...)
		return out
	}
	add := func(list []string, p string, mustExist bool) []string {
		p = strings.TrimSpace(p)
		if p == "" || (mustExist && !fsDir(p)) {
			return list
		}
		for _, x := range list {
			if x == p {
				return list
			}
		}
		return append(list, p)
	}
	out.Media = add(out.Media, defaultMedia, false)
	for _, p := range []string{"/data/media", "/mnt/user/media", "/srv/media"} {
		out.Media = add(out.Media, p, true)
	}
	out.Staging = add(out.Staging, defaultStaging, false)
	for _, p := range []string{"/data/staging", "/data/downloads", "/downloads"} {
		out.Staging = add(out.Staging, p, true)
	}
	return out
}
