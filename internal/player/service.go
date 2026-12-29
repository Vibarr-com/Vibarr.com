package player

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vibarr/vibarr/internal/subtext"
)

type MediaFile struct {
	Name        string   `json:"name"`
	RootID      string   `json:"root_id,omitempty"`
	RelPath     string   `json:"rel_path"`
	SizeBytes   int64    `json:"size_bytes"`
	Ext         string   `json:"ext"`
	Subtitles   []string `json:"subtitles"`
	TitleID     int64    `json:"title_id,omitempty"`
	MediaType   string   `json:"media_type,omitempty"` // movie | tv | other
	Title       string   `json:"title,omitempty"`
	Year        int      `json:"year,omitempty"`
	PosterURL   string   `json:"poster_url,omitempty"`
	Overview    string   `json:"overview,omitempty"`
	Season      int      `json:"season,omitempty"`
	Episode     int      `json:"episode,omitempty"`
	EpisodeName string   `json:"episode_name,omitempty"`
	Variant     string   `json:"variant,omitempty"`
	IsSample    bool     `json:"is_sample,omitempty"`
	PositionS   float64  `json:"position_s,omitempty"`
	DurationS   float64  `json:"duration_s,omitempty"`
	Completed   bool     `json:"completed,omitempty"`
}

var videoExts = map[string]bool{
	".mp4": true, ".m4v": true, ".webm": true, ".mkv": true, ".mov": true, ".avi": true,
}

// IsVideoExt reports whether a file extension (e.g. ".mkv") is a supported playable video format.
func IsVideoExt(ext string) bool {
	return videoExts[strings.ToLower(strings.TrimSpace(ext))]
}

// VideoContentType returns a canonical MIME type for supported video extensions so streaming
// does not depend on host /etc/mime.types files in minimal containers.
func VideoContentType(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mkv":
		return "video/x-matroska"
	case ".avi":
		return "video/x-msvideo"
	default:
		return ""
	}
}

var subExts = map[string]bool{
	".vtt": true, ".srt": true,
}

// IsTrashPath reports whether relPath targets Vibarr's internal recycle bin folder (.vibarr-trash).
func IsTrashPath(relPath string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(relPath), "/") {
		if strings.EqualFold(strings.TrimSpace(seg), ".vibarr-trash") {
			return true
		}
	}
	return false
}

// ErrUnsafePath indicates a path structurally violates media root confinement (traversal, NUL byte,
// internal recycle bin, or symlink escape), as distinct from transient OS/NAS I/O failures.
var ErrUnsafePath = errors.New("unsafe media path")

// SafeResolve confines relPath strictly inside rootDir (prevents path traversal and symlink escape).
func SafeResolve(rootDir, relPath string) (string, error) {
	if strings.TrimSpace(rootDir) == "" {
		return "", errors.New("media_dir is not configured")
	}
	if IsTrashPath(relPath) {
		return "", fmt.Errorf("%w: path references internal recycle bin", ErrUnsafePath)
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", err
	}
	realRoot := absRoot
	if eval, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = eval
	}
	if strings.ContainsRune(relPath, '\x00') {
		return "", fmt.Errorf("%w: invalid path", ErrUnsafePath)
	}
	cleanRel := filepath.Clean(strings.TrimPrefix(filepath.FromSlash(relPath), string(os.PathSeparator)))
	full := filepath.Join(realRoot, cleanRel)
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if !IsContained(realRoot, absFull) {
		return "", fmt.Errorf("%w: path escapes configured media root", ErrUnsafePath)
	}
	// Resolve symlinks on existing targets, or walk up to the nearest existing ancestor,
	// to block symlink escapes for both existing and not-yet-created paths.
	if evalFull, err := filepath.EvalSymlinks(absFull); err == nil {
		if !IsContained(realRoot, evalFull) {
			return "", fmt.Errorf("%w: symlink target escapes configured media root", ErrUnsafePath)
		}
		if relEval, rerr := filepath.Rel(realRoot, evalFull); rerr == nil && IsTrashPath(relEval) {
			return "", fmt.Errorf("%w: symlink target references internal recycle bin", ErrUnsafePath)
		}
		return evalFull, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	cur := absFull
	var trailing []string
	for {
		if fi, lerr := os.Lstat(cur); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: dangling symlink cannot be safely resolved", ErrUnsafePath)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		trailing = append(trailing, filepath.Base(cur))
		cur = parent
		evalAnc, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if !IsContained(realRoot, evalAnc) {
				return "", fmt.Errorf("%w: symlink ancestor escapes configured media root", ErrUnsafePath)
			}
			resolved := evalAnc
			for i := len(trailing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, trailing[i])
			}
			if !IsContained(realRoot, resolved) {
				return "", fmt.Errorf("%w: path escapes configured media root", ErrUnsafePath)
			}
			if relRes, rerr := filepath.Rel(realRoot, resolved); rerr == nil && IsTrashPath(relRes) {
				return "", fmt.Errorf("%w: symlink ancestor references internal recycle bin", ErrUnsafePath)
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if cur == realRoot {
			break
		}
	}
	return absFull, nil
}

