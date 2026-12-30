package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
)

func (s *Server) handleGetRequestScopes(w http.ResponseWriter, r *http.Request) {
	opts, err := s.requests.Options(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load request scopes")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	isOwner := hasOwnerPrivilege(user)
	writeJSON(w, http.StatusOK, map[string]any{
		"allow_tv_all_seasons": isOwner || opts.AllowTVAllSeasons,
		"allow_tv_seasons":     isOwner || opts.AllowTVSeasons,
		"allow_tv_episodes":    isOwner || opts.AllowTVEpisodes,
		"default_scope":        "title",
	})
}

func (s *Server) handleDiscoverTVSeasons(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || tmdbID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid tmdb id")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil && user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("tv:%d", tmdbID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	det, err := s.meta.TVDetails(r.Context(), tmdbID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "unable to load TV seasons")
		return
	}
	seasons := make([]metadata.TVSeasonStub, 0, len(det.Seasons))
	for _, se := range det.Seasons {
		if se.SeasonNumber > 0 {
			seasons = append(seasons, se)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tmdb_id": det.TMDBID,
		"title":   det.Name,
		"seasons": seasons,
	})
}

func (s *Server) handleDiscoverTVSeasonEpisodes(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	seasonNum, err2 := strconv.Atoi(r.PathValue("num"))
	if err != nil || err2 != nil || tmdbID <= 0 || seasonNum <= 0 || seasonNum > 200 {
		writeError(w, http.StatusBadRequest, "invalid tmdb id or season number")
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	if user != nil && user.Role == "kid" {
		allowed := s.auth.AllowedKeysForKid(r.Context(), user.ID)
		if !allowed[fmt.Sprintf("tv:%d", tmdbID)] {
			writeError(w, http.StatusForbidden, "this title is not on your approved allowlist")
			return
		}
	}
	se, err := s.meta.TVSeason(r.Context(), tmdbID, seasonNum)
	if err != nil {
		writeError(w, http.StatusBadGateway, "unable to load season episodes")
		return
	}
	writeJSON(w, http.StatusOK, se)
}

func (s *Server) handleDiscoverCredits(w http.ResponseWriter, r *http.Request) {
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
	ctx := metadata.WithLanguage(r.Context(), r.URL.Query().Get("lang"))
	res, err := s.meta.TitleCredits(ctx, mt, tmdbID)
	if err != nil {
		writeJSON(w, http.StatusOK, metadata.TitleCreditsResult{Directors: []metadata.CreditPerson{}, Cast: []metadata.CreditPerson{}})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListIssues(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	var (
		list []requests.MediaIssue
		err  error
	)
	if hasOwnerPrivilege(user) {
		list, err = s.requests.ListIssues(r.Context(), r.URL.Query().Get("status"), r.URL.Query().Get("source"))
	} else {
		list, err = s.requests.ListIssuesForUser(r.Context(), user.ID)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load media issues")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateIssue(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in requests.CreateIssueInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.EpisodeID > 0 {
		var epTitleID int64
		var seriesTitle string
		if err := s.db.ReadMain().QueryRowContext(r.Context(), `
			SELECT e.title_id, COALESCE(t.title, '')
			FROM episodes e
			INNER JOIN titles t ON t.id = e.title_id
			WHERE e.id = ?`, in.EpisodeID,
		).Scan(&epTitleID, &seriesTitle); err == nil {
			if in.TitleID > 0 && in.TitleID != epTitleID {
				writeError(w, http.StatusBadRequest, "episode does not belong to requested title")
				return
			}
			in.TitleID = epTitleID
			if seriesTitle != "" {
				in.TitleName = seriesTitle
			}
		} else {
			writeError(w, http.StatusBadRequest, "episode not found")
			return
		}
	}
	if in.TitleID > 0 {
		var dbTitle string
		if err := s.db.ReadMain().QueryRowContext(r.Context(), "SELECT title FROM titles WHERE id = ?", in.TitleID).Scan(&dbTitle); err == nil && strings.TrimSpace(dbTitle) != "" {
			in.TitleName = dbTitle
		}
	}
	if user.Role == "kid" {
		if strings.TrimSpace(in.RelPath) != "" && !s.kidCanAccessRelPath(r.Context(), user, in.RelPath) {
			writeError(w, http.StatusForbidden, "this media file is not on your allowlist")
			return
		}
		if in.TitleID > 0 {
			if allowed := s.visibleTitleIDs(r.Context(), user); allowed != nil && !allowed[in.TitleID] {
				writeError(w, http.StatusForbidden, "this title is not on your allowlist")
				return
			}
		}
	}
	matches, err := s.bindIssuePath(r.Context(), &in)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check the reported file")
		return
	}
	if !matches {
		writeError(w, http.StatusBadRequest, "this file does not belong to the requested title")
		return
	}
	created, err := s.requests.CreateIssue(r.Context(), user.ID, user.Username, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.events.Publish(r.Context(), "media.issue_reported", map[string]any{
		"id": created.ID, "title": created.TitleName, "category": created.Category, "by": user.Username,
	}, "issue", strconv.FormatInt(created.ID, 10))
	writeJSON(w, http.StatusCreated, created)
}

// bindIssuePath reports whether rel_path fits the reported title and episode. A path sent without
// a title is tied to the title that owns the file. A path no title owns (an on-demand stream, a
// file on a paired server) is kept as sent.
func (s *Server) bindIssuePath(ctx context.Context, in *requests.CreateIssueInput) (bool, error) {
	rel := normalizeRelPath(in.RelPath)
	if rel == "" {
		return true, nil
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, `
		SELECT e.id, e.title_id, COALESCE(t.title, '') FROM episodes e LEFT JOIN titles t ON t.id = e.title_id WHERE e.file_path = ?
		UNION ALL
		SELECT 0, sl.title_id, COALESCE(t.title, '') FROM slots sl LEFT JOIN titles t ON t.id = sl.title_id WHERE sl.file_path = ?`, rel, rel)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	owned, matched := false, false
	var ownerID int64
	var ownerName string
	for rows.Next() {
		var episodeID, titleID int64
		var title string
		if err := rows.Scan(&episodeID, &titleID, &title); err != nil {
			return false, err
		}
		if !owned {
			owned, ownerID, ownerName = true, titleID, title
		}
		if titleID == in.TitleID && (in.EpisodeID == 0 || episodeID == in.EpisodeID) {
			matched = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if !owned || matched {
		return true, nil
	}
	if in.TitleID > 0 {
		return false, nil
	}
	in.TitleID = ownerID
	if strings.TrimSpace(ownerName) != "" {
		in.TitleName = ownerName
	}
	return true, nil
}

func (s *Server) handleUpdateIssue(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid issue id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var in requests.UpdateIssueInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	resolver := ""
	if user != nil {
		resolver = user.Username
	}
	updated, err := s.requests.UpdateIssue(r.Context(), id, resolver, in)
	if err != nil {
		if errors.Is(err, requests.ErrIssueNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteIssue(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid issue id")
		return
	}
	if err := s.requests.DeleteIssue(r.Context(), id); err != nil {
		if errors.Is(err, requests.ErrIssueNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
