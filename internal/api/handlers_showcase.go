package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/netguard"
	"github.com/vibarr/vibarr/internal/player"
)

type showcaseEpisodeMeta struct {
	Season   int    `json:"season"`
	Episode  int    `json:"episode"`
	Name     string `json:"name,omitempty"`
	Overview string `json:"overview,omitempty"`
	AirDate  string `json:"air_date,omitempty"`
	StillURL string `json:"still_url,omitempty"`
	Runtime  int    `json:"runtime,omitempty"`
}

type showcaseThemeInfo struct {
	Available  bool   `json:"available"`
	Source     string `json:"source,omitempty"` // local | preview
	TrackName  string `json:"track_name,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	AudioURL   string `json:"audio_url,omitempty"`
}

var localThemeFileNames = []string{"theme.mp3", "theme.m4a", "theme.ogg", "theme.flac", "theme.wav"}

// findLocalThemeFile checks for a Plex/Jellyfin-standard theme audio file inside a Library title's
// folder (and parent series folder for season-nested TV episodes) using SafeResolve.
func (s *Server) findLocalThemeFile(ctx context.Context, r *http.Request, mediaType string, titleID int64) (string, bool) {
	if s.db == nil || s.db.Main == nil || titleID <= 0 {
		return "", false
	}
	var relPath, rootID string
	if mediaType == "tv" {
		_ = s.db.ReadMain().QueryRowContext(ctx, `
			SELECT COALESCE(e.file_path, ''), COALESCE(e.root_id, tl.root_id, '')
			FROM episodes e
			LEFT JOIN title_locations tl ON tl.title_id = e.title_id
			WHERE e.title_id = ? AND COALESCE(e.file_path, '') != ''
			LIMIT 1`, titleID).Scan(&relPath, &rootID)
	} else {
		_ = s.db.ReadMain().QueryRowContext(ctx, `
			SELECT COALESCE(sl.file_path, ''), COALESCE(sl.root_id, tl.root_id, '')
			FROM slots sl
			LEFT JOIN title_locations tl ON tl.title_id = sl.title_id
			WHERE sl.title_id = ? AND COALESCE(sl.file_path, '') != ''
			LIMIT 1`, titleID).Scan(&relPath, &rootID)
	}
	relPath = normalizeRelPath(relPath)
	if relPath == "" {
		return "", false
	}

	rootDir := s.configuredMediaDir(r)
	if rootID != "" && s.library != nil {
		if roots, err := s.library.ListRoots(ctx); err == nil {
			for _, lr := range roots {
				if string(lr.ID) == rootID && strings.TrimSpace(lr.Path) != "" {
					rootDir = lr.Path
					break
				}
			}
		}
	}
	if strings.TrimSpace(rootDir) == "" {
		return "", false
	}

	// Candidate directories: immediate parent of the file, plus grandparent (for Series/Season 01/ep.mkv).
	dir := path.Dir(relPath)
	dirs := []string{}
	if dir != "" && dir != "." {
		dirs = append(dirs, dir)
		parent := path.Dir(dir)
		if parent != "" && parent != "." && parent != dir {
			dirs = append(dirs, parent)
		}
	}
	for _, d := range dirs {
		for _, fname := range localThemeFileNames {
			candRel := path.Join(d, fname)
			full, err := player.SafeResolve(rootDir, candRel)
			if err != nil {
				continue
			}
			if st, serr := os.Stat(full); serr == nil && st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= 20<<20 {
				return full, true
			}
		}
	}
	return "", false
}

func (s *Server) handlePlayerTitleShowcase(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	titleID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("title_id")), 10, 64)
	seasonNum, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("season")))
	stillsOnly := r.URL.Query().Get("stills_only") == "1"

	if titleID <= 0 {
		writeError(w, http.StatusBadRequest, "title_id is required")
		return
	}
	var mt, title, posterURL, overview string
	var year int
	var tmdbID sql.NullInt64
	if err := s.db.ReadMain().QueryRowContext(r.Context(), `
		SELECT media_type, COALESCE(tmdb_id, 0), title, year, COALESCE(poster_url, ''), COALESCE(overview, '')
		FROM titles WHERE id = ?`, titleID,
	).Scan(&mt, &tmdbID, &title, &year, &posterURL, &overview); err != nil {
		writeError(w, http.StatusNotFound, "title not found in library")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, mt, titleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	tid := int64(0)
	if tmdbID.Valid {
		tid = tmdbID.Int64
	}

	// Fast path when switching season tabs on a TV Show Detail page.
	if stillsOnly {
		epMeta := map[string]showcaseEpisodeMeta{}
		if mt == "tv" && tid > 0 && seasonNum >= 0 && s.meta != nil {
			qctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			if se, err := s.meta.TVSeason(qctx, tid, seasonNum); err == nil && se != nil {
				for _, e := range se.Episodes {
					key := fmt.Sprintf("%d:%d", e.SeasonNumber, e.EpisodeNumber)
					epMeta[key] = showcaseEpisodeMeta{
						Season:   e.SeasonNumber,
						Episode:  e.EpisodeNumber,
						Name:     e.Name,
						Overview: e.Overview,
						AirDate:  e.AirDate,
						StillURL: e.StillURL,
						Runtime:  e.Runtime,
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"episode_meta": epMeta})
		return
	}

	if mt == "tv" && seasonNum <= 0 {
		var firstSe int
		if err := s.db.ReadMain().QueryRowContext(r.Context(),
			"SELECT COALESCE(MIN(season_number), 1) FROM episodes WHERE title_id = ? AND season_number > 0", titleID,
		).Scan(&firstSe); err == nil && firstSe > 0 {
			seasonNum = firstSe
		} else {
			seasonNum = 1
		}
	}

	qctx, cancel := context.WithTimeout(r.Context(), 5500*time.Millisecond)
	defer cancel()

	var (
		wg        sync.WaitGroup
		showcase  metadata.TitleShowcaseInfo
		hasShow   bool
		credits   metadata.TitleCreditsResult
		epMeta    = map[string]showcaseEpisodeMeta{}
		themeInfo showcaseThemeInfo
	)

	// 1. TMDB Showcase details (backdrop, tagline, genres, rating, runtime, network, status).
	if tid > 0 && s.meta != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if info, err := s.meta.TitleShowcase(qctx, mt, tid); err == nil {
				showcase = info
				hasShow = true
			}
		}()

		// 2. TMDB Credits (top cast & directors/creators).
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cr, err := s.meta.TitleCredits(qctx, mt, tid); err == nil {
				if len(cr.Cast) > 12 {
					cr.Cast = cr.Cast[:12]
				}
				credits = cr
			}
		}()

		// 3. TMDB Season episode stills, runtimes, air dates, and descriptions.
		if mt == "tv" && seasonNum >= 0 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if se, err := s.meta.TVSeason(qctx, tid, seasonNum); err == nil && se != nil {
					for _, e := range se.Episodes {
						key := fmt.Sprintf("%d:%d", e.SeasonNumber, e.EpisodeNumber)
						epMeta[key] = showcaseEpisodeMeta{
							Season:   e.SeasonNumber,
							Episode:  e.EpisodeNumber,
							Name:     e.Name,
							Overview: e.Overview,
							AirDate:  e.AirDate,
							StillURL: e.StillURL,
							Runtime:  e.Runtime,
						}
					}
				}
			}()
		}
	}

	// 4. Theme audio: local theme.mp3/.m4a first, then official iTunes 30-second soundtrack preview.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, ok := s.findLocalThemeFile(qctx, r, mt, titleID); ok {
			themeInfo = showcaseThemeInfo{
				Available: true,
				Source:    "local",
				TrackName: title + " Theme",
				AudioURL:  fmt.Sprintf("/api/v1/player/theme-audio?title_id=%d", titleID),
			}
			return
		}
		if s.meta != nil && s.themeMusicOnlineEnabled(qctx) {
			prev := s.meta.LookupThemePreview(qctx, title, mt)
			if prev.Available && prev.PreviewURL != "" {
				themeInfo = showcaseThemeInfo{
					Available:  true,
					Source:     "preview",
					TrackName:  prev.TrackName,
					ArtistName: prev.ArtistName,
					AudioURL:   fmt.Sprintf("/api/v1/player/theme-audio?title_id=%d", titleID),
				}
			}
		}
	}()

	wg.Wait()

	outPoster := posterURL
	outOverview := overview
	outBackdrop := ""
	outTagline := ""
	outRating := 0.0
	outRuntime := 0
	outStatus := ""
	outNetwork := ""
	outGenres := []string{}
	if hasShow {
		if showcase.PosterURL != "" {
			outPoster = showcase.PosterURL
		}
		if showcase.Overview != "" {
			outOverview = showcase.Overview
		}
		outBackdrop = showcase.BackdropURL
		outTagline = showcase.Tagline
		outRating = showcase.Rating
		outRuntime = showcase.RuntimeMin
		outStatus = showcase.Status
		outNetwork = showcase.Network
		if len(showcase.Genres) > 0 {
			outGenres = showcase.Genres
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"title_id":     titleID,
		"tmdb_id":      tid,
		"media_type":   mt,
		"title":        title,
		"year":         year,
		"poster_url":   outPoster,
		"backdrop_url": outBackdrop,
		"tagline":      outTagline,
		"overview":     outOverview,
		"rating":       outRating,
		"runtime_min":  outRuntime,
		"status":       outStatus,
		"network":      outNetwork,
		"genres":       outGenres,
		"directors":    credits.Directors,
		"cast":         credits.Cast,
		"episode_meta": epMeta,
		"theme":        themeInfo,
	})
}

func (s *Server) handlePlayerThemeAudio(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	titleID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("title_id")), 10, 64)
	if titleID <= 0 {
		writeError(w, http.StatusBadRequest, "title_id is required")
		return
	}
	var mt, title string
	if err := s.db.ReadMain().QueryRowContext(r.Context(),
		"SELECT media_type, title FROM titles WHERE id = ?", titleID,
	).Scan(&mt, &title); err != nil {
		writeError(w, http.StatusNotFound, "title not found")
		return
	}
	if !s.kidCanAccessLibraryTitle(r.Context(), user, mt, titleID) {
		writeError(w, http.StatusForbidden, "this title is not on your allowlist")
		return
	}

	// 1. Local theme audio file inside the show/movie folder.
	if fullPath, ok := s.findLocalThemeFile(r.Context(), r, mt, titleID); ok {
		f, err := os.Open(fullPath)
		if err != nil {
			writeError(w, http.StatusNotFound, "theme file unavailable")
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, http.StatusNotFound, "theme file unavailable")
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Content-Security-Policy", "sandbox")
		switch strings.ToLower(filepath.Ext(info.Name())) {
		case ".mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
		case ".m4a":
			w.Header().Set("Content-Type", "audio/mp4")
		case ".ogg":
			w.Header().Set("Content-Type", "audio/ogg")
		case ".flac":
			w.Header().Set("Content-Type", "audio/flac")
		case ".wav":
			w.Header().Set("Content-Type", "audio/wav")
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}

	// 2. Official Apple iTunes 30-second soundtrack preview (strictly host-allowlisted).
	s.streamThemePreview(w, r, title, mt)
}

func (s *Server) handleDiscoverShowcase(w http.ResponseWriter, r *http.Request) {
	mt := strings.ToLower(strings.TrimSpace(r.PathValue("mediaType")))
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "mediaType must be movie or tv")
		return
	}
	tmdbID, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || tmdbID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid tmdb id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil && user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("%s:%d", mt, tmdbID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	if s.meta == nil {
		writeError(w, http.StatusServiceUnavailable, "metadata service unavailable")
		return
	}

	qctx, cancel := context.WithTimeout(metadata.WithLanguage(r.Context(), r.URL.Query().Get("lang")), 5500*time.Millisecond)
	defer cancel()

	var (
		wg       sync.WaitGroup
		showcase metadata.TitleShowcaseInfo
		hasShow  bool
		credits  metadata.TitleCreditsResult
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if info, serr := s.meta.TitleShowcase(qctx, mt, tmdbID); serr == nil {
			showcase = info
			hasShow = true
		}
	}()
	go func() {
		defer wg.Done()
		if cr, cerr := s.meta.TitleCredits(qctx, mt, tmdbID); cerr == nil {
			if len(cr.Cast) > 14 {
				cr.Cast = cr.Cast[:14]
			}
			credits = cr
		}
	}()
	wg.Wait()

	var themeInfo showcaseThemeInfo
	if hasShow && strings.TrimSpace(showcase.Title) != "" && s.themeMusicOnlineEnabled(r.Context()) {
		tctx, tcancel := context.WithTimeout(r.Context(), 3500*time.Millisecond)
		prev := s.meta.LookupThemePreview(tctx, showcase.Title, mt)
		tcancel()
		if prev.Available && prev.PreviewURL != "" {
			themeInfo = showcaseThemeInfo{
				Available:  true,
				Source:     "preview",
				TrackName:  prev.TrackName,
				ArtistName: prev.ArtistName,
				AudioURL:   fmt.Sprintf("/api/v1/discover/theme-audio/%s/%d", mt, tmdbID),
			}
		}
	}

	outGenres := []string{}
	if len(showcase.Genres) > 0 {
		outGenres = showcase.Genres
	}
	directors := credits.Directors
	if directors == nil {
		directors = []metadata.CreditPerson{}
	}
	cast := credits.Cast
	if cast == nil {
		cast = []metadata.CreditPerson{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tmdb_id":      tmdbID,
		"media_type":   mt,
		"title":        showcase.Title,
		"year":         showcase.Year,
		"poster_url":   showcase.PosterURL,
		"backdrop_url": showcase.BackdropURL,
		"tagline":      showcase.Tagline,
		"overview":     showcase.Overview,
		"rating":       showcase.Rating,
		"runtime_min":  showcase.RuntimeMin,
		"status":       showcase.Status,
		"network":      showcase.Network,
		"genres":       outGenres,
		"directors":    directors,
		"cast":         cast,
		"theme":        themeInfo,
	})
}

func (s *Server) handleDiscoverThemeAudio(w http.ResponseWriter, r *http.Request) {
	mt := strings.ToLower(strings.TrimSpace(r.PathValue("mediaType")))
	if mt != "movie" && mt != "tv" {
		writeError(w, http.StatusBadRequest, "mediaType must be movie or tv")
		return
	}
	tmdbID, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || tmdbID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid tmdb id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil && user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("%s:%d", mt, tmdbID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	if s.meta == nil {
		writeError(w, http.StatusNotFound, "no theme audio available")
		return
	}
	qctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	info, err := s.meta.TitleShowcase(qctx, mt, tmdbID)
	if err != nil || strings.TrimSpace(info.Title) == "" {
		writeError(w, http.StatusNotFound, "no theme audio available")
		return
	}
	s.streamThemePreview(w, r, info.Title, mt)
}

func (s *Server) themeMusicOnlineEnabled(ctx context.Context) bool {
	if s.db == nil {
		return true
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'theme_music_online'",
	).Scan(&raw); err != nil {
		return true
	}
	var enabled bool
	if err := json.Unmarshal([]byte(raw), &enabled); err != nil {
		return true
	}
	return enabled
}

func (s *Server) streamThemePreview(w http.ResponseWriter, r *http.Request, title, mt string) {
	if s.meta == nil || !s.themeMusicOnlineEnabled(r.Context()) {
		writeError(w, http.StatusNotFound, "no theme audio available")
		return
	}
	prev := s.meta.LookupThemePreview(r.Context(), title, mt)
	if !prev.Available || !metadata.IsAllowedThemePreviewHost(prev.PreviewURL) {
		writeError(w, http.StatusNotFound, "no theme audio available")
		return
	}

	pctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, prev.PreviewURL, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not fetch theme audio")
		return
	}
	if rng := strings.TrimSpace(r.Header.Get("Range")); rng != "" {
		req.Header.Set("Range", rng)
	}
	hc := netguard.NewPublicHTTPClient(12*time.Second, 3)
	baseCheckRedirect := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || !metadata.IsAllowedThemePreviewHost(req.URL.String()) {
			return http.ErrUseLastResponse
		}
		if baseCheckRedirect != nil {
			return baseCheckRedirect(req, via)
		}
		return nil
	}
	resp, err := hc.Do(req)
	if err != nil || resp == nil {
		writeError(w, http.StatusBadGateway, "theme audio upstream unavailable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		writeError(w, http.StatusBadGateway, "theme audio upstream error")
		return
	}
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" || !strings.HasPrefix(strings.ToLower(ct), "audio/") {
		ct = "audio/mp4"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Security-Policy", "sandbox")
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		if n, perr := strconv.ParseInt(strings.TrimSpace(cl), 10, 64); perr == nil && n > 0 && n <= 4<<20 {
			w.Header().Set("Content-Length", cl)
		}
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 4<<20))
}
