package diagnostics

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/vibarr/vibarr/internal/fserr"
)

func expandLeadingTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			rest := strings.TrimPrefix(p, "~")
			rest = strings.TrimLeft(rest, `/\`)
			if rest == "" {
				return home
			}
			return filepath.Join(home, rest)
		}
	}
	return p
}

type PathValidation struct {
	Path            string  `json:"path"`
	Valid           bool    `json:"valid"`
	Exists          bool    `json:"exists"`
	IsDir           bool    `json:"is_dir"`
	Writable        bool    `json:"writable"`
	FreeDiskGB      float64 `json:"free_disk_gb"`
	TotalDiskGB     float64 `json:"total_disk_gb"`
	HardlinkOK      *bool   `json:"hardlink_ok,omitempty"`
	HardlinkMessage string  `json:"hardlink_message,omitempty"`
	ContainerLayer  bool    `json:"container_layer,omitempty"`
	Status          string  `json:"status"` // "ok" | "warn" | "error"
	Message         string  `json:"message"`
}

type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type BrowseResult struct {
	Current string     `json:"current"`
	Parent  string     `json:"parent"`
	Roots   []DirEntry `json:"roots"`
	Dirs    []DirEntry `json:"dirs"`
	Error   string     `json:"error,omitempty"`
}

// ValidatePath checks existence, directory status, writability, free disk space,
// and optional cross-directory hardlink compatibility with pairWith.
func ValidatePath(rawPath, pairWith string, createIfMissing bool) PathValidation {
	p := strings.TrimSpace(rawPath)
	res := PathValidation{Path: p}
	if p == "" {
		res.Status = "error"
		res.Message = "Path cannot be empty."
		return res
	}
	p = expandLeadingTilde(p)
	clean := filepath.Clean(p)
	res.Path = clean
	if !filepath.IsAbs(clean) {
		res.Status = "error"
		res.Message = "Path must be an absolute path (e.g. /data/media or /Volumes/Media)."
		return res
	}
	if InsideContainerLayer(clean) {
		res.ContainerLayer = true
		res.Status = "error"
		res.Message = ContainerLayerMessage(clean)
		return res
	}

	info, err := os.Stat(clean)
	if os.IsNotExist(err) {
		if createIfMissing {
			if mkErr := os.MkdirAll(clean, 0o775); mkErr != nil {
				res.Status = "error"
				if errors.Is(mkErr, fs.ErrPermission) {
					res.Message = permissionMessage("create this folder")
				} else {
					res.Message = fmt.Sprintf("Could not create folder: %v", mkErr)
				}
				return res
			}
			info, err = os.Stat(clean)
		} else {
			res.Status = "warn"
			res.Message = "Folder does not exist yet — browse to pick an existing folder or click Create."
			return res
		}
	}
	if err != nil {
		res.Status = "error"
		res.Message = fmt.Sprintf("Cannot access path: %v", err)
		return res
	}
	res.Exists = true
	if !info.IsDir() {
		res.Status = "error"
		res.Message = "Path points to a file, not a directory."
		return res
	}
	res.IsDir = true

	// Concurrency-safe writability probe using unique temp file
	probeFile, err := os.CreateTemp(clean, ".vibarr_probe_*")
	if err != nil {
		res.Status = "error"
		if errors.Is(err, fs.ErrPermission) {
			res.Message = permissionMessage("write to this folder")
		} else {
			res.Message = fmt.Sprintf("Directory is not writable by Vibarr: %v", err)
		}
		return res
	}
	probeName := probeFile.Name()
	_, wErr := probeFile.WriteString("ok")
	cErr := probeFile.Close()
	_ = os.Remove(probeName)
	if wErr != nil || cErr != nil {
		res.Status = "error"
		res.Message = fmt.Sprintf("Directory write probe failed: %v", errors.Join(wErr, cErr))
		return res
	}
	res.Writable = true

	if freeGB, err := freeSpaceGB(clean); err == nil {
		res.FreeDiskGB = freeGB
	}
	if totalGB, err := totalSpaceGB(clean); err == nil {
		res.TotalDiskGB = totalGB
	}

	// Concurrency-safe hardlink check against pairWith (e.g. staging_dir <-> media_dir)
	pair := strings.TrimSpace(pairWith)
	if pair != "" {
		pairClean := filepath.Clean(expandLeadingTilde(pair))
		if filepath.IsAbs(pairClean) {
			if pInfo, pErr := os.Stat(pairClean); pErr == nil && pInfo.IsDir() {
				if srcFile, sErr := os.CreateTemp(clean, ".vibarr_hl_src_*"); sErr == nil {
					srcPath := srcFile.Name()
					_, _ = srcFile.WriteString("hl")
					_ = srcFile.Close()
					dstPath := filepath.Join(pairClean, ".vibarr_hl_dst_"+filepath.Base(srcPath))
					linkErr := os.Link(srcPath, dstPath)
					_ = os.Remove(srcPath)
					_ = os.Remove(dstPath)

					ok := linkErr == nil
					res.HardlinkOK = &ok
					switch {
					case ok:
						res.HardlinkMessage = "Instant zero-copy hardlinks verified with paired folder."
					case fserr.IsCrossDevice(linkErr):
						res.HardlinkMessage = "Different filesystem from paired folder — imports will copy instead of instant hardlink."
					case errors.Is(linkErr, syscall.EPERM) || fserr.IsUnsupported(linkErr):
						res.HardlinkMessage = "Filesystem does not support hardlinks (e.g. SMB/exFAT/FUSE) — imports will fall back to safe copy."
					case errors.Is(linkErr, syscall.EACCES):
						res.HardlinkMessage = "Permission denied creating hardlink in paired folder — check folder ownership/permissions."
					default:
						res.HardlinkMessage = fmt.Sprintf("Hardlink check failed (%v) — imports will fall back to safe copy.", linkErr)
					}
				}
			}
		}
	}

	res.Valid = true
	if res.HardlinkOK != nil && !*res.HardlinkOK {
		res.Status = "warn"
		res.Message = fmt.Sprintf("Writable (%.1f GB free) — %s", res.FreeDiskGB, res.HardlinkMessage)
		return res
	}
	res.Status = "ok"
	if res.HardlinkOK != nil && *res.HardlinkOK {
		res.Message = fmt.Sprintf("Verified writable · %.1f GB free · Atomic hardlinks OK", res.FreeDiskGB)
	} else {
		res.Message = fmt.Sprintf("Verified writable · %.1f GB free", res.FreeDiskGB)
	}
	return res
}

// FreeSpaceGB returns available free disk space in GiB for path.
func FreeSpaceGB(path string) (float64, error) {
	return freeSpaceGB(path)
}

// BrowseDirs lists subdirectories inside rawPath for the UI folder picker.
func BrowseDirs(rawPath string) BrowseResult {
	roots := discoverQuickRoots()
	target := strings.TrimSpace(rawPath)
	if target == "" {
		if home, err := os.UserHomeDir(); err == nil {
			target = home
		} else {
			target = string(os.PathSeparator)
		}
	}
	target = filepath.Clean(expandLeadingTilde(target))
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		// Walk up until we find an existing ancestor so the picker always opens cleanly.
		for {
			parent := filepath.Dir(target)
			if parent == target {
				break
			}
			target = parent
			if info, err := os.Stat(target); err == nil && info.IsDir() {
				break
			}
		}
	}

	parent := filepath.Dir(target)
	if parent == target {
		parent = ""
	}
	out := BrowseResult{
		Current: target,
		Parent:  parent,
		Roots:   roots,
		Dirs:    []DirEntry{},
	}

	entries, err := os.ReadDir(target)
	if err != nil {
		out.Error = fmt.Sprintf("Cannot list directory: %v", err)
		return out
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		isDir := e.IsDir()
		if !isDir && e.Type()&os.ModeSymlink != 0 {
			if info, serr := os.Stat(filepath.Join(target, name)); serr == nil && info.IsDir() {
				isDir = true
			}
		}
		if isDir {
			out.Dirs = append(out.Dirs, DirEntry{
				Name: name,
				Path: filepath.Join(target, name),
			})
		}
	}
	sort.Slice(out.Dirs, func(i, j int) bool {
		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
	})
	return out
}

func discoverQuickRoots() []DirEntry {
	candidates := []DirEntry{}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, DirEntry{Name: "Home", Path: home})
	}
	for _, c := range []DirEntry{
		{Name: "/data", Path: "/data"},
		{Name: "Volumes", Path: "/Volumes"},
		{Name: "/mnt", Path: "/mnt"},
		{Name: "/media", Path: "/media"},
		{Name: "Root (/)", Path: "/"},
	} {
		if info, err := os.Stat(c.Path); err == nil && info.IsDir() {
			candidates = append(candidates, c)
		}
	}
	return candidates
}

// TotalSpaceGB returns the total size in GiB of the volume holding path.
func TotalSpaceGB(path string) (float64, error) {
	return totalSpaceGB(path)
}

// FreeBytes returns the available free disk space in bytes for path.
func FreeBytes(path string) (uint64, error) {
	return freeBytes(path)
}

// DirWritable reports whether the current process may create entries inside dir.
func DirWritable(dir string) bool {
	return dirWritable(dir)
}

// ExpandHome expands a leading "~" to the current user's home directory.
func ExpandHome(p string) string {
	return expandLeadingTilde(p)
}

// runAsLabel is the "uid:gid" Vibarr runs as, or "" where that does not apply (Windows).
func runAsLabel() string {
	if os.Getuid() < 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
}

func permissionMessage(action string) string {
	who := "Vibarr"
	if id := runAsLabel(); id != "" {
		who = "Vibarr (running as user " + id + ")"
	}
	return who + " is not allowed to " + action + ". Give that user write access to the folder on your server, or in Docker set PUID and PGID to the folder's owner."
}
