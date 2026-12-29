package importer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/vibarr/vibarr/internal/player"
)

type PathMap struct {
	Remote string `json:"remote"`
	Local  string `json:"local"`
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// NormalizePathMaps validates, cleans, and deduplicates Docker/NAS remote-to-local path mappings.
// Rejects empty/root paths, relative paths, NUL bytes, duplicate remote prefixes, and >10 entries.
func NormalizePathMaps(in []PathMap) ([]PathMap, error) {
	if len(in) > 10 {
		return nil, errors.New("maximum 10 remote_path_maps allowed")
	}
	out := make([]PathMap, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, m := range in {
		rawRem := strings.TrimSpace(m.Remote)
		rawLoc := strings.TrimSpace(m.Local)
		if rawRem == "" || rawLoc == "" {
			return nil, errors.New("each remote_path_map must specify both remote and local paths")
		}
		if strings.ContainsRune(rawRem, '\x00') || strings.ContainsRune(rawLoc, '\x00') {
			return nil, errors.New("path map contains invalid NUL byte")
		}

		// Clean and validate Remote (POSIX container path, UNC share //host/share, or Windows drive path).
		normRem := stripWinExtendedPrefix(strings.ReplaceAll(rawRem, "\\", "/"))
		var cleanRem string
		if strings.HasPrefix(normRem, "//") {
			rest := strings.TrimLeft(normRem, "/")
			cleaned := path.Clean("/" + rest)
			parts := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
			if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
				return nil, errors.New("UNC remote path must include //server/share")
			}
			cleanRem = "//" + strings.Join(parts, "/")
		} else if strings.HasPrefix(normRem, "/") {
			cleanRem = path.Clean(normRem)
			if cleanRem == "/" {
				return nil, errors.New("remote path cannot be filesystem root '/'")
			}
		} else if isWindowsDrivePath(normRem) {
			rest := path.Clean(normRem[2:])
			if rest == "/" {
				return nil, errors.New("remote path cannot be a drive root")
			}
			cleanRem = strings.ToUpper(normRem[:1]) + ":" + rest
		} else {
			return nil, errors.New("remote path must be an absolute path")
		}

		// Clean and validate Local (host absolute path, non-root).
		if !filepath.IsAbs(rawLoc) {
			return nil, errors.New("local path must be an absolute host path")
		}
		cleanLoc := filepath.Clean(rawLoc)
		if filepath.Dir(cleanLoc) == cleanLoc {
			return nil, errors.New("local path cannot be filesystem root")
		}

		if seen[cleanRem] {
			return nil, fmt.Errorf("duplicate remote path mapping for %q", cleanRem)
		}
		seen[cleanRem] = true
		out = append(out, PathMap{Remote: cleanRem, Local: cleanLoc})
	}
	return out, nil
}

// ApplyPathMaps rewrites a client-reported path using the longest matching remote prefix on segment boundaries.
// Handles Windows drive-letter and UNC (\\server\share) paths case-insensitively while preserving literal
// backslashes inside POSIX filenames when matching POSIX prefixes.
func stripWinExtendedPrefix(slash string) string {
	if len(slash) >= 8 && strings.EqualFold(slash[:8], "//?/unc/") {
		return "//" + slash[8:]
	}
	if strings.HasPrefix(slash, "//?/") && len(slash) > 4 {
		return slash[4:]
	}
	return slash
}

// collapsePathSlashes collapses consecutive internal forward slashes ("/downloads//complete" -> "/downloads/complete")
// while preserving a leading "//" for UNC network paths ("//nas/share").
func collapsePathSlashes(s string) string {
	if !strings.Contains(s, "//") {
		return s
	}
	prefix := ""
	rest := s
	if strings.HasPrefix(rest, "//") {
		prefix = "//"
		rest = strings.TrimLeft(rest, "/")
	}
	for strings.Contains(rest, "//") {
		rest = strings.ReplaceAll(rest, "//", "/")
	}
	return prefix + rest
}

func ApplyPathMaps(raw string, maps []PathMap) string {
	trimmedRaw := strings.TrimSpace(raw)
	if trimmedRaw == "" || len(maps) == 0 {
		return raw
	}
	posixRaw := collapsePathSlashes(trimmedRaw)
	slashRaw := collapsePathSlashes(stripWinExtendedPrefix(strings.ReplaceAll(trimmedRaw, "\\", "/")))
	bestLen := -1
	bestLocal := ""
	bestRest := ""
	bestWin := false
	for _, m := range maps {
		remRaw := strings.TrimSpace(m.Remote)
		remSlash := collapsePathSlashes(stripWinExtendedPrefix(strings.ReplaceAll(remRaw, "\\", "/")))
		isUNC := strings.HasPrefix(remSlash, "//")
		rem := strings.TrimRight(remSlash, "/")
		loc := strings.TrimRight(strings.TrimSpace(m.Local), "/\\")
		if len(loc) == 2 && isASCIIAlpha(loc[0]) && loc[1] == ':' {
			loc += string(os.PathSeparator)
		}
		if rem == "" || loc == "" {
			continue
		}
		winCase := isUNC || isWindowsDrivePath(rem+"/")
		cand := posixRaw
		if winCase {
			cand = slashRaw
		}
		matchExact := cand == rem || (winCase && strings.EqualFold(cand, rem))
		matchPrefix := strings.HasPrefix(cand, rem+"/") || (winCase && len(cand) > len(rem) && strings.EqualFold(cand[:len(rem)+1], rem+"/"))
		if matchExact {
			if len(rem) > bestLen {
				bestLen = len(rem)
				bestLocal = loc
				bestRest = ""
				bestWin = winCase
			}
		} else if matchPrefix {
			if len(rem) > bestLen {
				bestLen = len(rem)
				bestLocal = loc
				bestRest = cand[len(rem)+1:]
				bestWin = winCase
			}
		}
	}
	if bestLen < 0 {
		return raw
	}
	if bestRest == "" {
		return filepath.Clean(bestLocal)
	}
	if bestWin {
		return filepath.Join(bestLocal, filepath.FromSlash(bestRest))
	}
	return filepath.Join(bestLocal, bestRest)
}

// ResolveSource maps, validates, and confines a source file or directory strictly inside stagingDir.
func ResolveSource(stagingDir, raw string, maps []PathMap) (string, error) {
	if strings.TrimSpace(stagingDir) == "" {
		return "", errors.New("staging_dir is not configured")
	}
	if strings.ContainsRune(raw, '\x00') || strings.TrimSpace(raw) == "" {
		return "", errors.New("source path is empty or invalid")
	}
	mapped := ApplyPathMaps(raw, maps)
	if strings.ContainsRune(mapped, '\x00') || !filepath.IsAbs(mapped) {
		return "", ErrOutsideStaging
	}
	cleanSrc := filepath.Clean(mapped)

	absStaging, err := filepath.Abs(stagingDir)
	if err != nil {
		return "", err
	}
	realStaging, err := filepath.EvalSymlinks(absStaging)
	if err != nil {
		return "", fmt.Errorf("staging_dir unavailable: %w", err)
	}

	fi, err := os.Lstat(cleanSrc)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", missingSourceError(raw, cleanSrc, len(maps) > 0, err)
		}
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", ErrSymlinkRejected
	}
	realSrc, err := filepath.EvalSymlinks(cleanSrc)
	if err != nil {
		return "", err
	}
	if !player.IsContained(realStaging, realSrc) {
		return "", fmt.Errorf("%w: %s resolves outside %s; point your download client's completed folder inside the staging folder", ErrOutsideStaging, cleanSrc, realStaging)
	}
	if filepath.Clean(realSrc) == filepath.Clean(realStaging) {
		return "", fmt.Errorf("%w: the download client reported the whole staging folder %s instead of the download's own folder or file", ErrOutsideStaging, realStaging)
	}
	return realSrc, nil
}

// missingSourceError explains a "file not found" source in Docker/NAS terms. It wraps the original
// error so errors.Is(err, fs.ErrNotExist) keeps working for Sweep's transient-retry logic.
func missingSourceError(raw, mapped string, haveMaps bool, cause error) error {
	raw = strings.TrimSpace(raw)
	if raw != mapped {
		return fmt.Errorf("download client reported %q (mapped to %q) but that path does not exist on this server; check the Remote Path Mapping in Root Folders: %w", raw, mapped, cause)
	}
	if !haveMaps {
		return fmt.Errorf("download client reported %q but that path does not exist on this server; if the client runs in Docker or on another machine, add a Remote Path Mapping in Root Folders: %w", raw, cause)
	}
	return fmt.Errorf("download client reported %q but that path does not exist on this server and no Remote Path Mapping matched it: %w", raw, cause)
}
