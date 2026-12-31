// Package photos scans configured photo library folders, validates image headers,
// builds album summaries, and provides deterministic shuffling.
package photos

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	mathrand "math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

const DefaultMaxFiles = 20000

var photoExts = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".heic": "image/heic",
}

// allowedAnyTopDirs are the only top-level subdirectories scanned inside "any" library roots
// so movie/TV artwork (poster.jpg, fanart.jpg) never leaks into the photo library.
var allowedAnyTopDirs = map[string]bool{
	"photos":      true,
	"pictures":    true,
	"gifs":        true,
	"home photos": true,
}

// IsPhotoExt reports whether ext (e.g. ".jpg") is a supported raster image or GIF extension.
// SVG is intentionally excluded.
func IsPhotoExt(ext string) bool {
	_, ok := photoExts[strings.ToLower(strings.TrimSpace(ext))]
	return ok
}

// IsGIFExt reports whether ext is ".gif".
func IsGIFExt(ext string) bool {
	return strings.ToLower(strings.TrimSpace(ext)) == ".gif"
}

// PhotoContentType returns the canonical MIME type for a supported photo extension.
func PhotoContentType(ext string) string {
	return photoExts[strings.ToLower(strings.TrimSpace(ext))]
}

// SniffSafeImage verifies that header starts with the expected magic bytes for ext.
func SniffSafeImage(header []byte, ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".jpg", ".jpeg":
		return len(header) >= 3 && header[0] == 0xFF && header[1] == 0xD8 && header[2] == 0xFF
	case ".png":
		return len(header) >= 8 && bytes.Equal(header[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case ".gif":
		return len(header) >= 6 && (bytes.Equal(header[:6], []byte("GIF87a")) || bytes.Equal(header[:6], []byte("GIF89a")))
	case ".webp":
		return len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP"))
	case ".bmp":
		return len(header) >= 2 && header[0] == 'B' && header[1] == 'M'
	case ".avif", ".heic":
		return len(header) >= 12 && bytes.Equal(header[4:8], []byte("ftyp"))
	default:
		return false
	}
}

// RootSpec describes a library root eligible for photo scanning.
type RootSpec struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	MediaKind string `json:"media_kind"`
}

