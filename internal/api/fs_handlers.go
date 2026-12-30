package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

// Server folder browser used by the "Browse…" path picker in the web UI.
// Both routes are owner-only (registered with handleOwner) because they expose
// the host directory tree.

const fsBrowseMaxEntries = 2000

type fsLink struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

type fsEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type fsBrowseResponse struct {
	CurrentPath string    `json:"current_path"`
	ParentPath  string    `json:"parent_path"`
	Breadcrumbs []fsLink  `json:"breadcrumbs"`
	QuickRoots  []fsLink  `json:"quick_roots"`
	Entries     []fsEntry `json:"entries"`
	Writable    bool      `json:"writable"`
	FreeBytes   *uint64   `json:"free_bytes,omitempty"`
	Truncated   bool      `json:"truncated,omitempty"`
	Error       string    `json:"error,omitempty"`
}

// fsOSRoot returns "/" on Unix and the system drive root (e.g. "C:\") on Windows.
func fsOSRoot() string {
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(os.Getenv("SystemDrive") + `\`)
		if vol == "" {
			if home, err := os.UserHomeDir(); err == nil {
				vol = filepath.VolumeName(home)
			}
		}
		if vol == "" {
			vol = "C:"
		}
		return vol + `\`
	}
	return "/"
}

func fsIsDir(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// fsDrives lists the drive roots of a Windows PC, network drives apart. Tests replace it.
var fsDrives = listDrives

// fsPseudoDirs are kernel/virtual trees that are never useful as media folders.
var fsPseudoDirs = map[string]bool{"/proc": true, "/sys": true, "/dev": true}

// resolveBrowseTarget picks the directory to list: the requested path (or its
// nearest existing ancestor), then media_dir, the user's home, then the OS root.
func resolveBrowseTarget(requested, mediaDir string) string {
	req := strings.TrimSpace(requested)
	if req != "" {
		req = diagnostics.ExpandHome(req)
		if !filepath.IsAbs(req) && mediaDir != "" {
			req = filepath.Join(mediaDir, req)
		}
		if filepath.IsAbs(req) {
			cand := filepath.Clean(req)
			for {
				if fsIsDir(cand) && !fsPseudoDirs[cand] {
					return cand
				}
				parent := filepath.Dir(cand)
				if parent == cand {
					break
				}
				cand = parent
			}
		}
	}
	if fsIsDir(mediaDir) {
		return filepath.Clean(mediaDir)
	}
	if home, err := os.UserHomeDir(); err == nil && fsIsDir(home) {
		return filepath.Clean(home)
	}
	return fsOSRoot()
}

// fsBreadcrumbs splits an absolute path into clickable segments.
func fsBreadcrumbs(p string) []fsLink {
	vol := filepath.VolumeName(p)
	root := vol + string(filepath.Separator)
	rootLabel := root
	if vol == "" {
		rootLabel = "/"
	}
	crumbs := []fsLink{{Label: rootLabel, Path: root}}
	rest := strings.TrimPrefix(p[len(vol):], string(filepath.Separator))
	if rest == "" {
		return crumbs
	}
	acc := root
	for _, seg := range strings.Split(rest, string(filepath.Separator)) {
		if seg == "" {
			continue
		}
		acc = filepath.Join(acc, seg)
		crumbs = append(crumbs, fsLink{Label: seg, Path: acc})
	}
	return crumbs
}

func (s *Server) fsQuickRoots(mediaDir, downloadsDir string) []fsLink {
	out := []fsLink{}
	seen := map[string]bool{}
	add := func(label, p string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		if seen[p] || !fsIsDir(p) {
			return
		}
		seen[p] = true
		out = append(out, fsLink{Label: label, Path: p})
	}
	add("Media Library", mediaDir)
	add("Downloads", downloadsDir)
	if home, err := os.UserHomeDir(); err == nil {
		add("Home", home)
	}
	root := fsOSRoot()
	add(root, root)
	local, network := fsDrives()
	for _, d := range local {
		add(d, d)
	}
	// A network drive that is offline can hold a folder check for many seconds, so these go in unchecked.
	for _, d := range network {
		if !seen[d] {
			seen[d] = true
			out = append(out, fsLink{Label: d, Path: d})
		}
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{"/Volumes", "/mnt", "/media", "/data", "/downloads", "/srv"} {
			add(p, p)
		}
	}
	return out
}

func (s *Server) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mediaDir := strings.TrimSpace(s.configuredMediaDirCtx(ctx))
	downloadsDir := strings.TrimSpace(s.configuredStagingDirCtx(ctx))

	target := resolveBrowseTarget(r.URL.Query().Get("path"), mediaDir)
	parent := filepath.Dir(target)
	if parent == target {
		parent = ""
	}
	resp := fsBrowseResponse{
		CurrentPath: target,
		ParentPath:  parent,
		Breadcrumbs: fsBreadcrumbs(target),
		QuickRoots:  s.fsQuickRoots(mediaDir, downloadsDir),
		Entries:     []fsEntry{},
		Writable:    diagnostics.DirWritable(target),
	}
	if fb, err := diagnostics.FreeBytes(target); err == nil {
		resp.FreeBytes = &fb
	}

	dirents, err := os.ReadDir(target)
	if err != nil && len(dirents) == 0 {
		if errors.Is(err, fs.ErrPermission) {
			resp.Error = "Permission denied: Vibarr cannot read this folder."
		} else {
			resp.Error = "Cannot list this folder."
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	for _, de := range dirents {
		name := de.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") {
			continue
		}
		full := filepath.Join(target, name)
		if fsPseudoDirs[full] {
			continue
		}
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			isDir = fsIsDir(full) // follow symlinked folders, skip broken links
		}
		if !isDir {
			continue
		}
		if len(resp.Entries) >= fsBrowseMaxEntries {
			resp.Truncated = true
			break
		}
		resp.Entries = append(resp.Entries, fsEntry{Name: name, Path: full, Writable: diagnostics.DirWritable(full)})
	}
	sort.SliceStable(resp.Entries, func(i, j int) bool {
		return strings.ToLower(resp.Entries[i].Name) < strings.ToLower(resp.Entries[j].Name)
	})
	writeJSON(w, http.StatusOK, resp)
}

// validFolderName accepts a single, clean path segment.
func validFolderName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	// The folder list hides names that start with "." or "$", so creating one would make it vanish.
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") {
		return false
	}
	if runtime.GOOS == "windows" && strings.ContainsAny(name, `<>:"|?*`) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return filepath.Base(name) == name
}

func (s *Server) handleMkdirFS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	name := strings.TrimSpace(body.Name)
	if !validFolderName(name) {
		writeError(w, http.StatusBadRequest, "folder name must be a single name that does not start with '.' or '$' and has no slashes, '..' or control characters")
		return
	}
	parent := diagnostics.ExpandHome(strings.TrimSpace(body.Parent))
	if parent == "" || !filepath.IsAbs(parent) {
		writeError(w, http.StatusBadRequest, "parent must be an absolute folder path")
		return
	}
	parent = filepath.Clean(parent)
	if !fsIsDir(parent) {
		writeError(w, http.StatusBadRequest, "parent folder does not exist")
		return
	}
	target := filepath.Join(parent, name)
	if filepath.Dir(target) != parent {
		writeError(w, http.StatusBadRequest, "invalid folder name")
		return
	}
	if err := os.Mkdir(target, 0o775); err != nil {
		switch {
		case errors.Is(err, fs.ErrExist):
			writeError(w, http.StatusConflict, "a file or folder with that name already exists")
		case errors.Is(err, fs.ErrPermission):
			writeError(w, http.StatusForbidden, "permission denied creating folder")
		default:
			writeError(w, http.StatusInternalServerError, "failed to create folder")
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": target, "created": true})
}

// handleFolderSuggestions offers library and download folders that exist where Vibarr runs: inside a
// container only folders on drives mapped in from the host.
func (s *Server) handleFolderSuggestions(w http.ResponseWriter, r *http.Request) {
	configDir := ""
	if s.cfg != nil {
		configDir = s.cfg.ConfigDir
	}
	writeJSON(w, http.StatusOK, diagnostics.SuggestFolders(configDir, config.DefaultMediaDir(), config.DefaultStagingDir()))
}
