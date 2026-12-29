package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/metadata"
)

func (s *Server) currentMediaScope(ctx context.Context) string {
	var raw string
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'media_scope'",
	).Scan(&raw); err == nil {
		clean := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`))
		if clean == "movies" || clean == "tv" || clean == "both" || clean == "none" {
			return clean
		}
	}
	return "both"
}

func matchesMediaScope(scope, mediaType string) bool {
	switch scope {
	case "movies":
		return strings.EqualFold(mediaType, "movie")
	case "tv":
		return strings.EqualFold(mediaType, "tv")
	case "none":
		return false
	default:
		return true
	}
}

func filterByMediaScope(scope string, items []metadata.MovieSearchHit) []metadata.MovieSearchHit {
	if scope == "" || scope == "both" {
		return items
	}
	out := make([]metadata.MovieSearchHit, 0, len(items))
	for _, it := range items {
		if matchesMediaScope(scope, it.MediaType) {
			out = append(out, it)
		}
	}
	return out
}

func (s *Server) handleDiscoverTrending(w http.ResponseWriter, r *http.Request) {
	page := parseDiscoverPage(r)
	hideOwned := r.URL.Query().Get("hide_owned") == "1" || strings.EqualFold(r.URL.Query().Get("hide_owned"), "true")
	if s.kidAllowlistPage(w, r, "", page, hideOwned) {
		return
	}
	scope := s.currentMediaScope(r.Context())
	if scope == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []metadata.MovieSearchHit{}, "page": page, "has_more": false})
		return
	}
	items, hasMore, err := s.meta.TrendingThisWeekPage(r.Context(), page)
	if err != nil {
		log.Printf("[discover] trending error: %v", err)
		writeError(w, http.StatusBadGateway, "metadata provider unavailable")
		return
	}
	out := s.filterBlacklisted(r, filterByMediaScope(scope, items))
	if hideOwned {
		out = s.filterOwnedTMDB(r.Context(), out)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "page": page, "has_more": hasMore})
}

func (s *Server) handleDiscoverMovies(w http.ResponseWriter, r *http.Request) {
	f, hideOwned := parseDiscoverFilter(r)
	if s.kidAllowlistPage(w, r, "movie", f.Page, hideOwned) {
		return
	}
	scope := s.currentMediaScope(r.Context())
	if scope == "tv" || scope == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []metadata.MovieSearchHit{}, "page": f.Page, "has_more": false})
		return
	}
	items, hasMore, err := s.meta.DiscoverMoviesPage(r.Context(), f)
	if err != nil {
		log.Printf("[discover] popular movies error: %v", err)
		writeError(w, http.StatusBadGateway, "metadata provider unavailable")
		return
	}
	out := s.filterBlacklisted(r, items)
	if hideOwned {
		out = s.filterOwnedTMDB(r.Context(), out)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "page": f.Page, "has_more": hasMore})
}

func (s *Server) handleDiscoverTV(w http.ResponseWriter, r *http.Request) {
	f, hideOwned := parseDiscoverFilter(r)
	if s.kidAllowlistPage(w, r, "tv", f.Page, hideOwned) {
		return
	}
	scope := s.currentMediaScope(r.Context())
	if scope == "movies" || scope == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []metadata.MovieSearchHit{}, "page": f.Page, "has_more": false})
		return
	}
	items, hasMore, err := s.meta.DiscoverTVPage(r.Context(), f)
	if err != nil {
		log.Printf("[discover] popular tv error: %v", err)
		writeError(w, http.StatusBadGateway, "metadata provider unavailable")
		return
	}
	out := s.filterBlacklisted(r, items)
	if hideOwned {
		out = s.filterOwnedTMDB(r.Context(), out)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "page": f.Page, "has_more": hasMore})
}

func (s *Server) handleDiscoverSearch(w http.ResponseWriter, r *http.Request) {
	scope := s.currentMediaScope(r.Context())
	if s.kidHasEmptyAllowlist(r) || scope == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []metadata.MovieSearchHit{}})
		return
	}
	q := r.URL.Query().Get("q")
	items, err := s.meta.SearchMulti(r.Context(), q)
	if errors.Is(err, metadata.ErrSearchTooLong) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		log.Printf("[discover] search error: %v", err)
		writeError(w, http.StatusBadGateway, "metadata provider unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.filterBlacklisted(r, filterByMediaScope(scope, items))})
}

// kidAllowlistPage answers a child profile's discovery request with the titles a grown-up picked
// for it (mediaType "" = both), instead of filtering outside lists that rarely contain them.
func (s *Server) kidAllowlistPage(w http.ResponseWriter, r *http.Request, mediaType string, page int, hideOwned bool) bool {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user == nil || user.Role != "kid" {
		return false
	}
	items := []metadata.MovieSearchHit{}
	if page <= 1 {
		list, err := s.auth.ListKidsAllowlist(r.Context(), user.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not load your titles")
			return true
		}
		scope := s.currentMediaScope(r.Context())
		for _, e := range list {
			if (mediaType != "" && e.MediaType != mediaType) || !matchesMediaScope(scope, e.MediaType) {
				continue
			}
			items = append(items, metadata.MovieSearchHit{TMDBID: e.TMDBID, MediaType: e.MediaType, Title: e.Title, Year: e.Year, PosterURL: e.PosterURL})
		}
		items = s.filterBlacklisted(r, items)
		if hideOwned {
			items = s.filterOwnedTMDB(r.Context(), items)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "page": page, "has_more": false})
	return true
}