// PhotoItem represents one scanned photo or GIF inside a library root.
type PhotoItem struct {
	ID        string `json:"id"`
	RootID    string `json:"root_id"`
	RootLabel string `json:"root_label"`
	RelPath   string `json:"rel_path"`
	Name      string `json:"name"`
	Album     string `json:"album"`
	AlbumPath string `json:"album_path"`
	AlbumName string `json:"album_name"`
	Ext       string `json:"ext"`
	Kind      string `json:"kind"` // "photo" or "gif"
	SizeBytes int64  `json:"size_bytes"`
	ModUnix   int64  `json:"mod_unix"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	URL       string `json:"url,omitempty"`
}

// AlbumSummary aggregates photos and GIFs in one directory within a root.
type AlbumSummary struct {
	Key        string     `json:"key"`
	RootID     string     `json:"root_id"`
	RootLabel  string     `json:"root_label"`
	Album      string     `json:"album"`
	AlbumPath  string     `json:"album_path"`
	Name       string     `json:"name"`
	Count      int        `json:"count"`
	PhotoCount int        `json:"photo_count"`
	GIFCount   int        `json:"gif_count"`
	LatestUnix int64      `json:"latest_unix"`
	Cover      *PhotoItem `json:"cover,omitempty"`
}

func isSkippedPhotoDir(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "#recycle", "@recycle", "$recycle.bin", "system volume information", "lost+found":
		return true
	default:
		return false
	}
}

// IsAllowedRelPathInRoot reports whether relPath is permitted inside a root of mediaKind.
func IsAllowedRelPathInRoot(mediaKind, relPath string) bool {
	if strings.TrimSpace(relPath) == "" || strings.ContainsRune(relPath, '\x00') || strings.ContainsRune(relPath, '\\') {
		return false
	}
	if strings.HasPrefix(relPath, "/") {
		return false
	}
	if player.IsTrashPath(relPath) {
		return false
	}
	segs := strings.Split(relPath, "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
		if i < len(segs)-1 && isSkippedPhotoDir(seg) {
			return false
		}
	}
	if player.IsWorkFile(segs[len(segs)-1]) {
		return false
	}

	switch strings.ToLower(strings.TrimSpace(mediaKind)) {
	case library.KindPhotos:
		return true
	case "", library.KindAny:
		return len(segs) >= 2 && allowedAnyTopDirs[strings.ToLower(segs[0])]
	default:
		return false
	}
}

func makeItemID(rootID, relPath string) string {
	sum := sha256.Sum256([]byte(rootID + "\x00" + relPath))
	return hex.EncodeToString(sum[:12])
}

func inspectPhotoFile(fullPath, ext string) (ok bool, width, height int) {
	f, err := os.Open(fullPath)
	if err != nil {
		return false, 0, 0
	}
	defer f.Close()

	var hdr [512]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, 0, 0
	}
	if !SniffSafeImage(hdr[:n], ext) {
		return false, 0, 0
	}

	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif":
		cfg, _, decErr := image.DecodeConfig(io.MultiReader(bytes.NewReader(hdr[:n]), f))
		if decErr == nil && cfg.Width > 0 && cfg.Height > 0 {
			width, height = cfg.Width, cfg.Height
		}
	}
	return true, width, height
}

// ScanRoots walks all eligible roots and returns discovered photos/GIFs, album summaries,
// and whether the scan stopped early after reaching maxFiles.
func ScanRoots(ctx context.Context, roots []RootSpec, maxFiles int) ([]PhotoItem, []AlbumSummary, bool, error) {
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	items := []PhotoItem{}
	truncated := false
	type albumKey struct {
		rootID string
		album  string
	}
	type scanStart struct {
		dir    string
		prefix string
	}
	albumMap := map[albumKey]*AlbumSummary{}

	for _, root := range roots {
		if truncated {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, false, err
		}
		kind := strings.ToLower(strings.TrimSpace(root.MediaKind))
		if kind == "" {
			kind = library.KindAny
		}
		if kind != library.KindPhotos && kind != library.KindAny {
			continue
		}
		if strings.TrimSpace(root.Path) == "" {
			continue
		}
		absRoot, err := filepath.Abs(root.Path)
		if err != nil {
			continue
		}
		realRoot := absRoot
		if eval, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
			realRoot = eval
		}
		info, err := os.Stat(realRoot)
		if err != nil || !info.IsDir() {
			continue
		}

		var starts []scanStart
		if kind == library.KindPhotos {
			starts = []scanStart{{dir: realRoot}}
		} else {
			entries, rerr := os.ReadDir(realRoot)
			if rerr != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				if !allowedAnyTopDirs[strings.ToLower(name)] {
					continue
				}
				sub := filepath.Join(realRoot, name)
				realSub, serr := filepath.EvalSymlinks(sub)
				if serr != nil || !player.IsContained(realRoot, realSub) {
					continue
				}
				sfi, sterr := os.Stat(realSub)
				if sterr != nil || !sfi.IsDir() {
					continue
				}
				starts = append(starts, scanStart{dir: realSub, prefix: name})
			}
		}

		rootLabel := strings.TrimSpace(root.Label)
		if rootLabel == "" {
			rootLabel = filepath.Base(realRoot)
		}

		for _, start := range starts {
			if truncated {
				break
			}
			walkErr := filepath.WalkDir(start.dir, func(p string, d fs.DirEntry, werr error) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if werr != nil {
					return nil
				}
				name := d.Name()
				if d.IsDir() {
					if p != start.dir && isSkippedPhotoDir(name) {
						return filepath.SkipDir
					}
					return nil
				}
				if strings.HasPrefix(name, ".") || player.IsWorkFile(name) {
					return nil
				}
				ext := strings.ToLower(filepath.Ext(name))
				if !IsPhotoExt(ext) {
					return nil
				}
				targetPath := p
				var fi fs.FileInfo
				if d.Type()&os.ModeSymlink != 0 {
					realP, rerr := filepath.EvalSymlinks(p)
					if rerr != nil || !player.IsContained(realRoot, realP) {
						return nil
					}
					sfi, serr := os.Stat(realP)
					if serr != nil || !sfi.Mode().IsRegular() {
						return nil
					}
					targetPath = realP
					fi = sfi
				} else {
					var ierr error
					fi, ierr = d.Info()
					if ierr != nil || !fi.Mode().IsRegular() {
						return nil
					}
				}

				relOS, err := filepath.Rel(start.dir, p)
				if err != nil {
					return nil
				}
				rel := filepath.ToSlash(relOS)
				if start.prefix != "" {
					rel = path.Join(start.prefix, rel)
				}
				if !IsAllowedRelPathInRoot(kind, rel) {
					return nil
				}
				realRelOS, rerr := filepath.Rel(realRoot, targetPath)
				if rerr != nil || !IsAllowedRelPathInRoot(kind, filepath.ToSlash(realRelOS)) {
					return nil
				}

				ok, width, height := inspectPhotoFile(targetPath, ext)
				if !ok {
					return nil
				}
				if len(items) >= maxFiles {
					truncated = true
					return filepath.SkipAll
				}

				dir := path.Dir(rel)
				album := dir
				albumName := path.Base(dir)
				if dir == "." || dir == "" {
					album = ""
					albumName = rootLabel
				}
				itemKind := "photo"
				if IsGIFExt(ext) {
					itemKind = "gif"
				}
				it := PhotoItem{
					ID:        makeItemID(root.ID, rel),
					RootID:    root.ID,
					RootLabel: rootLabel,
					RelPath:   rel,
					Name:      name,
					Album:     album,
					AlbumPath: album,
					AlbumName: albumName,
					Ext:       strings.TrimPrefix(ext, "."),
					Kind:      itemKind,
					SizeBytes: fi.Size(),
					ModUnix:   fi.ModTime().Unix(),
					Width:     width,
					Height:    height,
				}
				items = append(items, it)

				ak := albumKey{rootID: root.ID, album: album}
				as := albumMap[ak]
				if as == nil {
					as = &AlbumSummary{
						Key:       root.ID + ":" + album,
						RootID:    root.ID,
						RootLabel: rootLabel,
						Album:     album,
						AlbumPath: album,
						Name:      albumName,
					}
					albumMap[ak] = as
				}
				as.Count++
				if itemKind == "gif" {
					as.GIFCount++
				} else {
					as.PhotoCount++
				}
				if as.Cover == nil || it.ModUnix > as.LatestUnix || (it.ModUnix == as.LatestUnix && it.RelPath < as.Cover.RelPath) {
					cp := it
					as.Cover = &cp
					as.LatestUnix = it.ModUnix
				}
				return nil
			})
			if walkErr != nil && walkErr != filepath.SkipAll {
				return nil, nil, false, walkErr
			}
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].ModUnix != items[j].ModUnix {
			return items[i].ModUnix > items[j].ModUnix
		}
		if items[i].RootID != items[j].RootID {
			return items[i].RootID < items[j].RootID
		}
		return items[i].RelPath < items[j].RelPath
	})

	albums := make([]AlbumSummary, 0, len(albumMap))
	for _, as := range albumMap {
		albums = append(albums, *as)
	}
	sort.Slice(albums, func(i, j int) bool {
		if albums[i].LatestUnix != albums[j].LatestUnix {
			return albums[i].LatestUnix > albums[j].LatestUnix
		}
		li, lj := strings.ToLower(albums[i].Name), strings.ToLower(albums[j].Name)
		if li != lj {
			return li < lj
		}
		if albums[i].RootID != albums[j].RootID {
			return albums[i].RootID < albums[j].RootID
		}
		return albums[i].Album < albums[j].Album
	})

	return items, albums, truncated, nil
}

// ShuffleItems returns a deterministically shuffled copy of items along with the seed used.
// When seed is 0, a fresh CSPRNG seed is generated (kept within JS safe integer range).
func ShuffleItems(items []PhotoItem, seed int64) ([]PhotoItem, int64) {
	if seed == 0 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		v := binary.LittleEndian.Uint64(b[:])
		seed = int64(v&((1<<52)-1)) | 1
	}
	out := make([]PhotoItem, len(items))
	copy(out, items)
	if len(out) <= 1 {
		return out, seed
	}
	rng := mathrand.New(mathrand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))
	rng.Shuffle(len(out), func(i, j int) {
		out[i], out[j] = out[j], out[i]
	})
	return out, seed
}