// IsContained verifies target lies strictly within (or equals) root via filepath.Rel.
func IsContained(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	if strings.HasPrefix(filepath.ToSlash(rel), "../") {
		return false
	}
	return true
}

// IsSkippedDir reports whether a folder name should be skipped during library browsing and scanning.
func IsSkippedDir(name string) bool {
	return isSkippedPlayerDir(name)
}

// isSkippedPlayerDir skips hidden folders, NAS recycle/thumbnail directories, and sample/extra folders
// during Web Player library scanning so recycled or bonus clips don't pollute playback lists.
func isSkippedPlayerDir(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "#recycle", "@recycle", "$recycle.bin", "system volume information", "lost+found",
		"sample", "samples", "extra", "extras", "featurette", "featurettes", "trailer", "trailers",
		"behind the scenes", "deleted scenes", "interviews", "bonus", "bdmv", "certificate":
		return true
	default:
		return false
	}
}

func isSubFolderName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "subs" || low == "subtitles" || low == "sub"
}

// IsWorkFile reports whether name is a temporary or backup file left by a conversion in progress.
// Such files are never listed or served.
func IsWorkFile(name string) bool {
	return strings.Contains(name, ".vibarr.tmp.") || strings.HasSuffix(name, ".vibarr.bak")
}

// ScanLibrary lists playable video files inside rootDir along with matching subtitle tracks.
func ScanLibrary(rootDir string, limit int) ([]MediaFile, error) {
	return ScanLibraryAllowed(rootDir, limit, nil)
}

// ScanLibraryAllowed is ScanLibrary restricted to the videos for which allow returns true. The
// limit counts only allowed videos, so a restricted viewer is never shown an empty library just
// because the files they may watch sort after the first limit files. A nil allow lists everything.
// Passing limit < 0 disables the file cap (used for paginated catalog discovery).
func ScanLibraryAllowed(rootDir string, limit int, allow func(relPath string) bool) ([]MediaFile, error) {
	files, _, err := ScanLibraryChecked(rootDir, limit, allow)
	return files, err
}

// ScanLibraryChecked behaves like ScanLibraryAllowed and additionally reports whether the root
// directory was accessible and walked completely without I/O errors (complete == true).
func ScanLibraryChecked(rootDir string, limit int, allow func(relPath string) bool) ([]MediaFile, bool, error) {
	if limit == 0 {
		limit = 200
	}
	uncapped := limit < 0
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, false, err
	}
	// Resolve symlinks on media_dir itself so WalkDir descends into symlinked library mounts.
	if resolved, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
		absRoot = resolved
	}
	info, err := os.Stat(absRoot)
	if err != nil || !info.IsDir() {
		return []MediaFile{}, false, nil
	}

	subsByDir := map[string][]string{}
	videosPerDir := map[string][]string{}
	videos := []MediaFile{}
	var lastVideoDir string
	complete := true

	_ = filepath.WalkDir(absRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			complete = false
			return nil
		}
		if d.IsDir() {
			if p != absRoot && isSkippedPlayerDir(d.Name()) {
				return filepath.SkipDir
			}
			if !uncapped && len(videos) >= limit {
				if p == lastVideoDir {
					return nil
				}
				if filepath.Dir(p) == lastVideoDir {
					if isSubFolderName(d.Name()) {
						return nil
					}
					// Skip non-subtitle child directories without aborting remaining sibling files in lastVideoDir.
					return filepath.SkipDir
				}
				return filepath.SkipAll
			}
			return nil
		}
		if !uncapped && len(videos) >= limit {
			dir := filepath.Dir(p)
			if dir != lastVideoDir && !(filepath.Dir(dir) == lastVideoDir && isSubFolderName(filepath.Base(dir))) {
				return filepath.SkipAll
			}
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || IsWorkFile(name) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if subExts[ext] {
			dir := filepath.Dir(p)
			subsByDir[dir] = append(subsByDir[dir], rel)
			// Also associate sidecars inside standard Subs/ or Subtitles/ subfolders with their parent media directory.
			if dir != absRoot && isSubFolderName(filepath.Base(dir)) {
				parentDir := filepath.Dir(dir)
				subsByDir[parentDir] = append(subsByDir[parentDir], rel)
			}
			return nil
		}
		if videoExts[ext] {
			// Count every real video in the folder (even past the listing cap) so generic sidecar
			// subtitle matching stays 100% consistent with SidecarSubtitles at the cap boundary.
			videosPerDir[filepath.Dir(p)] = append(videosPerDir[filepath.Dir(p)], name)
			if !uncapped && len(videos) >= limit {
				return nil
			}
			if allow != nil && !allow(rel) {
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil && !errors.Is(ierr, os.ErrNotExist) {
				complete = false
			}
			var sz int64
			if fi != nil {
				sz = fi.Size()
			}
			videos = append(videos, MediaFile{
				Name:      d.Name(),
				RelPath:   rel,
				SizeBytes: sz,
				Ext:       strings.TrimPrefix(ext, "."),
				Subtitles: []string{},
			})
			lastVideoDir = filepath.Dir(p)
		}
		return nil
	})

	for i := range videos {
		dir := filepath.Dir(filepath.Join(absRoot, filepath.FromSlash(videos[i].RelPath)))
		subs := subsByDir[dir]
		sort.Strings(subs)
		videos[i].Subtitles = matchSubtitlesForVideo(videos[i].Name, subs, videosPerDir[dir])
	}
	sort.Slice(videos, func(i, j int) bool { return strings.ToLower(videos[i].Name) < strings.ToLower(videos[j].Name) })
	return videos, complete, nil
}

