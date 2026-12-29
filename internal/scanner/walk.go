package scanner

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibarr/vibarr/internal/player"
)

type WalkOptions struct {
	MaxDepth        int
	MaxFiles        int
	MaxEntries      int
	IncludeCreators bool
	MinMovieMB      int64
	MinEpisodeMB    int64
	SubPath         string
}

type WalkStats struct {
	Visited              int  `json:"visited"`
	Candidates           int  `json:"candidates"`
	SkippedSample        int  `json:"skipped_sample"`
	SkippedSmall         int  `json:"skipped_small"`
	SkippedSymlinkEscape int  `json:"skipped_symlink_escape"`
	SkippedBrokenLink    int  `json:"skipped_broken_link"`
	SkippedSymlinkDirs   int  `json:"skipped_symlink_dirs"`
	UnreadableDirs       int  `json:"unreadable_dirs"`
	SkippedCreators      int  `json:"skipped_creators"`
	AlreadyImported      int  `json:"already_imported"`
	Truncated            bool `json:"truncated"`
}

type Match struct {
	TMDBID    int64   `json:"tmdb_id"`
	MediaType string  `json:"media_type"`
	Title     string  `json:"title"`
	Year      int     `json:"year"`
	Rating    float64 `json:"rating"`
	Overview  string  `json:"overview"`
	PosterURL string  `json:"poster_url"`
	Score     int     `json:"score"`
}

type Candidate struct {
	RelPath         string  `json:"rel_path"`
	SizeBytes       int64   `json:"size_bytes"`
	Parsed          Parsed  `json:"parsed"`
	Match           *Match  `json:"match,omitempty"`
	Alternatives    []Match `json:"alternatives,omitempty"`
	Confidence      int     `json:"confidence"`
	AlreadyImported bool    `json:"already_imported"`
	Reason          string  `json:"reason,omitempty"`
}

func normalizeWalkOptions(opt WalkOptions) WalkOptions {
	if opt.MaxDepth <= 0 {
		opt.MaxDepth = 6
	}
	if opt.MaxDepth > 10 {
		opt.MaxDepth = 10
	}
	if opt.MaxFiles <= 0 {
		opt.MaxFiles = 5000
	}
	if opt.MaxFiles > 20000 {
		opt.MaxFiles = 20000
	}
	if opt.MaxEntries <= 0 {
		opt.MaxEntries = 200000
	}
	if opt.MaxEntries > 200000 {
		opt.MaxEntries = 200000
	}
	return opt
}

// Walk safely enumerates playable video files under root (or root/SubPath), enforcing symlink containment,
// sample/extras/Creators exclusion, and depth/entry/file caps.
func Walk(ctx context.Context, root string, opt WalkOptions) ([]Candidate, WalkStats, error) {
	opt = normalizeWalkOptions(opt)
	if strings.TrimSpace(root) == "" {
		return nil, WalkStats{}, errors.New("media_dir is not configured")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, WalkStats{}, err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, WalkStats{}, err
	}
	ri, err := os.Stat(realRoot)
	if err != nil || !ri.IsDir() {
		return nil, WalkStats{}, errors.New("media_dir is not an accessible directory")
	}

	startDir := realRoot
	if sp := strings.TrimSpace(opt.SubPath); sp != "" {
		resolved, err := player.SafeResolve(realRoot, sp)
		if err != nil {
			return nil, WalkStats{}, err
		}
		si, err := os.Stat(resolved)
		if err != nil || !si.IsDir() {
			return nil, WalkStats{}, errors.New("sub_path is not an accessible directory")
		}
		startDir = resolved
	}

	var stats WalkStats
	candidates := []Candidate{}

	err = filepath.WalkDir(startDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if p == startDir {
				return walkErr
			}
			stats.UnreadableDirs++
			return nil
		}
		stats.Visited++
		if stats.Visited%256 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if stats.Visited > opt.MaxEntries || len(candidates) >= opt.MaxFiles {
			stats.Truncated = true
			return filepath.SkipAll
		}
		if p == realRoot {
			return nil
		}

		relOS, err := filepath.Rel(realRoot, p)
		if err != nil || relOS == ".." || strings.HasPrefix(relOS, ".."+string(os.PathSeparator)) || filepath.IsAbs(relOS) || strings.ContainsRune(relOS, '\x00') {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relSlash := filepath.ToSlash(relOS)
		depth := strings.Count(relSlash, "/")
		if d.IsDir() {
			if depth >= opt.MaxDepth {
				return filepath.SkipDir
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if !opt.IncludeCreators && depth == 0 && strings.EqualFold(name, "Creators") {
				stats.SkippedCreators++
				return filepath.SkipDir
			}
			if skippedDirNames[strings.ToLower(name)] {
				// Preserve TV series folders whose show title matches an extra word (e.g. "TV/Extras/Season 01/...").
				if hasSeasonSubdir(p) {
					return nil
				}
				stats.SkippedSample++
				return filepath.SkipDir
			}
			return nil
		}

		// Handle symlinks explicitly before reading/statting targets
		var fileSize int64
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if err != nil {
				stats.SkippedBrokenLink++
				return nil
			}
			if !player.IsContained(realRoot, target) {
				stats.SkippedSymlinkEscape++
				return nil
			}
			ti, err := os.Stat(target)
			if err != nil {
				stats.SkippedBrokenLink++
				return nil
			}
			if ti.IsDir() {
				stats.SkippedSymlinkDirs++
				return nil
			}
			fileSize = ti.Size()
		} else {
			fi, err := d.Info()
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			fileSize = fi.Size()
		}

		if !player.IsVideoExt(filepath.Ext(d.Name())) {
			return nil
		}
		if fileSize == 0 {
			stats.SkippedSmall++
			return nil
		}

		if skip, reason := IsSampleOrExtraPath(relSlash, opt.IncludeCreators); skip {
			if reason == "creators" {
				stats.SkippedCreators++
			} else {
				stats.SkippedSample++
			}
			return nil
		}

		parsed := ParseFilename(relSlash, fileSize)
		for _, fl := range parsed.Quality.Flags {
			if fl == "sample" {
				stats.SkippedSample++
				return nil
			}
		}

		// Size floors (if configured > 0)
		if parsed.Kind == KindEpisode && opt.MinEpisodeMB > 0 && fileSize < opt.MinEpisodeMB*1024*1024 {
			stats.SkippedSmall++
			return nil
		}
		if parsed.Kind != KindEpisode && opt.MinMovieMB > 0 && fileSize < opt.MinMovieMB*1024*1024 {
			stats.SkippedSmall++
			return nil
		}

		candidates = append(candidates, Candidate{
			RelPath:   relSlash,
			SizeBytes: fileSize,
			Parsed:    parsed,
		})
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return nil, stats, err
	}
	stats.Candidates = len(candidates)
	return candidates, stats, nil
}

func hasSeasonSubdir(dirPath string) bool {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() && reSeasonDir.MatchString(strings.TrimSpace(ent.Name())) {
			return true
		}
	}
	return false
}
