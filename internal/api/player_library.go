package api

import (
	"context"
	"path"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

type playerMeta struct {
	titleID     int64
	mediaType   string
	title       string
	year        int
	posterURL   string
	overview    string
	season      int
	episode     int
	episodeName string
	variant     string
}

// enrichPlayerFiles attaches library titles, posters, episode metadata, variant labels,
// sample flags, and per-user watch progress to scanned playable video files.
// isPlayerSamplePath defines the single shared sample/extra exclusion policy across browser
// player enrichment, connected-device catalog discovery, Continue Watching, and direct playback
// resolution. Creator channels (Creators/...) are always playable media, never treated as extras.
func isPlayerSamplePath(relPath string) bool {
	if strings.Contains(strings.ToLower(path.Base(normalizeRelPath(relPath))), "[test sample]") {
		return true
	}
	skip, reason := scanner.IsSampleOrExtraPath(relPath, true)
	if first, _, _ := strings.Cut(normalizeRelPath(relPath), "/"); reason == "sample" && strings.EqualFold(first, "Creators") {
		return false
	}
	return skip
}

func (s *Server) enrichPlayerFiles(ctx context.Context, user *auth.User, files []player.MediaFile) []player.MediaFile {
	if len(files) == 0 {
		return files
	}

	mainRootID := ""
	if s.library != nil {
		if mr, err := s.library.MainRoot(ctx); err == nil {
			mainRootID = string(mr.ID)
		}
	}
	normRoot := func(rid string) string {
		rid = strings.TrimSpace(rid)
		if rid == "" || rid == mainRootID {
			return ""
		}
		return rid
	}
	rootKey := func(rootScope, lowPath string) string {
		return rootScope + "\x00" + lowPath
	}

	byExact := map[string]playerMeta{}
	byMovieDir := map[string]playerMeta{}
	byTVDir := map[string]playerMeta{}
	byTVEpKey := map[string]playerMeta{} // "<root>\x00<lower_dir>|<season>|<ep>"

	// A folder that holds files of more than one title cannot name the other files in it.
	dirTitle := map[string]int64{}
	sharedDir := map[string]bool{}
	claimDir := func(key string, titleID int64) {
		if prev, ok := dirTitle[key]; ok && prev != titleID {
			sharedDir[key] = true
		}
		dirTitle[key] = titleID
	}

	// Overviews are read once per title, so every episode of a series shares one copy.
	overviews := map[int64]string{}
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT id, overview FROM titles
		WHERE overview != '' AND (
			id IN (SELECT title_id FROM slots WHERE COALESCE(file_path, '') != '')
			OR id IN (SELECT title_id FROM episodes WHERE COALESCE(file_path, '') != ''))`); err == nil {
		for rows.Next() {
			var id int64
			var text string
			if rows.Scan(&id, &text) == nil {
				overviews[id] = text
			}
		}
		_ = rows.Close()
	}

	// 1. Load movie slot paths and parent folder metadata (root-scoped so identical paths across
	// separate library folders keep distinct title metadata).
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT t.id, t.title, t.year, t.poster_url, COALESCE(s.label, ''), COALESCE(s.file_path, ''), COALESCE(s.root_id, tl.root_id, '')
		FROM slots s
		INNER JOIN titles t ON t.id = s.title_id
		LEFT JOIN title_locations tl ON tl.title_id = t.id
		WHERE t.media_type = 'movie' AND COALESCE(s.file_path, '') != ''`); err == nil {
		for rows.Next() {
			var m playerMeta
			var fp, rid string
			m.mediaType = "movie"
			if rows.Scan(&m.titleID, &m.title, &m.year, &m.posterURL, &m.variant, &fp, &rid) == nil {
				m.overview = overviews[m.titleID]
				rs := normRoot(rid)
				norm := normalizeRelPath(fp)
				byExact[rootKey(rs, strings.ToLower(norm))] = m
				dir := strings.ToLower(path.Dir(norm))
				if dir != "" && dir != "." {
					byMovieDir[rootKey(rs, dir)] = m
					claimDir(rootKey(rs, dir), m.titleID)
				}
			}
		}
		_ = rows.Close()
	}

	// 2. Load TV episode paths and series/season folder metadata (root-scoped).
	if rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT t.id, t.title, t.year, t.poster_url, e.season_number, e.episode_number, COALESCE(e.name, ''), COALESCE(e.file_path, ''), COALESCE(e.root_id, tl.root_id, '')
		FROM episodes e
		INNER JOIN titles t ON t.id = e.title_id
		LEFT JOIN title_locations tl ON tl.title_id = t.id
		WHERE t.media_type = 'tv' AND COALESCE(e.file_path, '') != ''`); err == nil {
		for rows.Next() {
			var m playerMeta
			var fp, rid string
			m.mediaType = "tv"
			if rows.Scan(&m.titleID, &m.title, &m.year, &m.posterURL, &m.season, &m.episode, &m.episodeName, &fp, &rid) == nil {
				m.overview = overviews[m.titleID]
				rs := normRoot(rid)
				norm := normalizeRelPath(fp)
				byExact[rootKey(rs, strings.ToLower(norm))] = m
				dir := strings.ToLower(path.Dir(norm))
				if dir != "" && dir != "." {
					seriesMeta := m
					seriesMeta.season = 0
					seriesMeta.episode = 0
					seriesMeta.episodeName = ""
					byTVDir[rootKey(rs, dir)] = seriesMeta
					claimDir(rootKey(rs, dir), m.titleID)
					byTVEpKey[rootKey(rs, tvEpLookupKey(dir, m.season, m.episode))] = m
				}
			}
		}
		_ = rows.Close()
	}

	for key := range sharedDir {
		delete(byMovieDir, key)
		delete(byTVDir, key)
	}

	// 3. Load per-user watch progress (never shared with local_bypass).
	type progInfo struct {
		pos       float64
		dur       float64
		completed bool
	}
	// Progress is keyed by folder and path; the main folder is stored as ''.
	progKey := func(root, lowRel string) string { return root + "\x00" + lowRel }
	progByPath := map[string]progInfo{}
	if user != nil && user.ID > 0 {
		if rows, err := s.db.ReadMain().QueryContext(ctx,
			"SELECT root_id, rel_path, position_s, duration_s, completed FROM watch_progress WHERE user_id = ?",
			user.ID,
		); err == nil {
			for rows.Next() {
				var root, rp string
				var pi progInfo
				var comp int
				if rows.Scan(&root, &rp, &pi.pos, &pi.dur, &comp) == nil {
					pi.completed = comp != 0
					progByPath[progKey(root, strings.ToLower(normalizeRelPath(rp)))] = pi
				}
			}
			_ = rows.Close()
		}
	}

	out := make([]player.MediaFile, len(files))
	for i, f := range files {
		norm := normalizeRelPath(f.RelPath)
		lowRel := strings.ToLower(norm)
		lowDir := strings.ToLower(path.Dir(norm))

		fileRoot := normRoot(f.RootID)
		if isPlayerSamplePath(norm) {
			f.IsSample = true
		}

		if m, ok := byExact[rootKey(fileRoot, lowRel)]; ok {
			applyPlayerMeta(&f, m)
		} else if m, ok := byMovieDir[rootKey(fileRoot, lowDir)]; ok {
			applyPlayerMeta(&f, m)
			f.Variant = inferFileVariant(f.Name, f.IsSample, "")
		} else if sm, ok := byTVDir[rootKey(fileRoot, lowDir)]; ok {
			parsed := scanner.ParseFilename(f.Name, f.SizeBytes)
			if parsed.Kind == scanner.KindEpisode && parsed.Season > 0 && parsed.Episode > 0 {
				if em, ok2 := byTVEpKey[rootKey(fileRoot, tvEpLookupKey(lowDir, parsed.Season, parsed.Episode))]; ok2 {
					applyPlayerMeta(&f, em)
				} else {
					sm.season = parsed.Season
					sm.episode = parsed.Episode
					applyPlayerMeta(&f, sm)
				}
			} else {
				applyPlayerMeta(&f, sm)
			}
			f.Variant = inferFileVariant(f.Name, f.IsSample, "")
		} else {
			parsed := scanner.ParseFilename(f.Name, f.SizeBytes)
			if parsed.Kind == scanner.KindEpisode {
				f.MediaType = "tv"
				f.Title = parsed.Title
				f.Year = parsed.Year
				f.Season = parsed.Season
				f.Episode = parsed.Episode
			} else if parsed.Title != "" {
				f.MediaType = "movie"
				f.Title = parsed.Title
				f.Year = parsed.Year
			} else {
				f.MediaType = "other"
				f.Title = strings.TrimSuffix(f.Name, path.Ext(f.Name))
			}
			f.Variant = inferFileVariant(f.Name, f.IsSample, "")
		}

		if f.Variant == "" {
			f.Variant = inferFileVariant(f.Name, f.IsSample, "Original")
		}
		if pi, ok := progByPath[progKey(fileRoot, lowRel)]; ok {
			f.PositionS = pi.pos
			f.DurationS = pi.dur
			f.Completed = pi.completed
		}
		out[i] = f
	}
	return out
}

func applyPlayerMeta(f *player.MediaFile, m playerMeta) {
	f.TitleID = m.titleID
	f.MediaType = m.mediaType
	f.Title = m.title
	f.Year = m.year
	f.PosterURL = m.posterURL
	f.Overview = m.overview
	f.Season = m.season
	f.Episode = m.episode
	f.EpisodeName = m.episodeName
	if m.variant != "" {
		f.Variant = m.variant
	}
}

func inferFileVariant(name string, isSample bool, fallback string) string {
	if isSample {
		return "Test Sample"
	}
	low := strings.ToLower(name)
	if strings.Contains(low, "[optimized]") || strings.Contains(low, "[optimized ") {
		return "Optimized"
	}
	return fallback
}

func tvEpLookupKey(lowDir string, season, episode int) string {
	return lowDir + "|" + string(rune('0'+season/100)) + string(rune('0'+(season/10)%10)) + string(rune('0'+season%10)) + "|" +
		string(rune('0'+episode/100)) + string(rune('0'+(episode/10)%10)) + string(rune('0'+episode%10))
}