func subStemMatchesVideo(subStem, vidStem string) bool {
	return subStem == vidStem || strings.HasPrefix(subStem, vidStem+".") || strings.HasPrefix(subStem, vidStem+"_") || strings.HasPrefix(subStem, vidStem+"-") || strings.HasPrefix(subStem, vidStem+" ")
}

func videoStem(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
}

// matchSubtitlesForVideo picks the sidecars of videoName; dirVideos names every video in its folder.
func matchSubtitlesForVideo(videoName string, subs []string, dirVideos []string) []string {
	if len(subs) == 0 {
		return []string{}
	}
	vidStem := videoStem(videoName)
	var matched []string
	for _, subRel := range subs {
		subName := strings.ToLower(filepath.Base(subRel))
		subStem := strings.TrimSuffix(subName, filepath.Ext(subName))
		if !subStemMatchesVideo(subStem, vidStem) {
			continue
		}
		// A sidecar named after a longer-named video in the folder belongs to that video.
		other := false
		for _, v := range dirVideos {
			if o := videoStem(v); len(o) > len(vidStem) && subStemMatchesVideo(subStem, o) {
				other = true
				break
			}
		}
		if !other {
			matched = append(matched, subRel)
		}
	}
	// In single-video movie folders, also attach generically named sidecars like English.srt.
	if len(matched) == 0 && len(dirVideos) == 1 {
		matched = append([]string(nil), subs...)
	}
	if matched == nil {
		return []string{}
	}
	return matched
}

// SidecarSubtitles discovers sidecar subtitle tracks matching relPath inside rootDir without
// scanning the rest of the library.
func SidecarSubtitles(rootDir, relPath string) []string {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return []string{}
	}
	if resolved, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
		absRoot = resolved
	}
	full, err := SafeResolve(absRoot, relPath)
	if err != nil {
		return []string{}
	}
	dir := filepath.Dir(full)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{}
	}
	var subs []string
	var dirVideos []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || IsWorkFile(name) {
			continue
		}
		if e.IsDir() {
			if isSubFolderName(name) {
				subDir := filepath.Join(dir, name)
				if realSub, rerr := filepath.EvalSymlinks(subDir); rerr != nil || !IsContained(absRoot, realSub) {
					continue
				}
				subEntries, serr := os.ReadDir(subDir)
				if serr != nil {
					continue
				}
				for _, se := range subEntries {
					if se.IsDir() {
						continue
					}
					sn := se.Name()
					if strings.HasPrefix(sn, ".") || IsWorkFile(sn) {
						continue
					}
					if !subExts[strings.ToLower(filepath.Ext(sn))] {
						continue
					}
					subFile := filepath.Join(subDir, sn)
					if se.Type()&os.ModeSymlink != 0 {
						if realFile, rerr := filepath.EvalSymlinks(subFile); rerr != nil || !IsContained(absRoot, realFile) {
							continue
						}
					}
					if rel, rerr := filepath.Rel(absRoot, subFile); rerr == nil {
						subs = append(subs, filepath.ToSlash(rel))
					}
				}
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if videoExts[ext] {
			dirVideos = append(dirVideos, name)
		} else if subExts[ext] {
			if rel, rerr := filepath.Rel(absRoot, filepath.Join(dir, name)); rerr == nil {
				subs = append(subs, filepath.ToSlash(rel))
			}
		}
	}
	sort.Strings(subs)
	return matchSubtitlesForVideo(filepath.Base(full), subs, dirVideos)
}

// DecodeSubtitleText converts raw subtitle bytes to clean UTF-8 (BOMs, UTF-16 and Windows-1252 are handled).
func DecodeSubtitleText(raw []byte) string { return subtext.DecodeSubtitleText(raw) }

// RenderVTT converts .srt or .vtt text to WebVTT and shifts every cue timestamp by offsetMs.
func RenderVTT(raw string, offsetMs int64) string { return subtext.RenderVTT(raw, offsetMs) }
